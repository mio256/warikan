package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id         INTEGER PRIMARY KEY,
	email      TEXT NOT NULL UNIQUE,
	name       TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	token      TEXT PRIMARY KEY,
	user_id    INTEGER NOT NULL REFERENCES users(id),
	created_at INTEGER NOT NULL
);
-- A tx is one channel state update between two people.
-- Once accepted (immediately on creation), debtor owes creditor "amount" more (a payment sent from A to B
-- is creditor=A, debtor=B, so it reduces what A owed B).
CREATE TABLE IF NOT EXISTS txs (
	id          TEXT PRIMARY KEY,
	kind        TEXT NOT NULL,           -- expense | payment | adjust | netting | revert
	creditor_id INTEGER NOT NULL REFERENCES users(id),
	debtor_id   INTEGER NOT NULL REFERENCES users(id),
	proposer_id INTEGER NOT NULL REFERENCES users(id),
	amount      INTEGER NOT NULL,
	memo        TEXT NOT NULL DEFAULT '',
	link        TEXT NOT NULL DEFAULT '',
	images      TEXT NOT NULL DEFAULT '[]',
	status      TEXT NOT NULL,           -- accepted | cancelled (pending/rejected: from before approvals were removed)
	split_id    TEXT NOT NULL DEFAULT '',
	netting_id  TEXT NOT NULL DEFAULT '',
	reverts_id  TEXT NOT NULL DEFAULT '',  -- kind=revert: the tx this one undoes
	created_at  INTEGER NOT NULL,
	decided_at  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS txs_creditor ON txs(creditor_id);
CREATE INDEX IF NOT EXISTS txs_debtor ON txs(debtor_id);
CREATE TABLE IF NOT EXISTS nettings (
	id          TEXT PRIMARY KEY,
	amount      INTEGER NOT NULL,
	members     TEXT NOT NULL,           -- JSON [user ids]: members[i] owes members[i+1], last owes first
	proposer_id INTEGER NOT NULL REFERENCES users(id),
	status      TEXT NOT NULL,           -- pending | applied | rejected | failed
	created_at  INTEGER NOT NULL,
	decided_at  INTEGER NOT NULL DEFAULT 0
);
-- netting_approvals is unused since approvals were removed; kept so old DBs still open.
CREATE TABLE IF NOT EXISTS netting_approvals (
	netting_id TEXT NOT NULL REFERENCES nettings(id),
	user_id    INTEGER NOT NULL REFERENCES users(id),
	created_at INTEGER NOT NULL,
	PRIMARY KEY (netting_id, user_id)
);
`

// querier is satisfied by both *sql.DB and *sql.Tx.
type querier interface {
	Exec(string, ...any) (sql.Result, error)
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, err
	}
	// One connection serializes all access, so balance checks and writes
	// inside a transaction can't race each other.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	// Older DBs predate reverts.
	var hasReverts int
	db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('txs') WHERE name = 'reverts_id'`).Scan(&hasReverts)
	if hasReverts == 0 {
		if _, err := db.Exec(`ALTER TABLE txs ADD COLUMN reverts_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return nil, err
		}
	}
	if _, err := db.Exec(`CREATE INDEX IF NOT EXISTS txs_reverts ON txs(reverts_id)`); err != nil {
		return nil, err
	}
	// Approvals were removed: anything still waiting takes effect as recorded,
	// and netting proposals nobody finished approving are dropped.
	if _, err := db.Exec(`UPDATE txs SET status = 'accepted', decided_at = created_at WHERE status = 'pending';
		UPDATE nettings SET status = 'rejected', decided_at = created_at WHERE status = 'pending'`); err != nil {
		return nil, err
	}
	return db, nil
}

func now() int64 { return time.Now().Unix() }

type User struct {
	ID    int64  `json:"-"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

func (u User) Display() string {
	if u.Name != "" {
		return u.Name
	}
	return strings.SplitN(u.Email, "@", 2)[0]
}

func (u User) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]string{"email": u.Email, "name": u.Display()})
}

// userByEmail returns the user, creating a placeholder if they haven't signed in yet.
func userByEmail(q querier, email string) (User, error) {
	u := User{Email: email}
	err := q.QueryRow(`SELECT id, name FROM users WHERE email = ?`, email).Scan(&u.ID, &u.Name)
	if errors.Is(err, sql.ErrNoRows) {
		res, err := q.Exec(`INSERT INTO users (email, created_at) VALUES (?, ?)`, email, now())
		if err != nil {
			return u, err
		}
		u.ID, _ = res.LastInsertId()
		return u, nil
	}
	return u, err
}

func userByID(q querier, id int64) (User, error) {
	u := User{ID: id}
	err := q.QueryRow(`SELECT email, name FROM users WHERE id = ?`, id).Scan(&u.Email, &u.Name)
	return u, err
}

type Tx struct {
	ID          string
	Kind        string
	Creditor    User
	Debtor      User
	Proposer    User
	Amount      int64
	Memo        string
	Link        string
	Images      []string
	Status      string
	SplitID     string
	NettingID   string
	RevertsID   string // this tx undoes RevertsID (kind=revert)
	RevertsKind string // kind of the tx it undoes
	RevertsMemo string // memo of the tx it undoes
	RevertedBy  string // an accepted revert that undoes this tx, if any
	CreatedAt   int64
	DecidedAt   int64
}

const txSelect = `SELECT t.id, t.kind, t.amount, t.memo, t.link, t.images, t.status, t.split_id, t.netting_id,
	t.reverts_id, COALESCE((SELECT k.kind FROM txs k WHERE k.id = t.reverts_id), ''), COALESCE((SELECT k.memo FROM txs k WHERE k.id = t.reverts_id), ''),
	COALESCE((SELECT r.id FROM txs r WHERE r.reverts_id = t.id AND r.status = 'accepted' LIMIT 1), ''),
	t.created_at, t.decided_at, c.id, c.email, c.name, d.id, d.email, d.name, p.id, p.email, p.name
	FROM txs t JOIN users c ON c.id = t.creditor_id JOIN users d ON d.id = t.debtor_id JOIN users p ON p.id = t.proposer_id `

func scanTxs(rows *sql.Rows) ([]Tx, error) {
	defer rows.Close()
	var out []Tx
	for rows.Next() {
		var t Tx
		var imgs string
		if err := rows.Scan(&t.ID, &t.Kind, &t.Amount, &t.Memo, &t.Link, &imgs, &t.Status, &t.SplitID, &t.NettingID,
			&t.RevertsID, &t.RevertsKind, &t.RevertsMemo, &t.RevertedBy, &t.CreatedAt, &t.DecidedAt, &t.Creditor.ID, &t.Creditor.Email, &t.Creditor.Name,
			&t.Debtor.ID, &t.Debtor.Email, &t.Debtor.Name, &t.Proposer.ID, &t.Proposer.Email, &t.Proposer.Name); err != nil {
			return nil, err
		}
		json.Unmarshal([]byte(imgs), &t.Images)
		if t.Images == nil {
			t.Images = []string{}
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func txByID(q querier, id string) (*Tx, error) {
	rows, err := q.Query(txSelect+`WHERE t.id = ?`, id)
	if err != nil {
		return nil, err
	}
	ts, err := scanTxs(rows)
	if err != nil {
		return nil, err
	}
	if len(ts) == 0 {
		return nil, sql.ErrNoRows
	}
	return &ts[0], nil
}

// owesGraph returns net debts from accepted txs: g[a][b] > 0 means a owes b that much.
func owesGraph(q querier) (map[int64]map[int64]int64, error) {
	rows, err := q.Query(`SELECT creditor_id, debtor_id, SUM(amount) FROM txs WHERE status = 'accepted' GROUP BY creditor_id, debtor_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	net := map[[2]int64]int64{} // key {lo, hi}: positive = hi owes lo
	for rows.Next() {
		var c, d, a int64
		if err := rows.Scan(&c, &d, &a); err != nil {
			return nil, err
		}
		if c < d {
			net[[2]int64{c, d}] += a
		} else {
			net[[2]int64{d, c}] -= a
		}
	}
	g := map[int64]map[int64]int64{}
	add := func(from, to, a int64) {
		if g[from] == nil {
			g[from] = map[int64]int64{}
		}
		g[from][to] = a
	}
	for k, v := range net {
		if v > 0 {
			add(k[1], k[0], v)
		} else if v < 0 {
			add(k[0], k[1], -v)
		}
	}
	return g, rows.Err()
}
