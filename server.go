package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
)

type server struct {
	db             *sql.DB
	dataDir        string
	googleClientID string // "" = development email login
	google         *googleVerifier
}

const maxAmount = 100_000_000

func newID(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

type authedHandler func(w http.ResponseWriter, r *http.Request, me User)

// authed wraps a handler that needs a signed-in user.
func (s *server) authed(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		me, ok := currentUser(s.db, r)
		if !ok {
			fail(w, 401, "ログインしてください")
			return
		}
		h(w, r, me)
	}
}

// uploadDir is where the evidence photos of one tx live.
func (s *server) uploadDir(txid string) string {
	return filepath.Join(s.dataDir, "uploads", txid)
}

// decodeJSON reads a small JSON body into v.
func decodeJSON(w http.ResponseWriter, r *http.Request, limit int64, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

// checkName trims a display name and checks its length (at most 30 characters).
func checkName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	return name, len([]rune(name)) <= 30
}

// newTx is a row to insert into txs. Records take effect at once, so the
// row is stored as accepted with created_at = decided_at.
type newTx struct {
	ID, Kind                    string
	Creditor, Debtor, Proposer  int64
	Amount                      int64
	Memo, Link                  string
	Images                      []string
	SplitID, NettingID, Reverts string
}

func insertTx(q querier, t newTx) error {
	if t.Images == nil {
		t.Images = []string{}
	}
	imgs, _ := json.Marshal(t.Images)
	t0 := now()
	_, err := q.Exec(`INSERT INTO txs (id, kind, creditor_id, debtor_id, proposer_id, amount, memo, link, images, status, split_id, netting_id, reverts_id, created_at, decided_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'accepted', ?, ?, ?, ?, ?)`,
		t.ID, t.Kind, t.Creditor, t.Debtor, t.Proposer, t.Amount, t.Memo, t.Link, string(imgs), t.SplitID, t.NettingID, t.Reverts, t0, t0)
	return err
}
