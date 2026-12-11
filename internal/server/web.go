package server

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"
	"strings"
)

//go:embed web/index.html web/app.css web/app.js web/favicon.svg
var webAssets embed.FS

var assetTypes = map[string]string{
	"index.html":  "text/html; charset=utf-8",
	"app.css":     "text/css; charset=utf-8",
	"app.js":      "application/javascript; charset=utf-8",
	"favicon.svg": "image/svg+xml",
}

func (s *Server) writeAsset(w http.ResponseWriter, r *http.Request, name string) {
	ctype, ok := assetTypes[name]
	if !ok {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	b, err := webAssets.ReadFile("web/" + name)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "asset missing")
		return
	}
	sum := sha256.Sum256(b)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	if strings.Contains(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ctype)
	h.Set("ETag", etag)
	// Revalidate every time (cheap 304) so UI updates land immediately
	// after a server upgrade; the content hash ETag prevents stale assets.
	h.Set("Cache-Control", "no-cache")
	_, _ = w.Write(b)
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		writeError(w, http.StatusNotFound, "not found")
		return
	}
	s.writeAsset(w, r, "index.html")
}

func (s *Server) handleAsset(w http.ResponseWriter, r *http.Request) {
	s.writeAsset(w, r, r.PathValue("name"))
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	s.writeAsset(w, r, "favicon.svg")
}
