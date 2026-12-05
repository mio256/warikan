package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func sign(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	h, _ := json.Marshal(map[string]string{"alg": "RS256", "kid": kid, "typ": "JWT"})
	p, _ := json.Marshal(claims)
	in := b64(h) + "." + b64(p)
	sum := sha256.Sum256([]byte(in))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return in + "." + b64(sig)
}

func TestGoogleVerify(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kid": "k1", "kty": "RSA", "alg": "RS256",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	defer srv.Close()

	now := time.Unix(1_800_000_000, 0)
	v := newGoogleVerifier("client-123")
	v.certsURL = srv.URL
	v.now = func() time.Time { return now }

	base := func() map[string]any {
		return map[string]any{"iss": "https://accounts.google.com", "aud": "client-123", "sub": "1",
			"email": "Taro@Example.com", "email_verified": true, "name": "Taro",
			"iat": now.Unix() - 10, "exp": now.Unix() + 3600}
	}
	with := func(k string, val any) map[string]any { c := base(); c[k] = val; return c }

	c, err := v.Verify(sign(t, key, "k1", base()))
	if err != nil || c.Email != "Taro@Example.com" || c.Name != "Taro" {
		t.Fatalf("valid token rejected: %v %+v", err, c)
	}
	if _, err := v.Verify(sign(t, key, "k1", with("email_verified", "true"))); err != nil {
		t.Fatalf("string email_verified rejected: %v", err)
	}

	bad := map[string]string{
		"wrong audience":   sign(t, key, "k1", with("aud", "someone-else")),
		"wrong issuer":     sign(t, key, "k1", with("iss", "https://evil.example")),
		"expired":          sign(t, key, "k1", with("exp", now.Unix()-3600)),
		"unverified email": sign(t, key, "k1", with("email_verified", false)),
		"no email":         sign(t, key, "k1", with("email", "")),
		"other key":        sign(t, other, "k1", base()),
		"unknown kid":      sign(t, key, "nope", base()),
		"garbage":          "a.b.c",
		"not a jwt":        "hello",
	}
	// Tampered payload: valid signature over a different payload.
	good := sign(t, key, "k1", base())
	p, _ := json.Marshal(with("email", "victim@example.com"))
	parts := splitJWT(good)
	bad["tampered payload"] = parts[0] + "." + b64(p) + "." + parts[2]
	// alg=none attack.
	h, _ := json.Marshal(map[string]string{"alg": "none", "kid": "k1"})
	bad["alg none"] = b64(h) + "." + parts[1] + "."

	for name, tok := range bad {
		if _, err := v.Verify(tok); err == nil {
			t.Errorf("%s: accepted, want rejected", name)
		}
	}
}

func splitJWT(s string) [3]string {
	var out [3]string
	i := 0
	start := 0
	for j := 0; j < len(s); j++ {
		if s[j] == '.' {
			out[i] = s[start:j]
			i++
			start = j + 1
		}
	}
	out[2] = s[start:]
	return out
}
