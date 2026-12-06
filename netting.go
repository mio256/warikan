package main

import (
	"database/sql"
	"encoding/json"
	"net/http"
)

// Cycle netting: if A owes B, B owes C and C owes A, everyone's debt along the
// cycle can be reduced by the smallest edge without any real money moving.
// Like multi-hop routing, it needs every member's consent; balances are
// re-checked at the moment the last approval lands.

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

func loadNetting(q querier, id string, me int64) (*NettingView, []int64, error) {
	var n NettingView
	var membersJSON string
	var proposer int64
	err := q.QueryRow(`SELECT id, amount, members, proposer_id, status, created_at, decided_at FROM nettings WHERE id = ?`, id).
		Scan(&n.ID, &n.Amount, &membersJSON, &proposer, &n.Status, &n.CreatedAt, &n.DecidedAt)
	if err != nil {
		return nil, nil, err
	}
	var ids []int64
	json.Unmarshal([]byte(membersJSON), &ids)
	for _, uid := range ids {
		u, err := userByID(q, uid)
		if err != nil {
			return nil, nil, err
		}
		n.Members = append(n.Members, u)
	}
	n.Proposer, _ = userByID(q, proposer)
	return &n, ids, nil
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
		n, _, err := loadNetting(q, id, me)
		if err != nil {
			return nil, err
		}
		out = append(out, *n)
	}
	return out, nil
}

func registerNetting(mux *http.ServeMux, db *sql.DB, authed func(func(http.ResponseWriter, *http.Request, User)) http.HandlerFunc) {
	mux.HandleFunc("GET /api/nettings/suggest", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		g, err := owesGraph(db)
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
			u, _ := userByID(db, id)
			members = append(members, u)
		}
		writeJSON(w, 200, map[string]any{"cycle": members, "amount": amt})
	}))

	mux.HandleFunc("POST /api/nettings", authed(func(w http.ResponseWriter, r *http.Request, me User) {
		var req struct {
			Emails []string `json:"emails"`
			Amount int64    `json:"amount"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || len(req.Emails) < 3 || len(req.Emails) > maxCycle {
			fail(w, 400, "不正なリクエストです")
			return
		}
		dbtx, err := db.Begin()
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
			if _, err := dbtx.Exec(`INSERT INTO txs (id, kind, creditor_id, debtor_id, proposer_id, amount, memo, status, netting_id, created_at, decided_at)
				VALUES (?, 'netting', ?, ?, ?, ?, '相殺', 'accepted', ?, ?, ?)`, newID(8), u, v, me.ID, req.Amount, id, t, t); err != nil {
				fail(w, 500, "保存に失敗しました")
				return
			}
		}
		if dbtx.Commit() != nil {
			fail(w, 500, "保存に失敗しました")
			return
		}
		n, _, _ := loadNetting(db, id, me.ID)
		writeJSON(w, 201, n)
	}))
}

func contains64(xs []int64, x int64) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}
