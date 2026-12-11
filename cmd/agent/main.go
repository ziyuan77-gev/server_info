// Command server_info-agent collects host metrics and pushes them to a
// ServerInfo dashboard with HMAC signed requests.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ziyuan77-gev/server_info/internal/collect"
	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

type agent struct {
	baseURL  string
	keyID    string
	secret   []byte
	nodeID   string
	interval time.Duration
	verbose  bool
	quiet    bool
	client   *http.Client
	col      *collect.Collector
}

func main() {
	log.SetFlags(log.LstdFlags)
	var (
		serverURL = flag.String("server", envStr("SERVERINFO_SERVER", ""), "dashboard base URL, e.g. http://1.2.3.4:8080")
		token     = flag.String("token", envStr("SERVERINFO_TOKEN", ""), "agent key, format id.secret")
		nodeID    = flag.String("id", envStr("SERVERINFO_ID", ""), "node id (default: hostname)")
		interval  = flag.Duration("interval", envDuration("SERVERINFO_INTERVAL", 15*time.Second), "push interval")
		insecure  = flag.Bool("insecure", false, "skip TLS certificate verification")
		once      = flag.Bool("once", false, "send one report and exit")
		dump      = flag.Bool("dump", false, "print the collected metrics as JSON and exit")
		timeout   = flag.Duration("timeout", 10*time.Second, "HTTP request timeout")
		verbose   = flag.Bool("v", false, "verbose logging")
		quiet     = flag.Bool("quiet", false, "only log warnings")
		version   = flag.Bool("version", false, "print version and exit")
	)
	flag.Parse()

	if *version {
		fmt.Println("server_info-agent", protocol.Version)
		return
	}

	col := collect.New()
	if *once || *dump {
		// CPU and network rates are deltas: give the collector a short window
		// so even a single-shot report carries meaningful numbers.
		time.Sleep(time.Second)
	}
	if *dump {
		rep := col.Collect()
		rep.NodeID = *nodeID
		if rep.NodeID == "" {
			rep.NodeID = sanitizeID(rep.Hostname)
		}
		rep.Agent = protocol.Version
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		_ = enc.Encode(rep)
		return
	}

	if *serverURL == "" || *token == "" {
		fmt.Fprintln(os.Stderr, "error: both -server and -token are required")
		flag.Usage()
		os.Exit(2)
	}
	base, err := normalizeURL(*serverURL)
	if err != nil {
		log.Fatalf("[agent] invalid -server: %v", err)
	}
	keyID, secret, err := splitToken(*token)
	if err != nil {
		log.Fatalf("[agent] invalid -token: %v", err)
	}
	id := sanitizeID(*nodeID)
	if id == "" {
		host, _ := os.Hostname()
		id = sanitizeID(host)
	}
	if id == "" {
		log.Fatal("[agent] unable to determine node id, pass -id")
	}
	if *interval < 3*time.Second {
		*interval = 3 * time.Second
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = insecureTLSConfig(*insecure)
	tr.MaxIdleConnsPerHost = 2

	a := &agent{
		baseURL:  base,
		keyID:    keyID,
		secret:   secret,
		nodeID:   id,
		interval: *interval,
		verbose:  *verbose,
		quiet:    *quiet,
		client:   &http.Client{Timeout: *timeout, Transport: tr},
		col:      col,
	}

	if !a.quiet {
		log.Printf("[agent] node=%s key=%s -> %s every %s", a.nodeID, a.keyID, a.baseURL, a.interval)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	backoff := 2 * time.Second
	for attempt := 1; ; attempt++ {
		start := time.Now()
		err := a.push(ctx)
		if err == nil {
			backoff = 2 * time.Second
		}
		if *once {
			if err != nil {
				log.Printf("[agent] report failed: %v", err)
				os.Exit(1)
			}
			return
		}
		if err != nil {
			log.Printf("[agent] push failed: %v (retry in %s)", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff = time.Duration(math.Min(float64(backoff*2), 60*float64(time.Second)))
			continue
		}
		wait := a.interval - time.Since(start)
		if wait < time.Second {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			log.Printf("[agent] stopped")
			return
		case <-time.After(wait):
		}
	}
}

func (a *agent) push(ctx context.Context) error {
	rep := a.col.Collect()
	rep.NodeID = a.nodeID
	rep.Agent = protocol.Version

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rep); err != nil {
		return fmt.Errorf("encode report: %w", err)
	}
	body := bytes.TrimRight(buf.Bytes(), "\n")

	ts := strconv.FormatInt(time.Now().Unix(), 10)
	nonce, err := randomHex(16)
	if err != nil {
		return err
	}
	sig := protocol.Sign(a.secret, a.keyID, ts, nonce, protocol.ReportPath, body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.baseURL+protocol.ReportPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "serverinfo-agent/"+protocol.Version)
	req.Header.Set(protocol.HeaderKeyID, a.keyID)
	req.Header.Set(protocol.HeaderTimestamp, ts)
	req.Header.Set(protocol.HeaderNonce, nonce)
	req.Header.Set(protocol.HeaderSignature, sig)

	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))

	if resp.StatusCode != http.StatusOK {
		var e protocol.ErrorResponse
		if json.Unmarshal(payload, &e) == nil && e.Error != "" {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, e.Error)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(payload)))
	}

	var rr protocol.ReportResponse
	if err := json.Unmarshal(payload, &rr); err == nil && rr.Interval >= 3 && rr.Interval <= 600 {
		a.interval = time.Duration(rr.Interval) * time.Second
	}
	if !a.quiet {
		log.Printf("[agent] ok cpu=%.1f%% mem=%s/%s (%.1f%%) swap=%.1f%% disk=%.1f%% net=%.1f↓/%.1f↑ MB/s next=%s",
			rep.CPU.Usage, bytesToHuman(rep.Memory.Used), bytesToHuman(rep.Memory.Total), rep.Memory.Percent,
			rep.Swap.Percent, diskPercent(rep.Disks), rep.Network.RxRate/1048576, rep.Network.TxRate/1048576, a.interval)
	} else if a.verbose {
		var sb strings.Builder
		for _, d := range rep.Disks {
			fmt.Fprintf(&sb, " %s=%.0f%%", d.Mount, d.Percent)
		}
		log.Printf("[agent] ok cpu=%.1f%% mem=%.1f%%%s", rep.CPU.Usage, rep.Memory.Percent, sb.String())
	}
	return nil
}

func diskPercent(disks []protocol.Disk) float64 {
	var max float64
	for _, d := range disks {
		if d.Percent > max {
			max = d.Percent
		}
	}
	return max
}

func bytesToHuman(v uint64) string {
	const unit = 1024.0
	f := float64(v)
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB"}
	i := 0
	for f >= unit && i < len(units)-1 {
		f /= unit
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

func splitToken(t string) (string, []byte, error) {
	t = strings.TrimSpace(t)
	keyID, secret, ok := strings.Cut(t, ".")
	if !ok || keyID == "" || secret == "" {
		return "", nil, errors.New("expected format id.secret")
	}
	if _, err := hex.DecodeString(secret); err != nil {
		return "", nil, errors.New("secret must be hex encoded")
	}
	return keyID, []byte(secret), nil
}

func normalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("empty URL")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return "", errors.New("missing host")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	return u.String(), nil
}

func sanitizeID(s string) string {
	s = strings.TrimSpace(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_', r == ':', r == '@':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
		if b.Len() >= 96 {
			break
		}
	}
	return strings.Trim(b.String(), "-.")
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func envStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
		if n, err := strconv.Atoi(v); err == nil {
			return time.Duration(n) * time.Second
		}
	}
	return def
}
