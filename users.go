package main

import "net/http"

// The user directory: everyone who has signed in or been added by someone.

func (s *server) handleListUsers(w http.ResponseWriter, r *http.Request, me User) {
	rows, err := s.db.Query(`SELECT id, email, name FROM users WHERE id != ? ORDER BY CASE WHEN name = '' THEN email ELSE name END COLLATE NOCASE`, me.ID)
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
}

func (s *server) handleAddUser(w http.ResponseWriter, r *http.Request, me User) {
	var req struct{ Email, Name string }
	if decodeJSON(w, r, 4096, &req) != nil {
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
	name, ok := checkName(req.Name)
	if !ok {
		fail(w, 400, "名前は30文字以内にしてください")
		return
	}
	u, err := userByEmail(s.db, email)
	if err != nil {
		fail(w, 500, "保存に失敗しました")
		return
	}
	// A name given by someone else only fills a blank; it never renames an existing user.
	if name != "" && u.Name == "" {
		s.db.Exec(`UPDATE users SET name = ? WHERE id = ? AND name = ''`, name, u.ID)
		u.Name = name
	}
	writeJSON(w, 200, u)
}
