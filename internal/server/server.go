package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ziyuan77-gev/server_info/internal/protocol"
)

// Config holds all server tunables.
type Config struct {
	Listen       string
	DataDir      string
	DownloadDir  string
	AdminToken   string
	OfflineAfter time.Duration
	MaxHistory   int
	Interval     int
	PublicURL    string
	TLSCert      string
	TLSKey       string
	Verbose      bool
}

// Server is the HTTP front end and node registry.
type Server struct {
	cfg     Config
	store   *Store
	tokens  *TokenStore
	hub     *Hub
	nonces  *nonceCache
	started time.Time
	reports atomic.Uint64
	rejects atomic.Uint64
}

// New validates the config and loads persisted state.
func New(cfg Config) (*Server, error) {
	if cfg.Listen == "" {
		cfg.Listen = ":8080"
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "./data"
	}
	if cfg.OfflineAfter <= 0 {
		cfg.OfflineAfter = 90 * time.Second
	}
	if cfg.MaxHistory <= 0 {
		cfg.MaxHistory = 180
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 15
	}
	if cfg.DownloadDir == "" {
		cfg.DownloadDir = "./dist"
	}
	store, err := NewStore(cfg.DataDir, cfg.MaxHistory, cfg.OfflineAfter)
	if err != nil {
		return nil, err
	}
	tokens, err := NewTokenStore(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	return &Server{
		cfg:     cfg,
		store:   store,
		tokens:  tokens,
		hub:     newHub(),
		nonces:  newNonceCache(10 * time.Minute),
		started: time.Now(),
	}, nil
}

// Store exposes the node store (used by CLI helpers and tests).
func (s *Server) Store() *Store { return s.store }

// Tokens exposes the token store (used by CLI helpers and tests).
func (s *Server) Tokens() *TokenStore { return s.tokens }

// Handler builds the full middleware-wrapped router.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /assets/{name}", s.handleAsset)
	mux.HandleFunc("GET /favicon.svg", s.handleFavicon)
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /api/meta", s.handleMeta)
	mux.HandleFunc("GET /api/nodes", s.handleNodes)
	mux.HandleFunc("GET /api/nodes/{id}", s.handleNode)
	mux.HandleFunc("GET /api/stream", s.handleStream)
	mux.HandleFunc("POST /api/report", s.handleReport)
	mux.HandleFunc("GET /download/{name}", s.handleDownload)

	mux.HandleFunc("GET /api/admin/check", s.requireAdmin(s.handleAdminCheck))
	mux.HandleFunc("GET /api/admin/tokens", s.requireAdmin(s.handleAdminListTokens))
	mux.HandleFunc("POST /api/admin/tokens", s.requireAdmin(s.handleAdminCreateToken))
	mux.HandleFunc("DELETE /api/admin/tokens/{id}", s.requireAdmin(s.handleAdminDeleteToken))
	mux.HandleFunc("POST /api/admin/tokens/{id}/reset", s.requireAdmin(s.handleAdminResetToken))
	mux.HandleFunc("DELETE /api/admin/nodes/{id}", s.requireAdmin(s.handleAdminDeleteNode))

	return s.withRecovery(s.withSecurity(s.withLogging(mux)))
}

// Run serves HTTP until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	srv := &http.Server{
		Addr:              s.cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          log.New(os.Stderr, "[http] ", log.LstdFlags),
	}
	ln, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		return err
	}

	go s.background(ctx)

	errc := make(chan error, 1)
	go func() {
		if s.cfg.TLSCert != "" && s.cfg.TLSKey != "" {
			cert, err := tls.LoadX509KeyPair(s.cfg.TLSCert, s.cfg.TLSKey)
			if err != nil {
				errc <- err
				return
			}
			srv.TLSConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
			log.Printf("[server] https listening on %s", ln.Addr())
			errc <- srv.ServeTLS(ln, "", "")
			return
		}
		log.Printf("[server] http listening on %s", ln.Addr())
		errc <- srv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		_ = s.store.Save()
		return nil
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

func (s *Server) background(ctx context.Context) {
	saveTicker := time.NewTicker(10 * time.Second)
	pushTicker := time.NewTicker(2 * time.Second)
	defer saveTicker.Stop()
	defer pushTicker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-saveTicker.C:
			if err := s.store.Save(); err != nil {
				log.Printf("[store] save failed: %v", err)
			}
		case <-pushTicker.C:
			if s.hub.Count() == 0 {
				continue
			}
			b, err := json.Marshal(s.snapshot(true, 60))
			if err != nil {
				continue
			}
			s.hub.Broadcast(b)
		}
	}
}

// Hub is a tiny fan-out broadcaster for SSE clients.
type Hub struct {
	mu   sync.Mutex
	subs map[chan []byte]struct{}
}

func newHub() *Hub { return &Hub{subs: map[chan []byte]struct{}{}} }

// Count returns the number of connected SSE clients.
func (h *Hub) Count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// Subscribe registers a new client channel.
func (h *Hub) Subscribe() chan []byte {
	ch := make(chan []byte, 8)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

// Unsubscribe removes a client channel.
func (h *Hub) Unsubscribe(ch chan []byte) {
	h.mu.Lock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
	h.mu.Unlock()
}

// Broadcast sends to every subscriber, dropping slow consumers.
func (h *Hub) Broadcast(b []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- b:
		default:
		}
	}
}

// nonceCache prevents replay of signed requests.
type nonceCache struct {
	mu    sync.Mutex
	items map[string]time.Time
	ttl   time.Duration
}

func newNonceCache(ttl time.Duration) *nonceCache {
	return &nonceCache{items: map[string]time.Time{}, ttl: ttl}
}

// Add records a nonce, returning false if it was already used.
func (c *nonceCache) Add(nonce string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if len(c.items) > 20000 {
		for k, t := range c.items {
			if now.Sub(t) > c.ttl {
				delete(c.items, k)
			}
		}
	}
	if t, ok := c.items[nonce]; ok && now.Sub(t) < c.ttl {
		return false
	}
	c.items[nonce] = now
	return true
}

func (s *Server) withSecurity(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy",
			"default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'")
		next.ServeHTTP(w, r)
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/stream" || r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}
		if sw.status >= 400 || s.cfg.Verbose {
			log.Printf("[http] %s %s %d %dB %s", r.Method, r.URL.Path, sw.status, sw.bytes, time.Since(start).Round(time.Millisecond))
		}
	})
}

func (s *Server) withRecovery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("[http] panic on %s: %v", r.URL.Path, rec)
				writeJSON(w, http.StatusInternalServerError, protocol.ErrorResponse{Error: "internal error"})
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, protocol.ErrorResponse{Error: msg})
}

// DownloadDir returns the directory serving /download/.
func (s *Server) DownloadDir() string {
	abs, err := filepath.Abs(s.cfg.DownloadDir)
	if err != nil {
		return s.cfg.DownloadDir
	}
	return abs
}

// PublicURL guesses the externally reachable base URL from a request.
func (s *Server) PublicURL(r *http.Request) string {
	if s.cfg.PublicURL != "" {
		return strings.TrimRight(s.cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p == "https" || p == "http" {
		scheme = p
	}
	host := r.Host
	if host == "" {
		host = s.cfg.Listen
	}
	return scheme + "://" + host
}
