package main

import (
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Verifies "Sign in with Google" ID tokens (RS256 JWTs) against Google's
// published keys. Only the OAuth client ID is needed, no client secret.

const googleCertsURL = "https://www.googleapis.com/oauth2/v3/certs"

type GoogleClaims struct {
	Iss           string `json:"iss"`
	Aud           string `json:"aud"`
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified any    `json:"email_verified"` // bool, sometimes "true"
	Name          string `json:"name"`
	Exp           int64  `json:"exp"`
	Iat           int64  `json:"iat"`
}

type googleVerifier struct {
	clientID string
	certsURL string
	now      func() time.Time

	mu      sync.Mutex
	keys    map[string]*rsa.PublicKey
	fetched time.Time
}

func newGoogleVerifier(clientID string) *googleVerifier {
	return &googleVerifier{clientID: clientID, certsURL: googleCertsURL, now: time.Now}
}

func (v *googleVerifier) key(kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	// Refresh hourly, or right away when an unknown key id shows up (Google rotates keys).
	if k, ok := v.keys[kid]; ok && v.now().Sub(v.fetched) < time.Hour {
		return k, nil
	}
	if v.now().Sub(v.fetched) > 10*time.Second || v.keys == nil {
		if err := v.fetch(); err != nil {
			return nil, err
		}
	}
	if k, ok := v.keys[kid]; ok {
		return k, nil
	}
	return nil, errors.New("unknown key id")
}

func (v *googleVerifier) fetch() error {
	c := &http.Client{Timeout: 10 * time.Second}
	resp, err := c.Get(v.certsURL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var set struct {
		Keys []struct{ Kid, Kty, N, E string }
	}
	if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
		return err
	}
	keys := map[string]*rsa.PublicKey{}
	for _, k := range set.Keys {
		if k.Kty != "RSA" {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil {
			continue
		}
		keys[k.Kid] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(new(big.Int).SetBytes(e).Int64())}
	}
	if len(keys) == 0 {
		return errors.New("no keys")
	}
	v.keys, v.fetched = keys, v.now()
	return nil
}

func (v *googleVerifier) Verify(token string) (*GoogleClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed token")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("malformed header")
	}
	var h struct{ Alg, Kid string }
	if json.Unmarshal(hb, &h) != nil || h.Alg != "RS256" {
		return nil, errors.New("unsupported alg")
	}
	key, err := v.key(h.Kid)
	if err != nil {
		return nil, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("malformed signature")
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return nil, errors.New("bad signature")
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("malformed payload")
	}
	var c GoogleClaims
	if err := json.Unmarshal(pb, &c); err != nil {
		return nil, errors.New("malformed payload")
	}
	now := v.now().Unix()
	switch {
	case c.Iss != "accounts.google.com" && c.Iss != "https://accounts.google.com":
		return nil, errors.New("bad issuer")
	case c.Aud != v.clientID:
		return nil, errors.New("bad audience")
	case c.Exp+60 < now:
		return nil, errors.New("expired")
	case c.Iat-300 > now:
		return nil, errors.New("issued in the future")
	case c.EmailVerified != true && c.EmailVerified != "true":
		return nil, errors.New("email not verified")
	case c.Email == "":
		return nil, errors.New("no email")
	}
	return &c, nil
}
