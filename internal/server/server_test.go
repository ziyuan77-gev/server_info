package server

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

func testServer(t *testing.T) (*Server, *httptest.Server) {
	t.Helper()
	srv, err := New(Config{
		Listen:       "127.0.0.1:0",
		DataDir:      t.TempDir(),
		DownloadDir:  t.TempDir(),
		AdminToken:   "admin-secret",
		OfflineAfter: time.Minute,
		MaxHistory:   12,
		Interval:     10,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return srv, ts
}

func sampleReport(node string) protocol.Report {
	return protocol.Report{
		NodeID: node, Hostname: node, OS: "linux", OSName: "Ubuntu 24.04 LTS",
		Arch: "amd64", Kernel: "6.8.0", Agent: protocol.Version, Uptime: 86400,
		AgentTS: time.Now().UTC(),
		CPU:     protocol.CPU{Usage: 42.5, Cores: 8, Model: "Test CPU"},
		Memory:  protocol.Memory{Total: 16 << 30, Used: 4 << 30, Available: 12 << 30, Percent: 25},
		Swap:    protocol.Swap{Total: 2 << 30, Used: 512 << 20, Percent: 25},
		Disk:    protocol.DiskUsage{Total: 100 << 30, Used: 60 << 30, Percent: 60, Count: 1},
		Disks: []protocol.Disk{
			{Mount: "/", Device: "/dev/sda1", FSType: "ext4", Total: 100 << 30, Used: 60 << 30, Free: 40 << 30, Percent: 60},
		},
		Network: protocol.Network{RxBytes: 1 << 20, TxBytes: 2 << 20, RxRate: 1024, TxRate: 512},
		Load:    &protocol.Load{One: 0.5, Five: 0.4, Fifteen: 0.3},
	}
}

func signedRequest(t *testing.T, base, tokenString string, rep protocol.Report) *http.Request {
	t.Helper()
	keyID, secret, ok := strings.Cut(tokenString, ".")
	if !ok {
		t.Fatalf("bad token %q", tokenString)
	}
	body, err := json.Marshal(rep)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce := "nonce-" + strconv.FormatInt(time.Now().UnixNano(), 16)
	sig := protocol.Sign([]byte(secret), keyID, ts, nonce, protocol.ReportPath, body)
	req, err := http.NewRequest(http.MethodPost, base+protocol.ReportPath, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(protocol.HeaderKeyID, keyID)
	req.Header.Set(protocol.HeaderTimestamp, ts)
	req.Header.Set(protocol.HeaderNonce, nonce)
	req.Header.Set(protocol.HeaderSignature, sig)
	return req
}

func doJSON(t *testing.T, req *http.Request) (int, map[string]any) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestReportFlow(t *testing.T) {
	srv, ts := testServer(t)
	_, tokenString, err := srv.Tokens().Create("web-1", "web1")
	if err != nil {
		t.Fatalf("Create token: %v", err)
	}

	code, body := doJSON(t, signedRequest(t, ts.URL, tokenString, sampleReport("web-1")))
	if code != http.StatusOK {
		t.Fatalf("report status = %d body=%v", code, body)
	}
	if body["ok"] != true {
		t.Fatalf("report body = %v", body)
	}

	// public dashboard data must be readable without credentials
	resp, err := http.Get(ts.URL + "/api/nodes")
	if err != nil {
		t.Fatalf("GET /api/nodes: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("nodes status = %d", resp.StatusCode)
	}
	var snap Snapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if len(snap.Nodes) != 1 {
		t.Fatalf("expected 1 node, got %d", len(snap.Nodes))
	}
	n := snap.Nodes[0]
	if n.ID != "web-1" || !n.Online {
		t.Fatalf("unexpected node: %+v", n)
	}
	if n.CPU.Usage != 42.5 || n.Memory.Total != 16<<30 || n.Disk.Total != 100<<30 || n.Load == nil {
		t.Fatalf("metrics not stored correctly: %+v", n)
	}
	if len(n.History) != 1 {
		t.Fatalf("expected 1 history sample, got %d", len(n.History))
	}
	if snap.Stats.Online != 1 || snap.Stats.CPU != 42.5 {
		t.Fatalf("unexpected stats: %+v", snap.Stats)
	}

	// the token must now be bound to this node
	tok, _ := srv.Tokens().Get("web1")
	if len(tok.Nodes) != 1 || tok.Nodes[0] != "web-1" {
		t.Fatalf("token binding = %v", tok.Nodes)
	}
}

func TestAuthFailures(t *testing.T) {
	srv, ts := testServer(t)
	_, tokenString, err := srv.Tokens().Create("web-1", "web1")
	if err != nil {
		t.Fatalf("Create token: %v", err)
	}
	keyID, secret, _ := strings.Cut(tokenString, ".")

	tests := []struct {
		name string
		req  func() *http.Request
		want int
	}{
		{
			name: "missing headers",
			req: func() *http.Request {
				r, _ := http.NewRequest(http.MethodPost, ts.URL+protocol.ReportPath, strings.NewReader("{}"))
				return r
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "unknown key",
			req: func() *http.Request {
				return signedRequest(t, ts.URL, "nope."+secret, sampleReport("a"))
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "bad signature",
			req: func() *http.Request {
				r := signedRequest(t, ts.URL, tokenString, sampleReport("a"))
				r.Header.Set(protocol.HeaderSignature, strings.Repeat("0", 64))
				return r
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "stale timestamp",
			req: func() *http.Request {
				rep := sampleReport("a")
				body, _ := json.Marshal(rep)
				tsOld := strconv.FormatInt(time.Now().Add(-time.Hour).Unix(), 10)
				nonce := "stale1"
				sig := protocol.Sign([]byte(secret), keyID, tsOld, nonce, protocol.ReportPath, body)
				r, _ := http.NewRequest(http.MethodPost, ts.URL+protocol.ReportPath, bytes.NewReader(body))
				r.Header.Set(protocol.HeaderKeyID, keyID)
				r.Header.Set(protocol.HeaderTimestamp, tsOld)
				r.Header.Set(protocol.HeaderNonce, nonce)
				r.Header.Set(protocol.HeaderSignature, sig)
				return r
			},
			want: http.StatusUnauthorized,
		},
		{
			name: "tampered body",
			req: func() *http.Request {
				r := signedRequest(t, ts.URL, tokenString, sampleReport("a"))
				// replace the body while keeping the original signature headers
				tampered := sampleReport("a")
				tampered.CPU.Usage = 99
				body, _ := json.Marshal(tampered)
				r.Body = io.NopCloser(bytes.NewReader(body))
				r.ContentLength = int64(len(body))
				return r
			},
			want: http.StatusUnauthorized,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if code, _ := doJSON(t, tc.req()); code != tc.want {
				t.Fatalf("status = %d, want %d", code, tc.want)
			}
		})
	}
}

func TestReplayRejected(t *testing.T) {
	srv, ts := testServer(t)
	_, tokenString, _ := srv.Tokens().Create("web-1", "web1")

	first := signedRequest(t, ts.URL, tokenString, sampleReport("web-1"))
	body, err := io.ReadAll(first.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	headers := first.Header.Clone()
	first.Body = io.NopCloser(bytes.NewReader(body))

	if code, _ := doJSON(t, first); code != http.StatusOK {
		t.Fatalf("first report failed: %d", code)
	}

	// replay the exact same signed request (same timestamp + nonce)
	second, _ := http.NewRequest(http.MethodPost, ts.URL+protocol.ReportPath, bytes.NewReader(body))
	second.Header = headers
	code, respBody := doJSON(t, second)
	if code != http.StatusUnauthorized {
		t.Fatalf("replay status = %d body=%v, want 401", code, respBody)
	}
}

func TestNodeBinding(t *testing.T) {
	srv, ts := testServer(t)
	_, tokenString, _ := srv.Tokens().Create("web-1", "web1")

	if code, _ := doJSON(t, signedRequest(t, ts.URL, tokenString, sampleReport("web-1"))); code != http.StatusOK {
		t.Fatalf("first report should succeed")
	}
	// same key, different node id: the identity check must reject it
	code, body := doJSON(t, signedRequest(t, ts.URL, tokenString, sampleReport("attacker-node")))
	if code != http.StatusForbidden {
		t.Fatalf("cross-node status = %d body=%v, want 403", code, body)
	}
	if _, ok := srv.Store().Get("attacker-node"); ok {
		t.Fatal("rejected node must not be stored")
	}
	// after an admin reset the key can be reused on the new node
	if err := srv.Tokens().ResetNodes("web1"); err != nil {
		t.Fatalf("reset: %v", err)
	}
	if code, _ := doJSON(t, signedRequest(t, ts.URL, tokenString, sampleReport("web-2"))); code != http.StatusOK {
		t.Fatalf("rebound node report failed")
	}
}

func TestAdminAPI(t *testing.T) {
	_, ts := testServer(t)

	resp, err := http.Get(ts.URL + "/api/admin/tokens")
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("admin without token: %d, want 401", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/admin/tokens", strings.NewReader(`{"label":"edge node"}`))
	req.Header.Set("Authorization", "Bearer admin-secret")
	code, body := doJSON(t, req)
	if code != http.StatusCreated {
		t.Fatalf("create key: %d %v", code, body)
	}
	tokenString, _ := body["token_string"].(string)
	if !strings.HasPrefix(tokenString, "edge-node.") || len(tokenString) != len("edge-node.")+64 {
		t.Fatalf("unexpected token string %q", tokenString)
	}
	install, _ := body["install"].(map[string]any)
	if install["bash"] == nil || !strings.Contains(install["bash"].(string), "install.sh") {
		t.Fatalf("missing install snippet: %v", install)
	}

	// created key must actually authenticate a report
	if code, _ := doJSON(t, signedRequest(t, ts.URL, tokenString, sampleReport("edge-1"))); code != http.StatusOK {
		t.Fatalf("report with generated key failed: %d", code)
	}

	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/admin/tokens", nil)
	req.Header.Set("Authorization", "Bearer admin-secret")
	code, body = doJSON(t, req)
	if code != http.StatusOK {
		t.Fatalf("list: %d", code)
	}
	tokens, _ := body["tokens"].([]any)
	if len(tokens) != 1 {
		t.Fatalf("expected 1 token, got %d", len(tokens))
	}
	if _, leaked := tokens[0].(map[string]any)["secret"]; leaked {
		t.Fatal("token list must not leak secrets")
	}

	// revoke it
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/admin/tokens/edge-node", nil)
	req.Header.Set("Authorization", "Bearer admin-secret")
	if code, _ := doJSON(t, req); code != http.StatusOK {
		t.Fatalf("delete token: %d", code)
	}
	// revoked key can no longer report
	if code, _ := doJSON(t, signedRequest(t, ts.URL, tokenString, sampleReport("edge-1b"))); code != http.StatusUnauthorized {
		t.Fatalf("revoked key status = %d, want 401", code)
	}

	// remove a node
	req, _ = http.NewRequest(http.MethodDelete, ts.URL+"/api/admin/nodes/edge-1", nil)
	req.Header.Set("Authorization", "Bearer admin-secret")
	if code, _ := doJSON(t, req); code != http.StatusOK {
		t.Fatalf("delete node: %d", code)
	}
}

func TestWebAssetsAndHealth(t *testing.T) {
	_, ts := testServer(t)
	for _, path := range []string{"/", "/assets/app.css", "/assets/app.js", "/favicon.svg"} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", path, resp.StatusCode)
		}
		if ct := resp.Header.Get("Content-Type"); ct == "" {
			t.Fatalf("GET %s has no content type", path)
		}
		if resp.Header.Get("Content-Security-Policy") == "" {
			t.Fatalf("GET %s missing CSP header", path)
		}
	}

	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatalf("healthz: %v", err)
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if body["ok"] != true {
		t.Fatalf("healthz body = %v", body)
	}
}

func TestDiskDetailsAreNotPersistedOrExposed(t *testing.T) {
	srv, ts := testServer(t)
	_, tokenString, err := srv.Tokens().Create("disk-key", "disk-key")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	rep := sampleReport("disk-node")
	rep.Disks = []protocol.Disk{
		{Mount: "/srv/secret-data", Device: "/dev/mapper/secret", FSType: "ext4", Total: 100 << 30, Used: 60 << 30, Free: 40 << 30, Percent: 60},
		{Mount: "/mnt/backup", Device: "/dev/sdb1", FSType: "xfs", Total: 50 << 30, Used: 10 << 30, Free: 40 << 30, Percent: 20},
	}
	rep.Disk = protocol.DiskUsage{}
	if code, body := doJSON(t, signedRequest(t, ts.URL, tokenString, rep)); code != http.StatusOK {
		t.Fatalf("report failed: %d %v", code, body)
	}

	n, ok := srv.Store().Get("disk-node")
	if !ok {
		t.Fatal("node missing")
	}
	if len(n.Disks) != 0 {
		t.Fatalf("mount points must not be stored, got %+v", n.Disks)
	}
	if n.Disk.Total != 150<<30 || n.Disk.Used != 70<<30 || n.Disk.Count != 2 {
		t.Fatalf("aggregate = %+v", n.Disk)
	}
	if err := srv.Store().SaveNow(); err != nil {
		t.Fatalf("save: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(srv.cfg.DataDir, "nodes.json"))
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	for _, needle := range []string{"secret-data", "/dev/", "mount"} {
		if strings.Contains(string(raw), needle) {
			t.Fatalf("store file leaks %q", needle)
		}
	}

	resp, err := http.Get(ts.URL + "/api/nodes/disk-node")
	if err != nil {
		t.Fatalf("GET node: %v", err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)
	for _, needle := range []string{"secret-data", "/dev/", "mount"} {
		if strings.Contains(string(payload), needle) {
			t.Fatalf("public API leaks %q: %s", needle, payload)
		}
	}
	var detail struct {
		Node NodeView `json:"node"`
	}
	if err := json.Unmarshal(payload, &detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if detail.Node.Disk.Total != 150<<30 || detail.Node.Disk.Used != 70<<30 {
		t.Fatalf("public disk = %+v", detail.Node.Disk)
	}
}

func TestStorePersistenceAndCap(t *testing.T) {
	dir := t.TempDir()
	st, err := NewStore(dir, 3, time.Minute, 0)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	for i := 0; i < 5; i++ {
		st.Apply(sampleReport("n1"), "k1")
	}
	if err := st.SaveNow(); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded, err := NewStore(dir, 3, time.Minute, 0)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	n, ok := reloaded.Get("n1")
	if !ok {
		t.Fatal("node lost after reload")
	}
	if len(n.History) != 3 {
		t.Fatalf("history cap = %d, want 3", len(n.History))
	}
}

func TestOfflineDetection(t *testing.T) {
	srv, _ := testServer(t)
	rep := sampleReport("n1")
	srv.Store().Apply(rep, "k1")
	n, _ := srv.Store().Get("n1")
	if !srv.Store().IsOnline(n) {
		t.Fatal("fresh node should be online")
	}
	n.LastSeen = time.Now().Add(-5 * time.Minute)
	if srv.Store().IsOnline(n) {
		t.Fatal("stale node should be offline")
	}
}

func TestTokenCreatedByCLIIsPickedUp(t *testing.T) {
	srv, ts := testServer(t)
	// simulate `serverinfo-server token create` running next to a live server
	cli, err := NewTokenStore(srv.cfg.DataDir)
	if err != nil {
		t.Fatalf("NewTokenStore: %v", err)
	}
	_, tokenString, err := cli.Create("cli-key", "cli-key")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	// make sure the mtime differs even on coarse filesystems
	time.Sleep(10 * time.Millisecond)
	code, body := doJSON(t, signedRequest(t, ts.URL, tokenString, sampleReport("cli-node")))
	if code != http.StatusOK {
		t.Fatalf("report with CLI-created key = %d %v", code, body)
	}
}

func TestNodeOwnedByAnotherKey(t *testing.T) {
	srv, ts := testServer(t)
	_, first, _ := srv.Tokens().Create("first", "first")
	_, second, _ := srv.Tokens().Create("second", "second")

	if code, _ := doJSON(t, signedRequest(t, ts.URL, first, sampleReport("shared-node"))); code != http.StatusOK {
		t.Fatalf("first key report failed")
	}
	code, body := doJSON(t, signedRequest(t, ts.URL, second, sampleReport("shared-node")))
	if code != http.StatusConflict {
		t.Fatalf("second key on same node = %d %v, want 409", code, body)
	}
	// the second key must not have been bound to that node
	tok, _ := srv.Tokens().Get("second")
	if len(tok.Nodes) != 0 {
		t.Fatalf("second key must stay unbound, got %v", tok.Nodes)
	}
}

func TestWebSocketSnapshot(t *testing.T) {
	srv, ts := testServer(t)
	_, tokenString, _ := srv.Tokens().Create("ws-key", "ws-key")
	if code, body := doJSON(t, signedRequest(t, ts.URL, tokenString, sampleReport("ws-node"))); code != http.StatusOK {
		t.Fatalf("seed report failed: %d %v", code, body)
	}

	// a plain GET without the upgrade headers must be rejected
	resp, err := http.Get(ts.URL + "/api/ws")
	if err != nil {
		t.Fatalf("plain GET: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("plain GET status = %d, want 400", resp.StatusCode)
	}

	addr := strings.TrimPrefix(ts.URL, "http://")
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "GET /api/ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\n"+
		"Connection: keep-alive, Upgrade\r\nSec-WebSocket-Version: 13\r\n"+
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", addr)

	br := bufio.NewReader(conn)
	upgrade, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatalf("read handshake: %v", err)
	}
	defer upgrade.Body.Close()
	if upgrade.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101", upgrade.StatusCode)
	}
	if got := upgrade.Header.Get("Sec-WebSocket-Accept"); got != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("accept key = %q", got)
	}

	var head [2]byte
	if _, err := io.ReadFull(br, head[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	if head[0]&0x0f != 0x1 {
		t.Fatalf("opcode = %d, want text", head[0]&0x0f)
	}
	if head[1]&0x80 != 0 {
		t.Fatal("server frames must not be masked")
	}
	length := int64(head[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			t.Fatalf("length: %v", err)
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			t.Fatalf("length: %v", err)
		}
		length = int64(binary.BigEndian.Uint64(ext[:]))
	}
	if length <= 0 || length > 1<<20 {
		t.Fatalf("frame length = %d", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatalf("read frame: %v", err)
	}
	var snap Snapshot
	if err := json.Unmarshal(payload, &snap); err != nil {
		t.Fatalf("snapshot json: %v", err)
	}
	if len(snap.Nodes) != 1 || snap.Nodes[0].ID != "ws-node" {
		t.Fatalf("unexpected snapshot: %+v", snap.Nodes)
	}
	if _, ok := srv.Store().Get("ws-node"); !ok {
		t.Fatal("node missing")
	}
}

func TestHistoryByteBudget(t *testing.T) {
	dir := t.TempDir()
	const budget = int64(64 << 10)
	st, err := NewStore(dir, 1000, time.Minute, budget)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	for i := 0; i < 500; i++ {
		if _, err := st.Apply(sampleReport("n1"), "k1"); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}
	samples, limit := st.HistoryStats()
	if limit != budget {
		t.Fatalf("limit = %d, want %d", limit, budget)
	}
	// fileLimit = budget/2, one sample is budgeted at sampleCost bytes
	maxSamples := int((budget / 2) / sampleCost)
	if samples > maxSamples {
		t.Fatalf("samples = %d, over budget of %d", samples, maxSamples)
	}
	if err := st.SaveNow(); err != nil {
		t.Fatalf("save: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, "nodes.json"))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if fi.Size() > budget/2 {
		t.Fatalf("nodes.json = %d bytes, want <= %d", fi.Size(), budget/2)
	}
	// reload must keep the node and stay under the budget
	st2, err := NewStore(dir, 1000, time.Minute, budget)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	n, ok := st2.Get("n1")
	if !ok || len(n.History) == 0 {
		t.Fatalf("history lost after reload: ok=%v len=%d", ok, len(n.History))
	}
}

func TestStoreTrimsOversizedFileOnLoad(t *testing.T) {
	dir := t.TempDir()
	big, err := NewStore(dir, 800, time.Minute, 0)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	for i := 0; i < 800; i++ {
		if _, err := big.Apply(sampleReport("n1"), "k1"); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}
	if err := big.SaveNow(); err != nil {
		t.Fatalf("save: %v", err)
	}
	const small = int64(32 << 10)
	st, err := NewStore(dir, 800, time.Minute, small)
	if err != nil {
		t.Fatalf("NewStore(small): %v", err)
	}
	fi, err := os.Stat(filepath.Join(dir, "nodes.json"))
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if fi.Size() > small/2 {
		t.Fatalf("trimmed file = %d bytes, want <= %d", fi.Size(), small/2)
	}
	if _, ok := st.Get("n1"); !ok {
		t.Fatal("node lost while trimming")
	}
}
