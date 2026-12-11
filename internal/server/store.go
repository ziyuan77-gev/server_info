package server

import (
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

const (
	// MaxHistoryBytesCeiling is the hard budget for stored history samples,
	// including the temporary copy used by the atomic write (so the data
	// directory never exceeds this value).
	MaxHistoryBytesCeiling int64 = 128 << 20

	// sampleCost is a conservative per-sample size estimate (JSON + slack).
	sampleCost = 160
)

// ErrNodeOwned means the node id is already registered by another key.
var ErrNodeOwned = errors.New("node id already registered by another agent key")

// Sample is one compressed history point for the dashboard sparklines.
type Sample struct {
	TS   int64   `json:"t"`
	CPU  float64 `json:"cpu"`
	Mem  float64 `json:"mem"`
	Swap float64 `json:"swap"`
	Disk float64 `json:"disk"`
	Rx   float64 `json:"rx"`
	Tx   float64 `json:"tx"`
}

// Node is the server side state of one reporting agent.
type Node struct {
	protocol.Report
	FirstSeen time.Time `json:"first_seen"`
	LastSeen  time.Time `json:"last_seen"`
	TokenID   string    `json:"token_id"`
	History   []Sample  `json:"history,omitempty"`
}

// Store keeps all nodes in memory and mirrors them to a JSON file.
type Store struct {
	mu           sync.RWMutex
	path         string
	nodes        map[string]*Node
	maxHistory   int
	offlineAfter time.Duration
	maxBytes     int64
	samples      int
	dirty        bool
}

type storeFile struct {
	Version int              `json:"version"`
	Nodes   map[string]*Node `json:"nodes"`
}

// NewStore loads (or initialises) the node database inside dir.
// maxBytes caps the history storage (including the atomic temp copy).
func NewStore(dir string, maxHistory int, offlineAfter time.Duration, maxBytes int64) (*Store, error) {
	if maxHistory <= 0 {
		maxHistory = 240
	}
	if maxHistory > 10000 {
		maxHistory = 10000
	}
	if maxBytes <= 0 || maxBytes > MaxHistoryBytesCeiling {
		maxBytes = MaxHistoryBytesCeiling
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{
		path:         filepath.Join(dir, "nodes.json"),
		nodes:        map[string]*Node{},
		maxHistory:   maxHistory,
		offlineAfter: offlineAfter,
		maxBytes:     maxBytes,
	}
	b, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		var f storeFile
		if err := json.Unmarshal(b, &f); err == nil {
			for id, n := range f.Nodes {
				if n == nil {
					continue
				}
				if len(n.Disks) > 0 {
					// older files may still carry mount points; scrub them
					s.dirty = true
				}
				normalizeDisk(&n.Report)
				if len(n.History) > s.maxHistory {
					n.History = append([]Sample(nil), n.History[len(n.History)-s.maxHistory:]...)
				}
				s.nodes[id] = n
			}
		} else {
			log.Printf("[store] nodes.json is corrupt, starting empty: %v", err)
		}
		s.recountLocked()
		if int64(len(b)) > s.fileLimit() {
			log.Printf("[store] nodes.json is %d bytes, over the %d byte budget; trimming history",
				len(b), s.fileLimit())
			s.trimHistoriesLocked(0.5)
			s.dirty = true
		}
	case !os.IsNotExist(err):
		return nil, err
	}
	if s.dirty {
		s.dirty = false
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// fileLimit is the maximum serialized size of nodes.json. It is half of the
// configured budget because an atomic write briefly holds the old file and the
// temporary copy at the same time.
func (s *Store) fileLimit() int64 {
	limit := s.maxBytes / 2
	if limit < 1024 {
		limit = 1024
	}
	return limit
}

// maxSamples is the global sample budget derived from the byte budget.
func (s *Store) maxSamples() int {
	n := int(s.fileLimit() / sampleCost)
	if n < 64 {
		n = 64
	}
	return n
}

func (s *Store) recountLocked() {
	total := 0
	for _, n := range s.nodes {
		total += len(n.History)
	}
	s.samples = total
}

// trimHistoriesLocked keeps a fraction of each node's history.
func (s *Store) trimHistoriesLocked(ratio float64) {
	for _, n := range s.nodes {
		length := len(n.History)
		if length == 0 {
			continue
		}
		keep := int(float64(length) * ratio)
		if keep >= length {
			keep = length - 1
		}
		if keep <= 0 {
			n.History = nil
			continue
		}
		n.History = append([]Sample(nil), n.History[length-keep:]...)
	}
	s.recountLocked()
}

// dropOldestLocked removes the single oldest sample across all nodes.
func (s *Store) dropOldestLocked() bool {
	var oldest *Node
	for _, n := range s.nodes {
		if len(n.History) == 0 {
			continue
		}
		if oldest == nil || n.History[0].TS < oldest.History[0].TS {
			oldest = n
		}
	}
	if oldest == nil {
		return false
	}
	oldest.History = oldest.History[1:]
	s.samples--
	return true
}

func (s *Store) enforceBudgetLocked() {
	limit := s.maxSamples()
	for s.samples > limit {
		if !s.dropOldestLocked() {
			return
		}
	}
}

// Apply merges a fresh report and returns the stored node.
func (s *Store) Apply(rep protocol.Report, tokenID string) (*Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	normalizeDisk(&rep)
	now := time.Now().UTC()
	n, ok := s.nodes[rep.NodeID]
	if ok && n.TokenID != "" && n.TokenID != tokenID {
		return nil, ErrNodeOwned
	}
	if !ok {
		n = &Node{FirstSeen: now}
		s.nodes[rep.NodeID] = n
	}
	n.Report = rep
	n.TokenID = tokenID
	n.LastSeen = now
	n.History = append(n.History, Sample{
		TS:   now.Unix(),
		CPU:  rep.CPU.Usage,
		Mem:  rep.Memory.Percent,
		Swap: rep.Swap.Percent,
		Disk: rep.Disk.Percent,
		Rx:   rep.Network.RxRate,
		Tx:   rep.Network.TxRate,
	})
	s.samples++
	if len(n.History) > s.maxHistory {
		drop := len(n.History) - s.maxHistory
		n.History = append([]Sample(nil), n.History[drop:]...)
		s.samples -= drop
	}
	s.enforceBudgetLocked()
	s.dirty = true
	return n, nil
}

// Delete removes a node.
func (s *Store) Delete(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[id]
	if !ok {
		return false
	}
	s.samples -= len(n.History)
	delete(s.nodes, id)
	s.dirty = true
	return true
}

// Get returns a node copy.
func (s *Store) Get(id string) (*Node, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n, ok := s.nodes[id]
	if !ok {
		return nil, false
	}
	cp := *n
	cp.History = append([]Sample(nil), n.History...)
	return &cp, true
}

// List returns all nodes sorted by online state and hostname.
func (s *Store) List() []*Node {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*Node, 0, len(s.nodes))
	for _, n := range s.nodes {
		cp := *n
		cp.History = append([]Sample(nil), n.History...)
		out = append(out, &cp)
	}
	sort.Slice(out, func(i, j int) bool {
		oi := time.Since(out[i].LastSeen) < s.offlineAfter
		oj := time.Since(out[j].LastSeen) < s.offlineAfter
		if oi != oj {
			return oi
		}
		return out[i].Hostname < out[j].Hostname
	})
	return out
}

// IsOnline reports whether the node is within the freshness window.
func (s *Store) IsOnline(n *Node) bool {
	if n == nil || n.LastSeen.IsZero() {
		return false
	}
	return time.Since(n.LastSeen) < s.offlineAfter
}

// HistoryStats returns the current sample count and the configured budget.
func (s *Store) HistoryStats() (samples int, limitBytes int64) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.samples, s.maxBytes
}

// Save writes the node file if the store changed.
func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	if err := s.saveLocked(); err != nil {
		return err
	}
	s.dirty = false
	return nil
}

// saveLocked serializes and prunes history until the file fits the budget.
func (s *Store) saveLocked() error {
	limit := s.fileLimit()
	marshal := func() ([]byte, error) {
		return json.MarshalIndent(storeFile{Version: 1, Nodes: s.nodes}, "", "  ")
	}
	b, err := marshal()
	if err != nil {
		return err
	}
	for i := 0; len(b) > int(limit) && i < 8; i++ {
		log.Printf("[store] nodes.json %d bytes over budget %d, halving history", len(b), limit)
		s.trimHistoriesLocked(0.5)
		if b, err = marshal(); err != nil {
			return err
		}
	}
	if len(b) > int(limit) {
		log.Printf("[store] still over budget, dropping all history")
		s.trimHistoriesLocked(0)
		if b, err = marshal(); err != nil {
			return err
		}
	}
	return atomicWrite(s.path, b, 0o644)
}

// SaveNow forces a flush.
func (s *Store) SaveNow() error {
	s.mu.Lock()
	s.dirty = true
	s.mu.Unlock()
	return s.Save()
}

func atomicWrite(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}

// normalizeDisk merges an agent's per-partition details into an aggregate and
// drops the mount points: visitors only ever see total/used sums.
func normalizeDisk(rep *protocol.Report) {
	if rep.Disk.Total == 0 && len(rep.Disks) > 0 {
		var total, used uint64
		for _, d := range rep.Disks {
			total += d.Total
			used += d.Used
		}
		rep.Disk = protocol.DiskUsage{Total: total, Used: used, Count: len(rep.Disks)}
	}
	if rep.Disk.Total > 0 && rep.Disk.Percent == 0 {
		rep.Disk.Percent = float64(rep.Disk.Used) / float64(rep.Disk.Total) * 100
	}
	rep.Disks = nil
}
