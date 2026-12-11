// Package protocol defines the wire format shared by the agent and the server,
// together with the HMAC signing scheme used to authenticate agents.
package protocol

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Version is the public release version of both binaries.
// It is a var so release builds can override it with -ldflags "-X ...".
var Version = "1.4.3"

// Request headers used by the agent when pushing a report.
const (
	HeaderKeyID     = "X-Agent-Key"
	HeaderTimestamp = "X-Agent-Timestamp"
	HeaderNonce     = "X-Agent-Nonce"
	HeaderSignature = "X-Agent-Signature"
)

// ReportPath is the canonical path signed by the agent.
const ReportPath = "/api/report"

// Report is a full metric snapshot pushed by one agent.
type Report struct {
	NodeID   string    `json:"node_id"`
	Hostname string    `json:"hostname"`
	OS       string    `json:"os"`
	OSName   string    `json:"os_name"`
	Arch     string    `json:"arch"`
	Kernel   string    `json:"kernel"`
	Agent    string    `json:"agent_version"`
	Uptime   uint64    `json:"uptime"`
	AgentTS  time.Time `json:"agent_time"`

	CPU     CPU       `json:"cpu"`
	Memory  Memory    `json:"memory"`
	Swap    Swap      `json:"swap"`
	Disk    DiskUsage `json:"disk"`
	Disks   []Disk    `json:"disks,omitempty"` // agent only; never stored or exposed
	Network Network   `json:"network"`
	Load    *Load     `json:"load,omitempty"`
}

// CPU holds processor utilisation, per-logical-core usage and static info.
type CPU struct {
	Usage   float64   `json:"usage"`
	Cores   int       `json:"cores"`
	Model   string    `json:"model,omitempty"`
	PerCore []float64 `json:"per_core,omitempty"`
}

// Memory holds physical memory usage in bytes.
type Memory struct {
	Total     uint64  `json:"total"`
	Used      uint64  `json:"used"`
	Available uint64  `json:"available"`
	Cached    uint64  `json:"cached,omitempty"`
	Buffers   uint64  `json:"buffers,omitempty"`
	Percent   float64 `json:"percent"`
}

// Swap holds swap / page file usage in bytes.
type Swap struct {
	Total   uint64  `json:"total"`
	Used    uint64  `json:"used"`
	Percent float64 `json:"percent"`
}

// Disk describes one mounted filesystem.
type Disk struct {
	Mount   string  `json:"mount"`
	Device  string  `json:"device,omitempty"`
	FSType  string  `json:"fstype,omitempty"`
	Total   uint64  `json:"total"`
	Used    uint64  `json:"used"`
	Free    uint64  `json:"free"`
	Percent float64 `json:"percent"`
}

// DiskUsage is the aggregate of all mounted filesystems. Mount points and
// device names are deliberately never persisted or exposed to visitors.
type DiskUsage struct {
	Total   uint64  `json:"total"`
	Used    uint64  `json:"used"`
	Percent float64 `json:"percent"`
	Count   int     `json:"count,omitempty"`
}

// Network holds cumulative counters and per-second rates.
type Network struct {
	RxBytes uint64  `json:"rx_bytes"`
	TxBytes uint64  `json:"tx_bytes"`
	RxRate  float64 `json:"rx_rate"`
	TxRate  float64 `json:"tx_rate"`
}

// Load is the unix load average (Linux only).
type Load struct {
	One     float64 `json:"one"`
	Five    float64 `json:"five"`
	Fifteen float64 `json:"fifteen"`
}

// ReportResponse is returned by the server after a successful push.
type ReportResponse struct {
	OK       bool   `json:"ok"`
	Interval int    `json:"interval,omitempty"`
	ServerTS int64  `json:"server_ts,omitempty"`
	Message  string `json:"message,omitempty"`
}

// ErrorResponse is the standard error envelope.
type ErrorResponse struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// Canonical returns the string that is HMAC-signed for a request.
func Canonical(keyID, timestamp, nonce, path string, body []byte) string {
	sum := sha256.Sum256(body)
	return fmt.Sprintf("v1\n%s\n%s\n%s\n%s\n%s", keyID, timestamp, nonce, path, hex.EncodeToString(sum[:]))
}

// Sign computes the hex encoded HMAC-SHA256 signature for a request.
func Sign(secret []byte, keyID, timestamp, nonce, path string, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(Canonical(keyID, timestamp, nonce, path, body)))
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify checks a signature in constant time.
func Verify(secret []byte, keyID, timestamp, nonce, path string, body []byte, signature string) bool {
	signature = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(signature)), "v1=")
	want := Sign(secret, keyID, timestamp, nonce, path, body)
	return hmac.Equal([]byte(want), []byte(signature))
}

// TimestampSkewOK reports whether an agent timestamp is within maxSkew.
func TimestampSkewOK(timestamp string, maxSkew time.Duration) (time.Time, bool) {
	sec, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	t := time.Unix(sec, 0)
	if d := time.Since(t); d > maxSkew || d < -maxSkew {
		return t, false
	}
	return t, true
}
