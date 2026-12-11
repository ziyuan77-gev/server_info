package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// requireAdmin guards /api/admin/* with the configured admin token.
func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.AdminToken == "" {
			writeError(w, http.StatusServiceUnavailable,
				"admin API disabled: start the server with -admin-token or create keys with `serverinfo-server token create`")
			return
		}
		auth := r.Header.Get("Authorization")
		token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
		if token == "" {
			token = r.Header.Get("X-Admin-Token")
		}
		if !AdminTokenEqual(token, s.cfg.AdminToken) {
			s.rejects.Add(1)
			writeError(w, http.StatusUnauthorized, "invalid admin token")
			return
		}
		next(w, r)
	}
}

func (s *Server) handleAdminCheck(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminListTokens(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"tokens":     s.tokens.List(),
		"public_url": s.PublicURL(r),
	})
}

func (s *Server) handleAdminCreateToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label string `json:"label"`
		ID    string `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "invalid json body")
		return
	}
	tok, tokenString, err := s.tokens.Create(req.Label, req.ID)
	if err != nil {
		if err == ErrTokenExists {
			writeError(w, http.StatusConflict, "token id already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	base := s.PublicURL(r)
	pub := TokenPublic{ID: tok.ID, Label: tok.Label, Created: tok.Created}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":           true,
		"token":        pub,
		"token_string": tokenString,
		"install":      installSnippets(base, tokenString),
	})
}

func installSnippets(base, token string) map[string]string {
	return map[string]string{
		"bash": fmt.Sprintf(
			"curl -fsSL %s/download/install.sh -o install.sh && sudo bash install.sh --mode agent --server %s --token '%s'",
			base, base, token),
		"powershell": fmt.Sprintf(
			"iwr %s/download/install.ps1 -OutFile install.ps1; powershell -ExecutionPolicy Bypass -File .\\install.ps1 -Mode agent -ServerUrl %s -Token '%s'",
			base, base, token),
		"manual": fmt.Sprintf(
			"serverinfo-agent -server %s -token '%s'", base, token),
	}
}

func (s *Server) handleAdminDeleteToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.tokens.Delete(id); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	log.Printf("[admin] token %q deleted", id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminResetToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.tokens.ResetNodes(id); err != nil {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	log.Printf("[admin] token %q node binding reset", id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAdminDeleteNode(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.store.Delete(id) {
		writeError(w, http.StatusNotFound, "node not found")
		return
	}
	log.Printf("[admin] node %q deleted", id)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

var downloadName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !downloadName.MatchString(name) {
		writeError(w, http.StatusBadRequest, "invalid file name")
		return
	}
	dir := s.DownloadDir()
	path := filepath.Join(dir, filepath.Base(name))
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		writeError(w, http.StatusNotFound, "file not found")
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("Cache-Control", "public, max-age=60")
	http.ServeFile(w, r, path)
}
