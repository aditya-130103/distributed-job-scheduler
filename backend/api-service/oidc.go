package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/jackc/pgx/v5"
	"golang.org/x/oauth2"
)

type authConfig struct {
	PublicURL, Issuer, ClientID, ClientSecret, Backchannel string
	AllowHTTP                                              bool
}

func loadAuthConfig() (authConfig, error) {
	c := authConfig{PublicURL: strings.TrimRight(os.Getenv("AUTH_PUBLIC_URL"), "/"), Issuer: strings.TrimRight(os.Getenv("OIDC_ISSUER_URL"), "/"), ClientID: os.Getenv("OIDC_CLIENT_ID"), ClientSecret: os.Getenv("OIDC_CLIENT_SECRET"), Backchannel: strings.TrimRight(os.Getenv("OIDC_BACKCHANNEL_URL"), "/"), AllowHTTP: os.Getenv("AUTH_ALLOW_HTTP") == "true"}
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return c, fmt.Errorf("AUTH_PUBLIC_URL must be an absolute origin")
	}
	if u.Scheme != "https" && !(c.AllowHTTP && u.Scheme == "http" && (u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1")) {
		return c, fmt.Errorf("HTTPS is required; local HTTP requires AUTH_ALLOW_HTTP=true and a loopback dashboard origin")
	}
	if (c.Issuer == "") != (c.ClientID == "") {
		return c, fmt.Errorf("OIDC issuer and client ID must be configured together")
	}
	for _, value := range []string{c.Issuer, c.Backchannel} {
		if value != "" {
			v, e := url.Parse(value)
			if e != nil || v.Host == "" || v.User != nil || v.RawQuery != "" || v.Fragment != "" || (v.Scheme != "https" && !(c.AllowHTTP && v.Scheme == "http")) {
				return c, fmt.Errorf("invalid OIDC URL or insecure hosted configuration")
			}
		}
	}
	if c.Backchannel != "" {
		v, _ := url.Parse(c.Backchannel)
		if v.Path != "" {
			return c, fmt.Errorf("OIDC_BACKCHANNEL_URL must be an origin")
		}
	}
	return c, nil
}
func (c authConfig) cookieName() string {
	if strings.HasPrefix(c.PublicURL, "https://") {
		return "__Host-scheduler_session"
	}
	return "scheduler_session"
}
func (c authConfig) loginCookieName() string {
	if strings.HasPrefix(c.PublicURL, "https://") {
		return "__Host-scheduler_login"
	}
	return "scheduler_login"
}
func (c authConfig) cookie(name, value string, age int) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: strings.HasPrefix(c.PublicURL, "https://"), SameSite: http.SameSiteLaxMode, MaxAge: age}
}

// The optional server-configured backchannel replaces only the issuer origin
// for discovery/token/JWKS calls. Verified issuer/audience and browser URLs stay
// unchanged. This supports a local provider inside Compose without trusting
// caller-supplied proxy destinations or weakening ID-token verification.
type oidcTransport struct {
	base             http.RoundTripper
	issuer, internal *url.URL
}

func (t oidcTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if t.internal != nil && r.URL.Scheme == t.issuer.Scheme && r.URL.Host == t.issuer.Host {
		r = r.Clone(r.Context())
		u := *r.URL
		u.Scheme = t.internal.Scheme
		u.Host = t.internal.Host
		r.URL = &u
		r.Host = u.Host
	}
	return t.base.RoundTrip(r)
}

type oidcLogin struct {
	mu       sync.Mutex
	provider *oidc.Provider
	oauth    oauth2.Config
	client   *http.Client
}

func (a *authServer) provider(ctx context.Context) (*oidc.Provider, oauth2.Config, *http.Client, error) {
	if a.config.Issuer == "" {
		return nil, oauth2.Config{}, nil, fmt.Errorf("login provider is not configured")
	}
	a.oidc.mu.Lock()
	defer a.oidc.mu.Unlock()
	if a.oidc.provider != nil {
		return a.oidc.provider, a.oidc.oauth, a.oidc.client, nil
	}
	issuer, _ := url.Parse(a.config.Issuer)
	var internal *url.URL
	if a.config.Backchannel != "" {
		internal, _ = url.Parse(a.config.Backchannel)
	}
	client := &http.Client{Timeout: 8 * time.Second, Transport: oidcTransport{http.DefaultTransport, issuer, internal}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	provider, err := oidc.NewProvider(oidc.ClientContext(context.WithoutCancel(ctx), client), a.config.Issuer)
	if err != nil {
		return nil, oauth2.Config{}, nil, err
	}
	oauth := oauth2.Config{ClientID: a.config.ClientID, ClientSecret: a.config.ClientSecret, Endpoint: provider.Endpoint(), RedirectURL: a.config.PublicURL + "/api/auth/callback", Scopes: []string{oidc.ScopeOpenID, "profile", "email"}}
	a.oidc.provider, a.oidc.oauth, a.oidc.client = provider, oauth, client
	return provider, oauth, client, nil
}
func (a *authServer) loginHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	_, config, _, err := a.provider(ctx)
	if err != nil {
		writeError(w, "login provider unavailable or not configured", 503)
		return
	}
	state, browser, nonce, verifier := newSecret(), newSecret(), newSecret(), oauth2.GenerateVerifier()
	_, err = a.pool.Exec(ctx, `INSERT INTO oidc_login_transactions(state_hash,browser_hash,nonce,verifier,expires_at) VALUES($1,$2,$3,$4,clock_timestamp()+interval '5 minutes')`, hashSecret(state), hashSecret(browser), nonce, verifier)
	if err != nil {
		writeError(w, "unable to start login", 503)
		return
	}
	http.SetCookie(w, a.config.cookie(a.config.loginCookieName(), browser, 300))
	http.Redirect(w, r, config.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}
func (a *authServer) callbackHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cookie, err := r.Cookie(a.config.loginCookieName())
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	if err != nil || len(state) < 32 || len(state) > 128 || code == "" || len(code) > 8192 {
		writeError(w, "invalid login callback", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	var nonce, verifier string
	err = a.pool.QueryRow(ctx, `DELETE FROM oidc_login_transactions WHERE state_hash=$1 AND browser_hash=$2 AND expires_at>clock_timestamp() RETURNING nonce,verifier`, hashSecret(state), hashSecret(cookie.Value)).Scan(&nonce, &verifier)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, "login expired or invalid", 400)
		return
	}
	if err != nil {
		writeError(w, "login unavailable", 503)
		return
	}
	http.SetCookie(w, a.config.cookie(a.config.loginCookieName(), "", -1))
	provider, config, client, err := a.provider(ctx)
	if err != nil {
		writeError(w, "login provider unavailable", 503)
		return
	}
	token, err := config.Exchange(context.WithValue(ctx, oauth2.HTTPClient, client), code, oauth2.VerifierOption(verifier))
	if err != nil {
		writeError(w, "login exchange failed", 401)
		return
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		writeError(w, "missing identity token", 401)
		return
	}
	identity, err := provider.Verifier(&oidc.Config{ClientID: a.config.ClientID}).Verify(oidc.ClientContext(ctx, client), raw)
	if err != nil || identity.Subject == "" || subtle.ConstantTimeCompare([]byte(identity.Nonce), []byte(nonce)) != 1 {
		writeError(w, "invalid identity token", 401)
		return
	}
	var claims struct {
		Name, Email   string
		EmailVerified bool `json:"email_verified"`
	}
	if identity.Claims(&claims) != nil {
		writeError(w, "invalid identity claims", 401)
		return
	}
	tx, err := a.pool.Begin(ctx)
	if err != nil {
		writeError(w, "login unavailable", 503)
		return
	}
	defer tx.Rollback(ctx)
	var user string
	var enabled bool
	err = tx.QueryRow(ctx, `INSERT INTO users(oidc_issuer,oidc_subject,name,email,email_verified) VALUES($1,$2,$3,$4,$5)
 ON CONFLICT(oidc_issuer,oidc_subject) DO UPDATE SET name=excluded.name,email=excluded.email,email_verified=excluded.email_verified RETURNING id::text,enabled`, a.config.Issuer, identity.Subject, claims.Name, claims.Email, claims.EmailVerified).Scan(&user, &enabled)
	if err != nil {
		writeError(w, "login unavailable", 503)
		return
	}
	if !enabled {
		writeError(w, "user disabled", 403)
		return
	}
	if old, e := r.Cookie(a.config.cookieName()); e == nil {
		if _, err = tx.Exec(ctx, "DELETE FROM user_sessions WHERE token_hash=$1", hashSecret(old.Value)); err != nil {
			writeError(w, "login unavailable", 503)
			return
		}
	}
	session, csrf := newSecret(), newSecret()
	if _, err = tx.Exec(ctx, `INSERT INTO user_sessions(token_hash,user_id,csrf_token,expires_at) VALUES($1,$2,$3,clock_timestamp()+interval '8 hours')`, hashSecret(session), user, csrf); err != nil {
		writeError(w, "login unavailable", 503)
		return
	}
	if err = tx.Commit(ctx); err != nil {
		writeError(w, "login unavailable", 503)
		return
	}
	http.SetCookie(w, a.config.cookie(a.config.cookieName(), session, 8*3600))
	http.Redirect(w, r, a.config.PublicURL+"/", http.StatusSeeOther)
}
func (a *authServer) logoutHandler(w http.ResponseWriter, r *http.Request) {
	p, err := requestPrincipal(r)
	if err != nil {
		respondError(w, err)
		return
	}
	if p.UserID == "" {
		writeError(w, "user session required", 403)
		return
	}
	cookie, err := r.Cookie(a.config.cookieName())
	if err != nil {
		writeError(w, "session required", 401)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if _, err = a.pool.Exec(ctx, "DELETE FROM user_sessions WHERE token_hash=$1", hashSecret(cookie.Value)); err != nil {
		respondError(w, err)
		return
	}
	http.SetCookie(w, a.config.cookie(a.config.cookieName(), "", -1))
	w.WriteHeader(204)
}
func (a *authServer) cleanup(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			pass, cancel := context.WithTimeout(ctx, 5*time.Second)
			for _, table := range []string{"user_sessions", "oidc_login_transactions"} {
				_, _ = a.pool.Exec(pass, "DELETE FROM "+table+" WHERE ctid IN (SELECT ctid FROM "+table+" WHERE expires_at<clock_timestamp() LIMIT 100)")
			}
			cancel()
		}
	}
}
