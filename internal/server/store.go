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
	dirty        bool
}

type storeFile struct {
	Version int              `json:"version"`
	Nodes   map[string]*Node `json:"nodes"`
}

// NewStore loads (or initialises) the node database inside dir.
func NewStore(dir string, maxHistory int, offlineAfter time.Duration) (*Store, error) {
	if maxHistory <= 0 {
		maxHistory = 180
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{
		path:         filepath.Join(dir, "nodes.json"),
		nodes:        map[string]*Node{},
		maxHistory:   maxHistory,
		offlineAfter: offlineAfter,
	}
	if b, err := os.ReadFile(s.path); err == nil {
		var f storeFile
		if err := json.Unmarshal(b, &f); err == nil {
			for id, n := range f.Nodes {
				if n != nil {
					s.nodes[id] = n
				}
			}
		} else {
			log.Printf("[store] nodes.json is corrupt, starting empty: %v", err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	return s, nil
}

// ErrNodeOwned means the node id is already registered by another key.
var ErrNodeOwned = errors.New("node id already registered by another agent key")

// Apply merges a fresh report and returns the stored node.
func (s *Store) Apply(rep protocol.Report, tokenID string) (*Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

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
		Disk: maxDiskPercent(rep.Disks),
		Rx:   rep.Network.RxRate,
		Tx:   rep.Network.TxRate,
	})
	if len(n.History) > s.maxHistory {
		n.History = append([]Sample(nil), n.History[len(n.History)-s.maxHistory:]...)
	}
	s.dirty = true
	return n, nil
}

// Delete removes a node.
func (s *Store) Delete(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.nodes[id]; !ok {
		return false
	}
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

// Save writes the node file if the store changed.
func (s *Store) Save() error {
	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return nil
	}
	s.dirty = false
	f := storeFile{Version: 1, Nodes: s.nodes}
	b, err := json.MarshalIndent(f, "", "  ")
	s.mu.Unlock()
	if err != nil {
		return err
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

func maxDiskPercent(disks []protocol.Disk) float64 {
	var max float64
	for _, d := range disks {
		if d.Percent > max {
			max = d.Percent
		}
	}
	return max
}
