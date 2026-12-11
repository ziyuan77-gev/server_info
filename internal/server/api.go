package server

import (
	"encoding/json"
	"io"
	"log"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

// NodeView is the public representation of a node (no secrets).
type NodeView struct {
	ID        string           `json:"id"`
	Hostname  string           `json:"hostname"`
	OS        string           `json:"os"`
	OSName    string           `json:"os_name"`
	Arch      string           `json:"arch"`
	Kernel    string           `json:"kernel"`
	Agent     string           `json:"agent_version"`
	Online    bool             `json:"online"`
	Uptime    uint64           `json:"uptime"`
	FirstSeen int64            `json:"first_seen"`
	LastSeen  int64            `json:"last_seen"`
	CPU       protocol.CPU     `json:"cpu"`
	Memory    protocol.Memory  `json:"memory"`
	Swap      protocol.Swap    `json:"swap"`
	Disks     []protocol.Disk  `json:"disks"`
	Network   protocol.Network `json:"network"`
	Load      *protocol.Load   `json:"load,omitempty"`
	History   []Sample         `json:"history"`
}

// Summary aggregates the fleet for the dashboard header.
type Summary struct {
	Total     int     `json:"total"`
	Online    int     `json:"online"`
	CPU       float64 `json:"cpu"`
	MemUsed   uint64  `json:"mem_used"`
	MemTotal  uint64  `json:"mem_total"`
	DiskUsed  uint64  `json:"disk_used"`
	DiskTotal uint64  `json:"disk_total"`
	SwapUsed  uint64  `json:"swap_used"`
	SwapTotal uint64  `json:"swap_total"`
}

// Snapshot is what the dashboard consumes.
type Snapshot struct {
	ServerTime int64      `json:"server_time"`
	Version    string     `json:"version"`
	Interval   int        `json:"interval"`
	Stats      Summary    `json:"stats"`
	Nodes      []NodeView `json:"nodes"`
}

func (s *Server) snapshot(withHistory bool, maxPoints int) Snapshot {
	nodes := s.store.List()
	out := Snapshot{
		ServerTime: time.Now().Unix(),
		Version:    protocol.Version,
		Interval:   s.cfg.Interval,
		Nodes:      make([]NodeView, 0, len(nodes)),
	}
	var cpuSum float64
	var cpuCount int
	for _, n := range nodes {
		online := s.store.IsOnline(n)
		view := NodeView{
			ID: n.NodeID, Hostname: n.Hostname, OS: n.OS, OSName: n.OSName, Arch: n.Arch,
			Kernel: n.Kernel, Agent: n.Agent, Online: online, Uptime: n.Uptime,
			FirstSeen: n.FirstSeen.Unix(), LastSeen: n.LastSeen.Unix(),
			CPU: n.CPU, Memory: n.Memory, Swap: n.Swap, Disks: n.Disks, Network: n.Network, Load: n.Load,
			History: []Sample{},
		}
		if withHistory {
			view.History = downsample(n.History, maxPoints)
		}
		out.Stats.Total++
		if online {
			out.Stats.Online++
			cpuSum += n.CPU.Usage
			cpuCount++
			out.Stats.MemUsed += n.Memory.Used
			out.Stats.MemTotal += n.Memory.Total
			out.Stats.SwapUsed += n.Swap.Used
			out.Stats.SwapTotal += n.Swap.Total
			for _, d := range n.Disks {
				out.Stats.DiskUsed += d.Used
				out.Stats.DiskTotal += d.Total
			}
		}
		out.Nodes = append(out.Nodes, view)
	}
	if cpuCount > 0 {
		out.Stats.CPU = math.Round(cpuSum/float64(cpuCount)*10) / 10
	}
	return out
}

func downsample(in []Sample, maxPoints int) []Sample {
	if maxPoints <= 0 || len(in) <= maxPoints {
		return append([]Sample{}, in...)
	}
	step := float64(len(in)-1) / float64(maxPoints-1)
	out := make([]Sample, 0, maxPoints)
	for i := 0; i < maxPoints; i++ {
		out = append(out, in[int(math.Round(float64(i)*step))])
	}
	return out
}

func (s *Server) handleNodes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.snapshot(true, 60))
}

func (s *Server) handleNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	n, ok := s.store.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, "node not found")
		return
	}
	view := NodeView{
		ID: n.NodeID, Hostname: n.Hostname, OS: n.OS, OSName: n.OSName, Arch: n.Arch,
		Kernel: n.Kernel, Agent: n.Agent, Online: s.store.IsOnline(n), Uptime: n.Uptime,
		FirstSeen: n.FirstSeen.Unix(), LastSeen: n.LastSeen.Unix(),
		CPU: n.CPU, Memory: n.Memory, Swap: n.Swap, Disks: n.Disks, Network: n.Network,
		Load: n.Load, History: append([]Sample{}, n.History...),
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "node": view})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "version": protocol.Version, "uptime": int64(time.Since(s.started).Seconds()),
	})
}

func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"version":       protocol.Version,
		"server_time":   time.Now().Unix(),
		"interval":      s.cfg.Interval,
		"offline_after": int(s.cfg.OfflineAfter.Seconds()),
		"nodes":         len(s.store.List()),
		"admin_enabled": s.cfg.AdminToken != "",
		"public_url":    s.PublicURL(r),
	})
}

func (s *Server) handleStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ch := s.hub.Subscribe()
	defer s.hub.Unsubscribe(ch)

	if b, err := json.Marshal(s.snapshot(true, 60)); err == nil {
		if _, err := w.Write([]byte("event: snapshot\ndata: " + string(b) + "\n\n")); err != nil {
			return
		}
		flusher.Flush()
	}

	heartbeat := time.NewTicker(20 * time.Second)
	defer heartbeat.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case b, ok := <-ch:
			if !ok {
				return
			}
			if _, err := w.Write([]byte("event: snapshot\ndata: " + string(b) + "\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleReport(w http.ResponseWriter, r *http.Request) {
	remote := clientIP(r)
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 512<<10))
	if err != nil {
		s.rejects.Add(1)
		writeError(w, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	keyID := r.Header.Get(protocol.HeaderKeyID)
	ts := r.Header.Get(protocol.HeaderTimestamp)
	nonce := r.Header.Get(protocol.HeaderNonce)
	sig := r.Header.Get(protocol.HeaderSignature)
	if keyID == "" || ts == "" || nonce == "" || sig == "" {
		s.rejects.Add(1)
		writeError(w, http.StatusUnauthorized, "missing authentication headers")
		return
	}
	tok, ok := s.tokens.Get(keyID)
	if !ok {
		s.rejects.Add(1)
		log.Printf("[auth] reject unknown key=%q from %s", keyID, remote)
		writeError(w, http.StatusUnauthorized, "unknown agent key")
		return
	}
	if _, ok := protocol.TimestampSkewOK(ts, 5*time.Minute); !ok {
		s.rejects.Add(1)
		log.Printf("[auth] reject stale timestamp key=%s from %s", keyID, remote)
		writeError(w, http.StatusUnauthorized, "timestamp outside allowed window")
		return
	}
	if len(nonce) < 8 || len(nonce) > 128 {
		s.rejects.Add(1)
		writeError(w, http.StatusUnauthorized, "invalid nonce")
		return
	}
	if !protocol.Verify([]byte(tok.Secret), keyID, ts, nonce, r.URL.Path, body, sig) {
		s.rejects.Add(1)
		log.Printf("[auth] reject bad signature key=%s from %s", keyID, remote)
		writeError(w, http.StatusUnauthorized, "bad signature")
		return
	}
	if !s.nonces.Add(nonce) {
		s.rejects.Add(1)
		log.Printf("[auth] reject replayed nonce key=%s from %s", keyID, remote)
		writeError(w, http.StatusUnauthorized, "replayed request")
		return
	}

	var rep protocol.Report
	if err := json.Unmarshal(body, &rep); err != nil {
		writeError(w, http.StatusBadRequest, "invalid report payload")
		return
	}
	rep.NodeID = strings.TrimSpace(rep.NodeID)
	if rep.NodeID == "" && rep.Hostname != "" {
		rep.NodeID = rep.Hostname
	}
	if !validNodeID(rep.NodeID) {
		writeError(w, http.StatusBadRequest, "invalid node id")
		return
	}
	if owner, ok := s.store.Get(rep.NodeID); ok && owner.TokenID != "" && owner.TokenID != keyID {
		s.rejects.Add(1)
		log.Printf("[auth] node %q already belongs to key=%s, report from key=%s (%s)",
			rep.NodeID, owner.TokenID, keyID, remote)
		writeError(w, http.StatusConflict,
			"this node id is already registered by another key; remove the old node or use a different -id")
		return
	}
	if !s.tokens.BindNode(keyID, rep.NodeID) {
		s.rejects.Add(1)
		log.Printf("[auth] node %q is not bound to key=%s (%s)", rep.NodeID, keyID, remote)
		writeError(w, http.StatusForbidden,
			"this key is already bound to another node; reset the key on the server or issue a new one")
		return
	}
	if rep.Hostname == "" {
		rep.Hostname = rep.NodeID
	}
	if rep.Agent == "" {
		rep.Agent = "unknown"
	}
	if _, err := s.store.Apply(rep, keyID); err != nil {
		s.rejects.Add(1)
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	s.reports.Add(1)
	if s.cfg.Verbose {
		log.Printf("[report] node=%s key=%s cpu=%.1f%% mem=%.1f%% disk=%d remote=%s",
			rep.NodeID, keyID, rep.CPU.Usage, rep.Memory.Percent, len(rep.Disks), remote)
	}
	writeJSON(w, http.StatusOK, protocol.ReportResponse{
		OK: true, Interval: s.cfg.Interval, ServerTS: time.Now().Unix(),
	})
}

func validNodeID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.' || r == '-' || r == '_' || r == ':' || r == '@':
		default:
			return false
		}
	}
	return true
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i > 0 {
			return strings.TrimSpace(xff[:i])
		}
		return strings.TrimSpace(xff)
	}
	host := r.RemoteAddr
	if i := strings.LastIndexByte(host, ':'); i > 0 {
		host = host[:i]
	}
	return host
}
