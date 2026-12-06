package main

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

//go:embed static
var staticFS embed.FS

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

var (
	imgExt = map[string]string{"image/jpeg": ".jpg", "image/png": ".png", "image/gif": ".gif", "image/webp": ".webp"}
	fileRe = regexp.MustCompile(`^[a-f0-9]{24}\.(jpg|png|gif|webp)$`)
	idRe   = regexp.MustCompile(`^[a-f0-9]{16}$`)
)

const (
	maxImages   = 5
	maxImgBytes = 8 << 20
	maxAmount   = 100_000_000
)

var kindOK = map[string]bool{"expense": true, "payment": true, "adjust": true}

// TxView is a tx as seen by one of its two parties.
type TxView struct {
	ID           string   `json:"id"`
	Kind         string   `json:"kind"`
	Amount       int64    `json:"amount"`
	Delta        int64    `json:"delta"` // + : peer owes me more, - : I owe peer more
	Peer         User     `json:"peer"`
	ByMe         bool     `json:"byMe"`
	Memo         string   `json:"memo"`
	Link         string   `json:"link"`
	Images       []string `json:"images"`
	Status       string   `json:"status"`
	SplitID      string   `json:"splitId,omitempty"`
	NettingID    string   `json:"nettingId,omitempty"`
	RevertsID    string   `json:"revertsId,omitempty"`
	RevertsKind  string   `json:"revertsKind,omitempty"`
	RevertsMemo  string   `json:"revertsMemo,omitempty"`
	RevertedBy   string   `json:"revertedBy,omitempty"`
	CreatedAt    int64    `json:"createdAt"`
	DecidedAt    int64    `json:"decidedAt,omitempty"`
	Nonce        int      `json:"nonce,omitempty"`
	BalanceAfter *int64   `json:"balanceAfter,omitempty"`
}

func viewTx(t Tx, me int64) TxView {
	v := TxView{ID: t.ID, Kind: t.Kind, Amount: t.Amount, ByMe: t.Proposer.ID == me, Memo: t.Memo, Link: t.Link,
		Images: t.Images, Status: t.Status, SplitID: t.SplitID, NettingID: t.NettingID, CreatedAt: t.CreatedAt, DecidedAt: t.DecidedAt,
		RevertsID: t.RevertsID, RevertsKind: t.RevertsKind, RevertsMemo: t.RevertsMemo, RevertedBy: t.RevertedBy}
	if t.Creditor.ID == me {
		v.Delta, v.Peer = t.Amount, t.Debtor
	} else {
		v.Delta, v.Peer = -t.Amount, t.Creditor
	}
	return v
}

func myTxs(q querier, me int64, extra string, args ...any) ([]Tx, error) {
	rows, err := q.Query(txSelect+`WHERE (t.creditor_id = ? OR t.debtor_id = ?) `+extra, append([]any{me, me}, args...)...)
	if err != nil {
		return nil, err
	}
	return scanTxs(rows)
}

func main() {
	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		dataDir = "data"
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "uploads"), 0o755); err != nil {
		log.Fatal(err)
	}
	db, err := openDB(filepath.Join(dataDir, "warikan.db"))
	if err != nil {
		log.Fatal(err)
	}
	uploadDir := func(txid string) string { return filepath.Join(dataDir, "uploads", txid) }

	sub, _ := fs.Sub(staticFS, "static")
	index, _ := fs.ReadFile(sub, "index.html")
	mux := http.NewServeMux()
	serveIndex := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Write(index)
	}
	mux.HandleFunc("GET /{$}", serveIndex)
	mux.HandleFunc("GET /c/{email}", serveIndex)
	privacy, _ := fs.ReadFile(sub, "privacy.html")
	mux.HandleFunc("GET /privacy", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(privacy)
	})

	// authed wraps a handler that needs a signed-in user.
	authed := func(h func(w http.ResponseWriter, r *http.Request, me User)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			me, ok := currentUser(db, r)
			if !ok {
				fail(w, 401, "ログインしてください")
				return
			}
			h(w, r, me)
		}
	}

	// ---- auth ----
	// With GOOGLE_CLIENT_ID set, Google is the only way in. Without it the
	// unverified email login stays on (for local development).
	googleClientID := strings.TrimSpace(os.Getenv("GOOGLE_CLIENT_ID"))
	gv := newGoogleVerifier(googleClientID)
	mux.HandleFunc("GET /api/config", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"googleClientId": googleClientID, "emailLogin": googleClientID == ""})
	})
	mux.HandleFunc("POST /auth/google", func(w http.ResponseWriter, r *http.Request) {
		if googleClientID == "" {
			fail(w, 404, "Googleログインは設定されていません")
			return
		}
		var req struct{ Credential string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&req) != nil || req.Credential == "" {
			fail(w, 400, "不正なリクエストです")
			return
		}
		c, err := gv.Verify(req.Credential)
		if err != nil {
			log.Printf("google login rejected: %v", err)
			fail(w, 401, "Googleログインを確認できませんでした")
			return
		}
		email, ok := normEmail(c.Email)
		if !ok {
			fail(w, 400, "このGoogleアカウントのメールアドレスは使えません")
			return
		}
		// Keep a name the user already chose; use Google's only for new accounts.
		name := ""
		var existing string
		if db.QueryRow(`SELECT name FROM users WHERE email = ?`, email).Scan(&existing) != nil || existing == "" {
			rs := []rune(strings.TrimSpace(c.Name))
			if len(rs) > 30 {
				rs = rs[:30]
			}
			name = string(rs)
		}
		u, err := startSession(db, w, r, email, name)
		if err != nil {
			fail(w, 500, "ログインに失敗しました")
			return
		}
		writeJSON(w, 200, u)
	})
	mux.HandleFunc("POST /auth/login", func(w http.ResponseWriter, r *http.Request) {
		if googleClientID != "" {
			fail(w, 403, "Googleアカウントでログインしてください")
			return
		}
		var req struct{ Email, Name string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
			fail(w, 400, "不正なリクエストです")
			return
		}
		email, ok := normEmail(req.Email)
		if !ok {
			fail(w, 400, "メールアドレスの形式が正しくありません")
			return
		}
		name := strings.TrimSpace(req.Name)
		if len([]rune(name)) > 30 {
			fail(w, 400, "名前は30文字以内にしてください")
			return
		}
		u, err := startSession(db, w, r, email, name)
		if err != nil {
			fail(w, 500, "ログインに失敗しました")
			return
		}
		writeJSON(w, 200, u)
	})
	mux.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		endSession(db, w, r)
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /api/me", authed(func(w http.ResponseWriter, r *http.Request, me User) { writeJSON(w, 200, me) }))
	mux.HandleFunc("POST /api/me", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		var req struct{ Name string }
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
		name := strings.TrimSpace(req.Name)
		if name == "" || len([]rune(name)) > 30 {
			fail(w, 400, "名前を入力してください（30文字以内）")
			return
		}
		db.Exec(`UPDATE users SET name = ? WHERE id = ?`, name, me.ID)
		me.Name = name
		writeJSON(w, 200, me)
	}))

	// ---- user directory: everyone who has signed in or been added ----
	mux.HandleFunc("GET /api/users", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		rows, err := db.Query(`SELECT id, email, name FROM users WHERE id != ? ORDER BY CASE WHEN name = '' THEN email ELSE name END COLLATE NOCASE`, me.ID)
		if err != nil {
			fail(w, 500, "読み込みに失敗しました")
			return
		}
		defer rows.Close()
		list := []User{}
		for rows.Next() {
			var u User
			rows.Scan(&u.ID, &u.Email, &u.Name)
			list = append(list, u)
		}
		writeJSON(w, 200, list)
	}))
	mux.HandleFunc("POST /api/users", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		var req struct{ Email, Name string }
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
			fail(w, 400, "不正なリクエストです")
			return
		}
		email, ok := normEmail(req.Email)
		if !ok {
			fail(w, 400, "メールアドレスの形式が正しくありません")
			return
		}
		if email == me.Email {
			fail(w, 400, "自分自身は追加できません")
			return
		}
		name := strings.TrimSpace(req.Name)
		if len([]rune(name)) > 30 {
			fail(w, 400, "名前は30文字以内にしてください")
			return
		}
		u, err := userByEmail(db, email)
		if err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
		// A name given by someone else only fills a blank; it never renames an existing user.
		if name != "" && u.Name == "" {
			db.Exec(`UPDATE users SET name = ? WHERE id = ? AND name = ''`, name, u.ID)
			u.Name = name
		}
		writeJSON(w, 200, u)
	}))

	// ---- dashboard ----
	mux.HandleFunc("GET /api/dashboard", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		txs, err := myTxs(db, me.ID, `ORDER BY t.created_at DESC, t.rowid DESC`)
		if err != nil {
			fail(w, 500, "読み込みに失敗しました")
			return
		}
		type channel struct {
			Peer    User  `json:"peer"`
			Balance int64 `json:"balance"`
			LastAt  int64 `json:"lastAt"`
		}
		chans := map[string]*channel{}
		var order []string
		recent := []TxView{}
		var owedToMe, iOwe int64
		for _, t := range txs {
			v := viewTx(t, me.ID)
			c := chans[v.Peer.Email]
			if c == nil {
				c = &channel{Peer: v.Peer, LastAt: t.CreatedAt}
				chans[v.Peer.Email] = c
				order = append(order, v.Peer.Email)
			}
			if t.Status == "accepted" {
				c.Balance += v.Delta
			}
			if len(recent) < 15 {
				recent = append(recent, v)
			}
		}
		list := []channel{}
		for _, e := range order {
			c := chans[e]
			if c.Balance > 0 {
				owedToMe += c.Balance
			} else {
				iOwe -= c.Balance
			}
			list = append(list, *c)
		}
		nets, err := myNettings(db, me.ID)
		if err != nil {
			fail(w, 500, "読み込みに失敗しました")
			return
		}
		writeJSON(w, 200, map[string]any{"me": me, "channels": list,
			"recent": recent, "nettings": nets, "owedToMe": owedToMe, "iOwe": iOwe})
	}))

	// ---- history: all my records, newest first, paged ----
	mux.HandleFunc("GET /api/history", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if offset < 0 {
			offset = 0
		}
		if limit <= 0 || limit > 100 {
			limit = 20
		}
		// fetch one extra row to know whether there is more
		txs, err := myTxs(db, me.ID, `ORDER BY t.created_at DESC, t.rowid DESC LIMIT ? OFFSET ?`, limit+1, offset)
		if err != nil {
			fail(w, 500, "読み込みに失敗しました")
			return
		}
		more := len(txs) > limit
		if more {
			txs = txs[:limit]
		}
		views := make([]TxView, len(txs))
		for i, t := range txs {
			views[i] = viewTx(t, me.ID)
		}
		writeJSON(w, 200, map[string]any{"txs": views, "more": more})
	}))

	// ---- channel (pair) ----
	mux.HandleFunc("GET /api/channels/{email}", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		email, ok := normEmail(r.PathValue("email"))
		if !ok || email == me.Email {
			fail(w, 404, "相手が見つかりません")
			return
		}
		peer := User{Email: email}
		if err := db.QueryRow(`SELECT id, name FROM users WHERE email = ?`, email).Scan(&peer.ID, &peer.Name); err != nil {
			writeJSON(w, 200, map[string]any{"peer": peer, "balance": 0, "txs": []TxView{}, "nonce": 0})
			return
		}
		txs, err := myTxs(db, me.ID, `AND (t.creditor_id = ? OR t.debtor_id = ?) ORDER BY t.created_at, t.rowid`, peer.ID, peer.ID)
		if err != nil {
			fail(w, 500, "読み込みに失敗しました")
			return
		}
		// Number accepted updates in the order they were accepted, like channel state nonces.
		views := make([]TxView, len(txs))
		var acc []int
		for i, t := range txs {
			views[i] = viewTx(t, me.ID)
			if t.Status == "accepted" {
				acc = append(acc, i)
			}
		}
		sort.SliceStable(acc, func(a, b int) bool { return txs[acc[a]].DecidedAt < txs[acc[b]].DecidedAt })
		var bal int64
		for n, i := range acc {
			bal += views[i].Delta
			b := bal
			views[i].Nonce, views[i].BalanceAfter = n+1, &b
		}
		for i, j := 0, len(views)-1; i < j; i, j = i+1, j-1 {
			views[i], views[j] = views[j], views[i]
		}
		writeJSON(w, 200, map[string]any{"peer": peer, "balance": bal, "txs": views, "nonce": len(acc)})
	}))

	// ---- propose a tx (multipart so evidence photos can ride along) ----
	mux.HandleFunc("POST /api/txs", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		r.Body = http.MaxBytesReader(w, r.Body, maxImages*maxImgBytes+(1<<20))
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			fail(w, 400, "アップロードが大きすぎます（画像は1枚8MBまで）")
			return
		}
		defer r.MultipartForm.RemoveAll()
		kind := r.FormValue("kind")
		if !kindOK[kind] {
			fail(w, 400, "種類が正しくありません")
			return
		}
		peerEmail, ok := normEmail(r.FormValue("peer"))
		if !ok {
			fail(w, 400, "相手のメールアドレスを正しく入力してください")
			return
		}
		if peerEmail == me.Email {
			fail(w, 400, "自分自身とは記録できません")
			return
		}
		amount, _ := strconv.ParseInt(r.FormValue("amount"), 10, 64)
		if amount <= 0 || amount > maxAmount {
			fail(w, 400, "金額は1〜1億円で入力してください")
			return
		}
		creditorIsMe := r.FormValue("creditor") == "me"
		if r.FormValue("creditor") != "me" && r.FormValue("creditor") != "peer" {
			fail(w, 400, "方向を選んでください")
			return
		}
		memo := strings.TrimSpace(r.FormValue("memo"))
		link := strings.TrimSpace(r.FormValue("link"))
		if len([]rune(memo)) > 500 {
			fail(w, 400, "メモは500文字以内にしてください")
			return
		}
		if kind == "expense" && memo == "" {
			fail(w, 400, "内容を入力してください")
			return
		}
		if msg := checkLink(link); msg != "" {
			fail(w, 400, msg)
			return
		}
		imgs, msg := readImages(r)
		if msg != "" {
			fail(w, 400, msg)
			return
		}
		peer, err := userByEmail(db, peerEmail)
		if err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
		id := newID(8)
		names, err := saveImages(uploadDir(id), imgs)
		if err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
		cred, debt := peer.ID, me.ID
		if creditorIsMe {
			cred, debt = me.ID, peer.ID
		}
		imgJSON, _ := json.Marshal(names)
		t0 := now()
		if _, err := db.Exec(`INSERT INTO txs (id, kind, creditor_id, debtor_id, proposer_id, amount, memo, link, images, status, created_at, decided_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'accepted', ?, ?)`, id, kind, cred, debt, me.ID, amount, memo, link, string(imgJSON), t0, t0); err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
		t, _ := txByID(db, id)
		writeJSON(w, 201, viewTx(*t, me.ID))
	}))

	// ---- split: I paid, divide among people by weight; one tx per other person ----
	// Multipart: total, memo, link, images, myWeight (0 = I'm not part of it),
	// members = JSON [{email, weight}].
	mux.HandleFunc("POST /api/splits", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		r.Body = http.MaxBytesReader(w, r.Body, maxImages*maxImgBytes+(1<<20))
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			fail(w, 400, "アップロードが大きすぎます（画像は1枚8MBまで）")
			return
		}
		defer r.MultipartForm.RemoveAll()
		memo := strings.TrimSpace(r.FormValue("memo"))
		link := strings.TrimSpace(r.FormValue("link"))
		if len([]rune(memo)) > 500 {
			fail(w, 400, "メモは500文字以内にしてください")
			return
		}
		if msg := checkLink(link); msg != "" {
			fail(w, 400, msg)
			return
		}
		total, _ := strconv.ParseInt(r.FormValue("total"), 10, 64)
		if total <= 0 || total > maxAmount {
			fail(w, 400, "金額は1〜1億円で入力してください")
			return
		}
		myWeight, err := strconv.ParseInt(r.FormValue("myWeight"), 10, 64)
		if err != nil || myWeight < 0 || myWeight > maxWeight {
			fail(w, 400, "割合は1〜99で入力してください")
			return
		}
		var reqMembers []struct {
			Email  string `json:"email"`
			Weight int64  `json:"weight"`
		}
		if json.Unmarshal([]byte(r.FormValue("members")), &reqMembers) != nil {
			fail(w, 400, "不正なリクエストです")
			return
		}
		seen := map[string]bool{}
		var emails []string
		weights := []int64{}
		for _, m := range reqMembers {
			e, ok := normEmail(m.Email)
			if !ok {
				fail(w, 400, "メールアドレスの形式が正しくありません: "+m.Email)
				return
			}
			if e == me.Email || seen[e] {
				fail(w, 400, "同じ人が重複しています")
				return
			}
			if m.Weight < 1 || m.Weight > maxWeight {
				fail(w, 400, "割合は1〜99で入力してください")
				return
			}
			seen[e] = true
			emails = append(emails, e)
			weights = append(weights, m.Weight)
		}
		if len(emails) == 0 || len(emails) > 30 {
			fail(w, 400, "相手を1〜30人選んでください")
			return
		}
		shares := splitShares(total, myWeight, weights)
		for _, s := range shares {
			if s <= 0 {
				fail(w, 400, "金額が少なすぎて割り切れません")
				return
			}
		}
		imgs, msg := readImages(r)
		if msg != "" {
			fail(w, 400, msg)
			return
		}
		n := len(emails)
		if myWeight > 0 {
			n++
		}
		note := fmt.Sprintf("割り勘・総額 %s・%d人", yenStr(total), n)
		if memo == "" {
			memo = note
		} else {
			memo += "（" + note + "）"
		}
		sid := newID(8)
		dbtx, err := db.Begin()
		if err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
		defer dbtx.Rollback()
		var saved []string // tx ids with files on disk, removed if we fail
		cleanup := func() {
			for _, id := range saved {
				os.RemoveAll(uploadDir(id))
			}
		}
		for i, e := range emails {
			peer, err := userByEmail(dbtx, e)
			if err != nil {
				cleanup()
				fail(w, 500, "保存に失敗しました")
				return
			}
			id := newID(8)
			names, err := saveImages(uploadDir(id), imgs) // each tx keeps its own copy, so access stays per pair
			if len(names) > 0 {
				saved = append(saved, id)
			}
			if err != nil {
				cleanup()
				fail(w, 500, "保存に失敗しました")
				return
			}
			imgJSON, _ := json.Marshal(names)
			t0 := now()
			if _, err := dbtx.Exec(`INSERT INTO txs (id, kind, creditor_id, debtor_id, proposer_id, amount, memo, link, images, status, split_id, created_at, decided_at)
				VALUES (?, 'expense', ?, ?, ?, ?, ?, ?, ?, 'accepted', ?, ?, ?)`, id, me.ID, peer.ID, me.ID, shares[i], memo, link, string(imgJSON), sid, t0, t0); err != nil {
				cleanup()
				fail(w, 500, "保存に失敗しました")
				return
			}
		}
		if dbtx.Commit() != nil {
			cleanup()
			fail(w, 500, "保存に失敗しました")
			return
		}
		writeJSON(w, 201, map[string]any{"splitId": sid, "shares": shares, "count": len(emails)})
	}))

	// ---- cancel: whoever recorded it can take it back (no approval step) ----
	mux.HandleFunc("POST /api/txs/{id}/cancel", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		t, err := txByID(db, r.PathValue("id"))
		if err != nil || (t.Creditor.ID != me.ID && t.Debtor.ID != me.ID) {
			fail(w, 404, "記録が見つかりません")
			return
		}
		if t.Proposer.ID != me.ID {
			fail(w, 403, "取り消せるのは記録した本人だけです")
			return
		}
		if t.Kind == "netting" {
			fail(w, 400, "相殺の記録は取り消せません")
			return
		}
		if t.RevertedBy != "" {
			fail(w, 400, "指摘されている記録は取り消せません")
			return
		}
		res, err := db.Exec(`UPDATE txs SET status = 'cancelled', decided_at = ? WHERE id = ? AND status IN ('accepted', 'pending')`, now(), t.ID)
		if n, _ := res.RowsAffected(); err != nil || n == 0 {
			fail(w, 409, "すでに取り消されています")
			return
		}
		t.Status = "cancelled"
		writeJSON(w, 200, viewTx(*t, me.ID))
	}))

	// ---- revert (指摘): undo the other party's record with a reverse tx ----
	// The revert is an ordinary tx (memo, link, photos) with creditor and debtor
	// swapped, so it cancels the original in the balance. Reverting a revert
	// re-creates the original effect.
	mux.HandleFunc("POST /api/txs/{id}/revert", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		r.Body = http.MaxBytesReader(w, r.Body, maxImages*maxImgBytes+(1<<20))
		if err := r.ParseMultipartForm(16 << 20); err != nil {
			fail(w, 400, "アップロードが大きすぎます（画像は1枚8MBまで）")
			return
		}
		defer r.MultipartForm.RemoveAll()
		memo := strings.TrimSpace(r.FormValue("memo"))
		link := strings.TrimSpace(r.FormValue("link"))
		if memo == "" {
			fail(w, 400, "理由を入力してください")
			return
		}
		if len([]rune(memo)) > 500 {
			fail(w, 400, "理由は500文字以内にしてください")
			return
		}
		if msg := checkLink(link); msg != "" {
			fail(w, 400, msg)
			return
		}
		imgs, msg := readImages(r)
		if msg != "" {
			fail(w, 400, msg)
			return
		}
		dbtx, err := db.Begin()
		if err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
		defer dbtx.Rollback()
		t, err := txByID(dbtx, r.PathValue("id"))
		if err != nil || (t.Creditor.ID != me.ID && t.Debtor.ID != me.ID) {
			fail(w, 404, "記録が見つかりません")
			return
		}
		switch {
		case t.Status != "accepted":
			fail(w, 400, "この記録は残高に入っていません")
			return
		case t.Proposer.ID == me.ID:
			fail(w, 400, "自分の記録は「取り消す」を使ってください")
			return
		case t.Kind == "netting":
			fail(w, 400, "相殺の記録には指摘できません")
			return
		case t.RevertedBy != "":
			fail(w, 409, "この記録はすでに指摘されています")
			return
		}
		id := newID(8)
		names, err := saveImages(uploadDir(id), imgs)
		if err != nil {
			os.RemoveAll(uploadDir(id))
			fail(w, 500, "保存に失敗しました")
			return
		}
		imgJSON, _ := json.Marshal(names)
		t0 := now()
		if _, err := dbtx.Exec(`INSERT INTO txs (id, kind, creditor_id, debtor_id, proposer_id, amount, memo, link, images, status, reverts_id, created_at, decided_at)
			VALUES (?, 'revert', ?, ?, ?, ?, ?, ?, ?, 'accepted', ?, ?, ?)`,
			id, t.Debtor.ID, t.Creditor.ID, me.ID, t.Amount, memo, link, string(imgJSON), t.ID, t0, t0); err != nil || dbtx.Commit() != nil {
			os.RemoveAll(uploadDir(id))
			fail(w, 500, "保存に失敗しました")
			return
		}
		nt, _ := txByID(db, id)
		writeJSON(w, 201, viewTx(*nt, me.ID))
	}))

	// ---- evidence files: only the two parties can see them ----
	mux.HandleFunc("GET /files/{id}/{name}", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		id, name := r.PathValue("id"), r.PathValue("name")
		if !idRe.MatchString(id) || !fileRe.MatchString(name) {
			http.NotFound(w, r)
			return
		}
		t, err := txByID(db, id)
		if err != nil || (t.Creditor.ID != me.ID && t.Debtor.ID != me.ID) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Cache-Control", "private, max-age=86400")
		http.ServeFile(w, r, filepath.Join(uploadDir(id), name))
	}))

	registerNetting(mux, db, authed)

	addr := os.Getenv("ADDR")
	if addr == "" {
		addr = ":8000"
	}
	log.Printf("listening on %s", addr)
	log.Fatal(http.ListenAndServe(addr, mux))
}
