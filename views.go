package main

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
)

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

func viewTxs(txs []Tx, me int64) []TxView {
	views := make([]TxView, len(txs))
	for i, t := range txs {
		views[i] = viewTx(t, me)
	}
	return views
}

// myTxs returns the txs I'm a party to; extra is appended after the WHERE clause.
func myTxs(q querier, me int64, extra string, args ...any) ([]Tx, error) {
	rows, err := q.Query(txSelect+`WHERE (t.creditor_id = ? OR t.debtor_id = ?) `+extra, append([]any{me, me}, args...)...)
	if err != nil {
		return nil, err
	}
	return scanTxs(rows)
}

const newestFirst = `ORDER BY t.created_at DESC, t.rowid DESC`

// handleDashboard: balance per peer (most recently active first), totals,
// the latest records and recent nettings.
func (s *server) handleDashboard(w http.ResponseWriter, r *http.Request, me User) {
	txs, err := myTxs(s.db, me.ID, newestFirst)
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
	var owedToMe, iOwe int64
	for _, e := range order {
		c := chans[e]
		if c.Balance > 0 {
			owedToMe += c.Balance
		} else {
			iOwe -= c.Balance
		}
		list = append(list, *c)
	}
	nets, err := myNettings(s.db, me.ID)
	if err != nil {
		fail(w, 500, "読み込みに失敗しました")
		return
	}
	writeJSON(w, 200, map[string]any{"me": me, "channels": list,
		"recent": recent, "nettings": nets, "owedToMe": owedToMe, "iOwe": iOwe})
}

// handleHistory: all my records, newest first, paged by offset/limit.
func (s *server) handleHistory(w http.ResponseWriter, r *http.Request, me User) {
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset = max(offset, 0)
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	// fetch one extra row to know whether there is more
	txs, err := myTxs(s.db, me.ID, newestFirst+` LIMIT ? OFFSET ?`, limit+1, offset)
	if err != nil {
		fail(w, 500, "読み込みに失敗しました")
		return
	}
	more := len(txs) > limit
	if more {
		txs = txs[:limit]
	}
	writeJSON(w, 200, map[string]any{"txs": viewTxs(txs, me.ID), "more": more})
}

// handleChannel: every record between me and one peer, newest first, with
// the running balance after each accepted one.
func (s *server) handleChannel(w http.ResponseWriter, r *http.Request, me User) {
	email, ok := normEmail(r.PathValue("email"))
	if !ok || email == me.Email {
		fail(w, 404, "相手が見つかりません")
		return
	}
	peer := User{Email: email}
	if err := s.db.QueryRow(`SELECT id, name FROM users WHERE email = ?`, email).Scan(&peer.ID, &peer.Name); err != nil {
		writeJSON(w, 200, map[string]any{"peer": peer, "balance": 0, "txs": []TxView{}, "nonce": 0})
		return
	}
	txs, err := myTxs(s.db, me.ID, `AND (t.creditor_id = ? OR t.debtor_id = ?) ORDER BY t.created_at, t.rowid`, peer.ID, peer.ID)
	if err != nil {
		fail(w, 500, "読み込みに失敗しました")
		return
	}
	// Number accepted updates in the order they were accepted, like channel state nonces.
	views := viewTxs(txs, me.ID)
	var acc []int
	for i, t := range txs {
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
	slices.Reverse(views)
	writeJSON(w, 200, map[string]any{"peer": peer, "balance": bal, "txs": views, "nonce": len(acc)})
}
