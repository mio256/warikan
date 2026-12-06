package main

import (
	"encoding/json"
	"net/http"
)

// Cycle netting: if A owes B, B owes C and C owes A, everyone's debt along the
// cycle can be reduced by the smallest edge without any real money moving.
// Nobody's net position changes, so it is applied at once (no approvals);
// balances are re-checked inside the same DB transaction.

const maxCycle = 6

type NettingView struct {
	ID        string `json:"id"`
	Amount    int64  `json:"amount"`
	Members   []User `json:"members"` // members[i] owed members[i+1]; last owed first
	Proposer  User   `json:"proposer"`
	Status    string `json:"status"`
	CreatedAt int64  `json:"createdAt"`
	DecidedAt int64  `json:"decidedAt,omitempty"`
}

// bestCycle finds the cycle through me with the largest bottleneck amount.
func bestCycle(g map[int64]map[int64]int64, me int64) ([]int64, int64) {
	var best []int64
	var bestAmt int64
	path := []int64{me}
	onPath := map[int64]bool{me: true}
	steps := 0
	var dfs func(u int64, bottleneck int64)
	dfs = func(u int64, bottleneck int64) {
		if steps++; steps > 50000 {
			return
		}
		for v, a := range g[u] {
			b := min(bottleneck, a)
			if v == me && len(path) >= 3 {
				if b > bestAmt || (b == bestAmt && len(path) < len(best)) {
					best, bestAmt = append([]int64{}, path...), b
				}
				continue
			}
			if onPath[v] || len(path) >= maxCycle || b <= bestAmt {
				continue
			}
			onPath[v] = true
			path = append(path, v)
			dfs(v, b)
			path = path[:len(path)-1]
			delete(onPath, v)
		}
	}
	dfs(me, 1<<62)
	return best, bestAmt
}

func cycleCapacity(g map[int64]map[int64]int64, ids []int64) int64 {
	c := int64(1 << 62)
	for i, u := range ids {
		c = min(c, g[u][ids[(i+1)%len(ids)]])
	}
	return c
}

func loadNetting(q querier, id string) (*NettingView, error) {
	var n NettingView
	var membersJSON string
	var proposer int64
	err := q.QueryRow(`SELECT id, amount, members, proposer_id, status, created_at, decided_at FROM nettings WHERE id = ?`, id).
		Scan(&n.ID, &n.Amount, &membersJSON, &proposer, &n.Status, &n.CreatedAt, &n.DecidedAt)
	if err != nil {
		return nil, err
	}
	var ids []int64
	json.Unmarshal([]byte(membersJSON), &ids)
	for _, uid := range ids {
		u, err := userByID(q, uid)
		if err != nil {
			return nil, err
		}
		n.Members = append(n.Members, u)
	}
	n.Proposer, _ = userByID(q, proposer)
	return &n, nil
}

func myNettings(q querier, me int64) ([]NettingView, error) {
	rows, err := q.Query(`SELECT id, members FROM nettings WHERE status = 'applied' AND decided_at > ? ORDER BY created_at DESC`, now()-30*24*3600)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id, m string
		rows.Scan(&id, &m)
		var members []int64
		json.Unmarshal([]byte(m), &members)
		for _, u := range members {
			if u == me {
				ids = append(ids, id)
				break
			}
		}
	}
	rows.Close()
	out := []NettingView{}
	for _, id := range ids {
		n, err := loadNetting(q, id)
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, nil
}

// handleSuggestNetting offers the best cycle through me, if any.
func (s *server) handleSuggestNetting(w http.ResponseWriter, r *http.Request, me User) {
	g, err := owesGraph(s.db)
	if err != nil {
		fail(w, 500, "読み込みに失敗しました")
		return
	}
	ids, amt := bestCycle(g, me.ID)
	if ids == nil {
		writeJSON(w, 200, map[string]any{"cycle": nil})
		return
	}
	var members []User
	for _, id := range ids {
		u, _ := userByID(s.db, id)
		members = append(members, u)
	}
	writeJSON(w, 200, map[string]any{"cycle": members, "amount": amt})
}

// handleApplyNetting reduces every debt along a cycle by amount.
func (s *server) handleApplyNetting(w http.ResponseWriter, r *http.Request, me User) {
	var req struct {
		Emails []string `json:"emails"`
		Amount int64    `json:"amount"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || len(req.Emails) < 3 || len(req.Emails) > maxCycle {
		fail(w, 400, "不正なリクエストです")
		return
	}
	dbtx, err := s.db.Begin()
	if err != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	defer dbtx.Rollback()
	var ids []int64
	seen := map[int64]bool{}
	for _, e := range req.Emails {
		var id int64
		if dbtx.QueryRow(`SELECT id FROM users WHERE email = ?`, e).Scan(&id) != nil || seen[id] {
			fail(w, 400, "相殺の経路が正しくありません")
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if !seen[me.ID] {
		fail(w, 400, "自分が含まれる相殺だけ提案できます")
		return
	}
	g, err := owesGraph(dbtx)
	if err != nil {
		fail(w, 500, "読み込みに失敗しました")
		return
	}
	if req.Amount <= 0 || cycleCapacity(g, ids) < req.Amount {
		fail(w, 409, "残高が変わったため、この相殺はできません。再読み込みしてください")
		return
	}
	// No approval step: a cycle leaves everyone's net position unchanged, so apply it now.
	id := newID(8)
	t := now()
	mj, _ := json.Marshal(ids)
	if _, err := dbtx.Exec(`INSERT INTO nettings (id, amount, members, proposer_id, status, created_at, decided_at) VALUES (?, ?, ?, ?, 'applied', ?, ?)`,
		id, req.Amount, string(mj), me.ID, t, t); err != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	for i, u := range ids {
		v := ids[(i+1)%len(ids)]
		// u owed v; record a state update that reduces it.
		if err := insertTx(dbtx, newTx{ID: newID(8), Kind: "netting", Creditor: u, Debtor: v, Proposer: me.ID,
			Amount: req.Amount, Memo: "相殺", NettingID: id}); err != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
	}
	if dbtx.Commit() != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	n, _ := loadNetting(s.db, id)
	writeJSON(w, 201, n)
}
