package main

import (
	"database/sql"
	"log"
	"net/http"
	"net/mail"
	"strings"
)

// Sessions are a random token in a cookie. Sign-in is Google (ID token
// verified in google.go) or, when GOOGLE_CLIENT_ID is unset, an unverified
// email login for development.

const cookieName = "wk_session"

func normEmail(s string) (string, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || len(s) > 254 || !strings.Contains(s[strings.IndexByte(s, '@'):], ".") {
		return "", false
	}
	return s, true
}

func startSession(db *sql.DB, w http.ResponseWriter, r *http.Request, email, name string) (User, error) {
	u, err := userByEmail(db, email)
	if err != nil {
		return u, err
	}
	if name != "" && name != u.Name {
		if _, err := db.Exec(`UPDATE users SET name = ? WHERE id = ?`, name, u.ID); err != nil {
			return u, err
		}
		u.Name = name
	}
	tok := newID(24)
	if _, err := db.Exec(`INSERT INTO sessions (token, user_id, created_at) VALUES (?, ?, ?)`, tok, u.ID, now()); err != nil {
		return u, err
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: tok, Path: "/", MaxAge: 365 * 24 * 3600,
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.Header.Get("X-Forwarded-Proto") == "https"})
	return u, nil
}

func currentUser(db *sql.DB, r *http.Request) (User, bool) {
	c, err := r.Cookie(cookieName)
	if err != nil || len(c.Value) != 48 {
		return User{}, false
	}
	var u User
	err = db.QueryRow(`SELECT u.id, u.email, u.name FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token = ?`, c.Value).
		Scan(&u.ID, &u.Email, &u.Name)
	return u, err == nil
}

func endSession(db *sql.DB, w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(cookieName); err == nil {
		db.Exec(`DELETE FROM sessions WHERE token = ?`, c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
}

// ---- handlers ----

func (s *server) handleConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"googleClientId": s.googleClientID, "emailLogin": s.googleClientID == ""})
}

func (s *server) handleGoogleLogin(w http.ResponseWriter, r *http.Request) {
	if s.googleClientID == "" {
		fail(w, 404, "Googleログインは設定されていません")
		return
	}
	var req struct{ Credential string }
	if decodeJSON(w, r, 16<<10, &req) != nil || req.Credential == "" {
		fail(w, 400, "不正なリクエストです")
		return
	}
	c, err := s.google.Verify(req.Credential)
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
	if s.db.QueryRow(`SELECT name FROM users WHERE email = ?`, email).Scan(&existing) != nil || existing == "" {
		rs := []rune(strings.TrimSpace(c.Name))
		if len(rs) > 30 {
			rs = rs[:30]
		}
		name = string(rs)
	}
	s.login(w, r, email, name)
}

// handleEmailLogin is the unverified development login, off when Google is set up.
func (s *server) handleEmailLogin(w http.ResponseWriter, r *http.Request) {
	if s.googleClientID != "" {
		fail(w, 403, "Googleアカウントでログインしてください")
		return
	}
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
	name, ok := checkName(req.Name)
	if !ok {
		fail(w, 400, "名前は30文字以内にしてください")
		return
	}
	s.login(w, r, email, name)
}

func (s *server) login(w http.ResponseWriter, r *http.Request, email, name string) {
	u, err := startSession(s.db, w, r, email, name)
	if err != nil {
		fail(w, 500, "ログインに失敗しました")
		return
	}
	writeJSON(w, 200, u)
}

func (s *server) handleLogout(w http.ResponseWriter, r *http.Request) {
	endSession(s.db, w, r)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *server) handleGetMe(w http.ResponseWriter, r *http.Request, me User) {
	writeJSON(w, 200, me)
}

func (s *server) handleRename(w http.ResponseWriter, r *http.Request, me User) {
	var req struct{ Name string }
	decodeJSON(w, r, 4096, &req)
	name, ok := checkName(req.Name)
	if name == "" || !ok {
		fail(w, 400, "名前を入力してください（30文字以内）")
		return
	}
	s.db.Exec(`UPDATE users SET name = ? WHERE id = ?`, name, me.ID)
	me.Name = name
	writeJSON(w, 200, me)
}
