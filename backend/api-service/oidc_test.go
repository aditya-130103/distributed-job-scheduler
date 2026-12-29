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
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestOIDCLoginLifecycle(t *testing.T) {
	pool := useTestDB(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var issuer, nonce, challenge, mode string
	encode := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"RS256"}})
		case "/keys":
			json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{"kty": "RSA", "kid": "test", "alg": "RS256", "use": "sig", "n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
		case "/token":
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
			if r.Form.Get("code") != "valid" || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
				w.WriteHeader(400)
				return
			}
			claims := map[string]any{"iss": issuer, "aud": "scheduler", "sub": "alice", "nonce": nonce, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(), "name": "Alice", "email": "alice@example.test"}
			switch mode {
			case "nonce":
				claims["nonce"] = "wrong"
			case "issuer":
				claims["iss"] = "https://wrong.example"
			case "audience":
				claims["aud"] = "other"
			case "expired":
				claims["exp"] = time.Now().Add(-time.Hour).Unix()
			}
			raw := encode(map[string]string{"alg": "RS256", "kid": "test"}) + "." + encode(claims)
			digest := sha256.Sum256([]byte(raw))
			signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
			if err != nil {
				t.Error(err)
			}
			if mode == "signature" {
				signature[0] ^= 1
			}
			json.NewEncoder(w).Encode(map[string]any{"access_token": "not-stored", "token_type": "Bearer", "id_token": raw + "." + base64.RawURLEncoding.EncodeToString(signature)})
		default:
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	issuer = server.URL
	auth := &authServer{pool: pool, config: authConfig{Issuer: issuer, ClientID: "scheduler", PublicURL: "http://localhost:3000", AllowHTTP: true}, oidc: &oidcLogin{}}
	mux := newAPIMux(auth)
	start := func() (string, *http.Cookie) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/auth/login", nil))
		if w.Code != 302 {
			t.Fatalf("login %d %s", w.Code, w.Body)
		}
		location, err := url.Parse(w.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		q := location.Query()
		nonce = q.Get("nonce")
		challenge = q.Get("code_challenge")
		if nonce == "" || challenge == "" || q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != "http://localhost:3000/api/auth/callback" {
			t.Fatal("missing OIDC protections")
		}
		return q.Get("state"), w.Result().Cookies()[0]
	}
	callback := func(state string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", "/auth/callback?state="+state+"&code=valid", nil)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("callback want %d got %d %s", want, w.Code, w.Body)
		}
		return w
	}
	state, cookie := start()
	callback(state, nil, 400)
	wrong := *cookie
	wrong.Value = newSecret()
	callback(state, &wrong, 400)
	w := callback(state, cookie, 303)
	callback(state, cookie, 400)
	var session *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.config.cookieName() {
			session = c
		}
	}
	if session == nil || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode {
		t.Fatal("missing safe session cookie")
	}
	r := httptest.NewRequest("GET", "/teams", nil)
	r.AddCookie(session)
	out := httptest.NewRecorder()
	mux.ServeHTTP(out, r)
	if out.Code != 200 || strings.TrimSpace(out.Body.String()) != "[]" {
		t.Fatal("new login gained team access")
	}
	execAccess(t, pool, "UPDATE user_sessions SET expires_at=now()-interval '1 second'")
	out = httptest.NewRecorder()
	mux.ServeHTTP(out, r)
	if out.Code != 401 {
		t.Fatal("expired session accepted")
	}
	for _, bad := range []string{"nonce", "issuer", "audience", "expired", "signature"} {
		t.Run(bad, func(t *testing.T) { mode = bad; state, cookie := start(); callback(state, cookie, 401) })
	}
	mode = ""
	execAccess(t, pool, "UPDATE users SET enabled=false WHERE oidc_subject='alice'")
	state, cookie = start()
	callback(state, cookie, 403)
	state, cookie = start()
	execAccess(t, pool, "UPDATE oidc_login_transactions SET expires_at=now()-interval '1 second'")
	callback(state, cookie, 400)
}

func TestAuthConfiguration(t *testing.T) {
	t.Setenv("OIDC_ISSUER_URL", "")
	t.Setenv("OIDC_CLIENT_ID", "")
	t.Setenv("OIDC_BACKCHANNEL_URL", "")
	t.Setenv("AUTH_ALLOW_HTTP", "false")
	t.Setenv("AUTH_PUBLIC_URL", "http://example.com")
	if _, err := loadAuthConfig(); err == nil {
		t.Fatal("insecure hosted origin accepted")
	}
	t.Setenv("AUTH_ALLOW_HTTP", "true")
	if _, err := loadAuthConfig(); err == nil {
		t.Fatal("HTTP bypass accepted for hosted origin")
	}
	t.Setenv("AUTH_PUBLIC_URL", "http://localhost:3000")
	if _, err := loadAuthConfig(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AUTH_PUBLIC_URL", "https://scheduler.example")
	cfg, err := loadAuthConfig()
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.cookie(cfg.cookieName(), "token", 3600)
	if !c.Secure || !c.HttpOnly || !strings.HasPrefix(c.Name, "__Host-") || c.Domain != "" {
		t.Fatal("unsafe hosted cookie")
	}
	t.Setenv("OIDC_ISSUER_URL", "https://issuer.example")
	if _, err := loadAuthConfig(); err == nil {
		t.Fatal("partial provider configuration accepted")
	}
}
