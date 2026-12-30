package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type principal struct {
	UserID, KeyID, TeamID, ApplicationID, Name, Email, CSRF, Issuer string
	PlatformAdmin, EmailVerified                                    bool
}
type principalKey struct{}
type apiError struct {
	code    int
	message string
}

func (e *apiError) Error() string         { return e.message }
func fail(code int, message string) error { return &apiError{code, message} }
func respondError(w http.ResponseWriter, err error) {
	var e *apiError
	if errors.As(err, &e) {
		writeError(w, e.message, e.code)
	} else {
		writeError(w, "service unavailable", 503)
	}
}

// Two independent rand.Text values provide at least 256 bits of entropy.
func newSecret() string { return rand.Text() + rand.Text() }

func hashSecret(value string) []byte { sum := sha256.Sum256([]byte(value)); return sum[:] }
func requestPrincipal(r *http.Request) (principal, error) {
	p, ok := r.Context().Value(principalKey{}).(principal)
	if !ok {
		return p, fail(401, "authentication required")
	}
	return p, nil
}

type authServer struct {
	pool   *pgxpool.Pool
	config authConfig
	oidc   *oidcLogin
}

func (a *authServer) authenticate(r *http.Request) (principal, error) {
	var p principal
	cookie, cookieErr := r.Cookie(a.config.cookieName())
	auth := r.Header.Values("Authorization")
	if len(auth) > 1 || (len(auth) > 0 && cookieErr == nil) {
		return p, fail(401, "ambiguous credentials")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if len(auth) == 1 {
		parts := strings.Fields(auth[0])
		if len(parts) != 2 || parts[0] != "Bearer" || len(parts[1]) > 256 {
			return p, fail(401, "invalid credentials")
		}
		key, secret, ok := strings.Cut(strings.TrimPrefix(parts[1], "sj_"), ".")
		if !strings.HasPrefix(parts[1], "sj_") || !ok || len(secret) < 32 {
			return p, fail(401, "invalid credentials")
		}
		if _, err := uuid.Parse(key); err != nil {
			return p, fail(401, "invalid credentials")
		}
		var stored []byte
		err := a.pool.QueryRow(ctx, `SELECT k.id::text,k.secret_hash,a.id::text,a.team_id::text FROM api_keys k
   JOIN applications a ON a.id=k.application_id JOIN teams t ON t.id=a.team_id
   WHERE k.id=$1 AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp() AND a.enabled AND t.enabled`, key).
			Scan(&p.KeyID, &stored, &p.ApplicationID, &p.TeamID)
		if errors.Is(err, pgx.ErrNoRows) {
			return p, fail(401, "invalid credentials")
		}
		if err != nil {
			return p, err
		}
		if subtle.ConstantTimeCompare(stored, hashSecret(secret)) != 1 {
			return p, fail(401, "invalid credentials")
		}
		return p, nil
	}
	if cookieErr != nil || len(cookie.Value) < 32 || len(cookie.Value) > 128 {
		return p, fail(401, "authentication required")
	}
	err := a.pool.QueryRow(ctx, `SELECT u.id::text,u.name,u.email,s.csrf_token,u.oidc_issuer,u.platform_admin,u.email_verified FROM user_sessions s JOIN users u ON u.id=s.user_id
  WHERE s.token_hash=$1 AND s.expires_at>clock_timestamp() AND u.enabled`, hashSecret(cookie.Value)).Scan(&p.UserID, &p.Name, &p.Email, &p.CSRF, &p.Issuer, &p.PlatformAdmin, &p.EmailVerified)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, fail(401, "session expired")
	}
	return p, err
}
func (a *authServer) protect(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		p, err := a.authenticate(r)
		if err != nil {
			respondError(w, err)
			return
		}
		if p.UserID != "" && r.Method != "GET" && r.Method != "HEAD" {
			if r.Header.Get("Origin") != a.config.PublicURL || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(p.CSRF)) != 1 {
				writeError(w, "invalid request origin or CSRF token", 403)
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, p)))
	}
}
func meHandler(w http.ResponseWriter, r *http.Request) {
	p, err := requestPrincipal(r)
	if err != nil {
		respondError(w, err)
		return
	}
	if p.UserID == "" {
		writeError(w, "user session required", 403)
		return
	}
	writeJSON(w, 200, map[string]any{"id": p.UserID, "name": p.Name, "email": p.Email, "csrf_token": p.CSRF, "platform_admin": p.PlatformAdmin, "email_verified": p.EmailVerified, "execution_policy": map[string]any{"shell_enabled": executionPolicy.ShellAllowed(), "allowed_origins": executionPolicy.Origins()}})
}
func teamsHandler(w http.ResponseWriter, r *http.Request) {
	p, err := requestPrincipal(r)
	if err != nil {
		respondError(w, err)
		return
	}
	if p.UserID == "" {
		writeError(w, "user session required", 403)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := db.Query(ctx, `SELECT t.id::text,t.name,m.role FROM teams t JOIN team_memberships m ON m.team_id=t.id WHERE m.user_id=$1 AND t.enabled ORDER BY t.name,t.id`, p.UserID)
	if err != nil {
		respondError(w, err)
		return
	}
	defer rows.Close()
	result := []map[string]string{}
	for rows.Next() {
		var id, name, role string
		if err = rows.Scan(&id, &name, &role); err != nil {
			respondError(w, err)
			return
		}
		result = append(result, map[string]string{"id": id, "name": name, "role": role})
	}
	if err = rows.Err(); err != nil {
		respondError(w, err)
		return
	}
	writeJSON(w, 200, result)
}
func applicationsHandler(w http.ResponseWriter, r *http.Request) {
	p, err := requestPrincipal(r)
	if err != nil {
		respondError(w, err)
		return
	}
	if p.UserID == "" {
		writeError(w, "user session required", 403)
		return
	}
	q := r.URL.Query()
	q.Set("team_id", r.PathValue("team_id"))
	r.URL.RawQuery = q.Encode()
	scope, err := resolveScope(r, false, "")
	if err != nil {
		respondError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := db.Query(ctx, "SELECT id::text,name,enabled FROM applications WHERE team_id=$1 ORDER BY name,id", scope.TeamID)
	if err != nil {
		respondError(w, err)
		return
	}
	defer rows.Close()
	result := []map[string]any{}
	for rows.Next() {
		var id, name string
		var enabled bool
		if err = rows.Scan(&id, &name, &enabled); err != nil {
			respondError(w, err)
			return
		}
		result = append(result, map[string]any{"id": id, "name": name, "enabled": enabled})
	}
	if err = rows.Err(); err != nil {
		respondError(w, err)
		return
	}
	writeJSON(w, 200, result)
}
