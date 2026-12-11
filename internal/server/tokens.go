package server

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Token is one agent credential. The secret is required on the server side to
// verify HMAC signatures, so the token file must be kept private (0600).
type Token struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	Secret   string    `json:"secret"`
	Created  time.Time `json:"created"`
	Nodes    []string  `json:"nodes,omitempty"`
	LastSeen time.Time `json:"last_seen,omitempty"`
}

// Public returns a copy without the secret.
type TokenPublic struct {
	ID       string    `json:"id"`
	Label    string    `json:"label"`
	Created  time.Time `json:"created"`
	Nodes    []string  `json:"nodes"`
	LastSeen time.Time `json:"last_seen,omitempty"`
}

// TokenStore is the persistent set of agent keys.
type TokenStore struct {
	mu      sync.RWMutex
	path    string
	tokens  map[string]*Token
	modTime time.Time
}

type tokenFile struct {
	Version int      `json:"version"`
	Tokens  []*Token `json:"tokens"`
}

var (
	// ErrTokenExists is returned when an id is already taken.
	ErrTokenExists = errors.New("token id already exists")
	// ErrTokenNotFound is returned for unknown ids.
	ErrTokenNotFound = errors.New("token not found")
)

// NewTokenStore loads tokens from dir/tokens.json.
func NewTokenStore(dir string) (*TokenStore, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ts := &TokenStore{path: filepath.Join(dir, "tokens.json"), tokens: map[string]*Token{}}
	if err := ts.loadLocked(); err != nil {
		return nil, err
	}
	return ts, nil
}

// loadLocked (re)reads the token file when it changed on disk. This makes keys
// created with `serverinfo-server token create` usable without a restart.
func (ts *TokenStore) loadLocked() error {
	st, err := os.Stat(ts.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !st.ModTime().After(ts.modTime) {
		return nil
	}
	b, err := os.ReadFile(ts.path)
	if err != nil {
		return err
	}
	var f tokenFile
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("parse %s: %w", ts.path, err)
	}
	tokens := make(map[string]*Token, len(f.Tokens))
	for _, t := range f.Tokens {
		if t != nil && t.ID != "" {
			tokens[t.ID] = t
		}
	}
	ts.tokens = tokens
	ts.modTime = st.ModTime()
	return nil
}

// refresh reloads the token file if it changed.
func (ts *TokenStore) refresh() {
	ts.mu.Lock()
	if err := ts.loadLocked(); err != nil {
		fmt.Fprintf(os.Stderr, "[tokens] reload failed: %v\n", err)
	}
	ts.mu.Unlock()
}

// Path returns the backing file location.
func (ts *TokenStore) Path() string { return ts.path }

func (ts *TokenStore) save() error {
	f := tokenFile{Version: 1, Tokens: make([]*Token, 0, len(ts.tokens))}
	for _, t := range ts.tokens {
		f.Tokens = append(f.Tokens, t)
	}
	sort.Slice(f.Tokens, func(i, j int) bool { return f.Tokens[i].Created.Before(f.Tokens[j].Created) })
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	// Remember the owner: `sudo serverinfo-server token create` runs as root,
	// but the service user must still be able to read the keys afterwards.
	uid, gid, hadOwner := fileOwner(ts.path)
	if err := atomicWrite(ts.path, b, 0o600); err != nil {
		return err
	}
	preserveOwner(ts.path, uid, gid, hadOwner)
	if st, err := os.Stat(ts.path); err == nil {
		ts.modTime = st.ModTime()
	}
	return nil
}

// Create generates a new token. The returned string ("id.secret") is only
// shown once and must be configured on the agent.
func (ts *TokenStore) Create(label, id string) (*Token, string, error) {
	label = strings.TrimSpace(label)
	id = strings.TrimSpace(strings.ToLower(id))
	if label == "" {
		label = "agent"
	}
	secret, err := randomHex(32)
	if err != nil {
		return nil, "", err
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if id == "" {
		id = slug(label)
		if id == "" {
			id = "agent"
		}
		for i := 0; ; i++ {
			candidate := id
			if i > 0 {
				candidate = fmt.Sprintf("%s-%d", id, i+1)
			}
			if _, exists := ts.tokens[candidate]; !exists {
				id = candidate
				break
			}
		}
	} else if _, exists := ts.tokens[id]; exists {
		return nil, "", ErrTokenExists
	}
	t := &Token{ID: id, Label: label, Secret: secret, Created: time.Now().UTC()}
	ts.tokens[id] = t
	if err := ts.save(); err != nil {
		delete(ts.tokens, id)
		return nil, "", err
	}
	cp := *t
	return &cp, id + "." + secret, nil
}

// Get returns a copy of the token.
func (ts *TokenStore) Get(id string) (*Token, bool) {
	ts.refresh()
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	t, ok := ts.tokens[id]
	if !ok {
		return nil, false
	}
	cp := *t
	cp.Nodes = append([]string(nil), t.Nodes...)
	return &cp, true
}

// List returns all tokens without secrets.
func (ts *TokenStore) List() []TokenPublic {
	ts.refresh()
	ts.mu.RLock()
	defer ts.mu.RUnlock()
	out := make([]TokenPublic, 0, len(ts.tokens))
	for _, t := range ts.tokens {
		out = append(out, TokenPublic{
			ID: t.ID, Label: t.Label, Created: t.Created,
			Nodes: append([]string(nil), t.Nodes...), LastSeen: t.LastSeen,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// Delete removes a token.
func (ts *TokenStore) Delete(id string) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if _, ok := ts.tokens[id]; !ok {
		return ErrTokenNotFound
	}
	drop := ts.tokens[id]
	delete(ts.tokens, id)
	if err := ts.save(); err != nil {
		ts.tokens[id] = drop
		return err
	}
	return nil
}

// BindNode authorises nodeID for the token, binding it on first use.
// It returns false when the token already belongs to a different node.
func (ts *TokenStore) BindNode(keyID, nodeID string) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.tokens[keyID]
	if !ok {
		return false
	}
	t.LastSeen = time.Now().UTC()
	if len(t.Nodes) == 0 {
		t.Nodes = []string{nodeID}
		if err := ts.save(); err != nil {
			t.Nodes = nil
			return false
		}
		return true
	}
	for _, n := range t.Nodes {
		if n == nodeID {
			return true
		}
	}
	return false
}

// ResetNodes clears the node binding of a token so it can be reused.
func (ts *TokenStore) ResetNodes(id string) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.tokens[id]
	if !ok {
		return ErrTokenNotFound
	}
	old := t.Nodes
	t.Nodes = nil
	if err := ts.save(); err != nil {
		t.Nodes = old
		return err
	}
	return nil
}

// AdminTokenEqual compares the configured admin token in constant time.
func AdminTokenEqual(got, want string) bool {
	if want == "" || got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func slug(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == ' ' || r == '_' || r == '-' || r == '.':
			if b.Len() > 0 && !strings.HasSuffix(b.String(), "-") {
				b.WriteByte('-')
			}
		}
	}
	return strings.Trim(b.String(), "-")
}
