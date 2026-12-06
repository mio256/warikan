package main

import (
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

//go:embed static
var staticFS embed.FS

func main() {
	dataDir := envOr("DATA_DIR", "data")
	if err := os.MkdirAll(filepath.Join(dataDir, "uploads"), 0o755); err != nil {
		log.Fatal(err)
	}
	db, err := openDB(filepath.Join(dataDir, "warikan.db"))
	if err != nil {
		log.Fatal(err)
	}
	// With GOOGLE_CLIENT_ID set, Google is the only way in. Without it the
	// unverified email login stays on (for local development).
	clientID := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
	s := &server{db: db, dataDir: dataDir, googleClientID: clientID, google: newGoogleVerifier(clientID)}

	addr := envOr("ADDR", ":8000")
	log.Printf("listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, s.routes()))
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func (s *server) routes() *http.ServeMux {
	mux := http.NewServeMux()

	// pages
	sub, _ := fs.Sub(staticFS, "static")
	index, _ := fs.ReadFile(sub, "index.html")
	privacy, _ := fs.ReadFile(sub, "privacy.html")
	serveIndex := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(index)
	}
	mux.HandleFunc("GET /{$}", serveIndex)
	mux.HandleFunc("GET /c/{email}", serveIndex)
	mux.HandleFunc("GET /privacy", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(privacy)
	})

	// auth (auth.go)
	mux.HandleFunc("GET /api/config", s.handleConfig)
	mux.HandleFunc("POST /auth/google", s.handleGoogleLogin)
	mux.HandleFunc("POST /auth/login", s.handleEmailLogin)
	mux.HandleFunc("POST /auth/logout", s.handleLogout)
	mux.HandleFunc("GET /api/me", s.authed(s.handleGetMe))
	mux.HandleFunc("POST /api/me", s.authed(s.handleRename))

	// user directory (users.go)
	mux.HandleFunc("GET /api/users", s.authed(s.handleListUsers))
	mux.HandleFunc("POST /api/users", s.authed(s.handleAddUser))

	// reading balances and records (views.go)
	mux.HandleFunc("GET /api/dashboard", s.authed(s.handleDashboard))
	mux.HandleFunc("GET /api/history", s.authed(s.handleHistory))
	mux.HandleFunc("GET /api/channels/{email}", s.authed(s.handleChannel))

	// writing records (txs.go, split.go)
	mux.HandleFunc("POST /api/txs", s.authed(s.handleCreateTx))
	mux.HandleFunc("POST /api/splits", s.authed(s.handleSplit))
	mux.HandleFunc("POST /api/txs/{id}/cancel", s.authed(s.handleCancel))
	mux.HandleFunc("POST /api/txs/{id}/revert", s.authed(s.handleRevert))

	// cycle netting (netting.go)
	mux.HandleFunc("GET /api/nettings/suggest", s.authed(s.handleSuggestNetting))
	mux.HandleFunc("POST /api/nettings", s.authed(s.handleApplyNetting))

	// evidence photos (uploads.go)
	mux.HandleFunc("GET /files/{id}/{name}", s.authed(s.handleFile))
	return mux
}
