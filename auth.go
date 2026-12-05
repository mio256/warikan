package main

import (
	"database/sql"
	"net/http"
	"net/mail"
	"strings"
)

// Sign-in is email-only for now: anyone can claim any address.
// To add Google SSO later, verify the ID token in a new handler and call
// startSession with the verified email; nothing else needs to change.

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
