package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/mail"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type managementAction func(context.Context, pgx.Tx, principal) (int, any, error)

// Team-row locks serialize owner changes. Authorization is rechecked after the
// lock, so a queued operation cannot use an owner role removed by its predecessor.
func management(w http.ResponseWriter, r *http.Request, platform bool, action managementAction) {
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
	tx, err := db.Begin(ctx)
	if err != nil {
		respondError(w, err)
		return
	}
	defer tx.Rollback(ctx)
	if platform {
		var allowed bool
		err = tx.QueryRow(ctx, "SELECT platform_admin FROM users WHERE id=$1 AND enabled FOR SHARE", p.UserID).Scan(&allowed)
		if err == nil && !allowed {
			err = fail(403, "platform administrator required")
		}
	} else {
		team := r.PathValue("team_id")
		if _, err = uuid.Parse(team); err != nil {
			writeError(w, "invalid team identifier", 400)
			return
		}
		lock := " FOR UPDATE"
		if r.Method == "GET" {
			lock = " FOR SHARE"
		}
		var id string
		err = tx.QueryRow(ctx, "SELECT id::text FROM teams WHERE id=$1 AND enabled"+lock, team).Scan(&id)
		if err == nil {
			var role string
			err = tx.QueryRow(ctx, "SELECT m.role FROM team_memberships m JOIN users u ON u.id=m.user_id WHERE m.team_id=$1 AND m.user_id=$2 AND u.enabled", team, p.UserID).Scan(&role)
			if err == nil && role != "owner" {
				err = fail(403, "team owner required")
			}
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		err = fail(404, "scope not found")
	}
	if err != nil {
		respondError(w, err)
		return
	}
	status, result, err := action(ctx, tx, p)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" {
			err = fail(409, "that name or membership already exists")
		}
		if errors.Is(err, pgx.ErrNoRows) {
			err = fail(404, "resource not found")
		}
		respondError(w, err)
		return
	}
	if r.Method != "GET" {
		slog.Info("access.request_committed", "request_id", requestID(r), "actor_user_id", p.UserID, "team_id", r.PathValue("team_id"), "route", r.Pattern)
	}
	if status == 204 {
		w.WriteHeader(status)
		return
	}
	writeJSON(w, status, result)
}
func managementBody(w http.ResponseWriter, r *http.Request, target any) error {
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fail(400, "invalid request body")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return fail(400, "expected one JSON object")
	}
	return nil
}

var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func validName(name, slug string) bool {
	return len(strings.TrimSpace(name)) > 0 && len(name) <= 100 && slugPattern.MatchString(slug)
}
func validUUID(id string) bool { _, err := uuid.Parse(id); return err == nil }
func auditAccess(ctx context.Context, tx pgx.Tx, p principal, team, action, resource string, details any) error {
	body, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO access_audit(team_id,actor_user_id,action,resource_id,details) VALUES($1,$2,$3,$4,$5)", team, p.UserID, action, resource, body)
	return err
}
func managementRows(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]json.RawMessage, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []json.RawMessage{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		result = append(result, json.RawMessage(raw))
	}
	return result, rows.Err()
}
func platformTeamsHandler(w http.ResponseWriter, r *http.Request) {
	management(w, r, true, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		result, err := managementRows(ctx, tx, `SELECT jsonb_build_object('id',t.id,'name',t.name,'slug',t.slug,'enabled',t.enabled,
 'owner_count',(SELECT count(*) FROM team_memberships m JOIN users u ON u.id=m.user_id WHERE m.team_id=t.id AND m.role='owner' AND u.enabled))
 FROM teams t ORDER BY t.name,t.id LIMIT 100`)
		return 200, result, err
	})
}
func createTeamHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name, Slug  string
		OwnerUserID string `json:"owner_user_id"`
	}
	if err := managementBody(w, r, &body); err != nil {
		respondError(w, err)
		return
	}
	if !validName(body.Name, body.Slug) || !validUUID(body.OwnerUserID) {
		writeError(w, "name, lowercase slug and owner are required", 400)
		return
	}
	management(w, r, true, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		var owner string
		if err := tx.QueryRow(ctx, "SELECT id::text FROM users WHERE id=$1 AND enabled AND oidc_issuer=$2", body.OwnerUserID, p.Issuer).Scan(&owner); err != nil {
			return 0, nil, err
		}
		var id string
		if err := tx.QueryRow(ctx, "INSERT INTO teams(name,slug) VALUES($1,$2) RETURNING id::text", strings.TrimSpace(body.Name), body.Slug).Scan(&id); err != nil {
			return 0, nil, err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO team_memberships(team_id,user_id,role) VALUES($1,$2,'owner')", id, owner); err != nil {
			return 0, nil, err
		}
		err := auditAccess(ctx, tx, p, id, "team.created", id, map[string]string{"owner_user_id": owner, "name": body.Name})
		return 201, map[string]string{"id": id, "name": body.Name}, err
	})
}

// Existing teams from the CLI era get an explicit first owner; never guess one
// from email, login order, or who happens to be an operator.
func firstOwnerHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID string `json:"user_id"`
	}
	if err := managementBody(w, r, &body); err != nil {
		respondError(w, err)
		return
	}
	team := r.PathValue("team_id")
	if !validUUID(team) || !validUUID(body.UserID) {
		writeError(w, "valid team and user required", 400)
		return
	}
	management(w, r, true, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		var id string
		if err := tx.QueryRow(ctx, "SELECT id::text FROM teams WHERE id=$1 AND enabled FOR UPDATE", team).Scan(&id); err != nil {
			return 0, nil, err
		}
		var owners int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM team_memberships m JOIN users u ON u.id=m.user_id WHERE team_id=$1 AND role='owner' AND u.enabled", team).Scan(&owners); err != nil {
			return 0, nil, err
		}
		if owners != 0 {
			return 0, nil, fail(409, "this team already has an owner")
		}
		if err := tx.QueryRow(ctx, "SELECT id::text FROM users WHERE id=$1 AND enabled AND oidc_issuer=$2", body.UserID, p.Issuer).Scan(&id); err != nil {
			return 0, nil, err
		}
		if _, err := tx.Exec(ctx, "INSERT INTO team_memberships(team_id,user_id,role) VALUES($1,$2,'owner') ON CONFLICT(team_id,user_id) DO UPDATE SET role='owner'", team, id); err != nil {
			return 0, nil, err
		}
		return 204, nil, auditAccess(ctx, tx, p, team, "team.first_owner_assigned", id, map[string]string{"role": "owner"})
	})
}
func directoryHandler(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	address, err := mail.ParseAddress(email)
	if err != nil || address.Address != email || len(email) > 254 {
		writeError(w, "enter an exact email address", 400)
		return
	}
	p, err := requestPrincipal(r)
	if err != nil {
		respondError(w, err)
		return
	}
	r.SetPathValue("team_id", r.URL.Query().Get("team_id"))
	management(w, r, p.PlatformAdmin, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		result, err := managementRows(ctx, tx, "SELECT jsonb_build_object('id',id,'name',name,'email',email) FROM users WHERE enabled AND email_verified AND oidc_issuer=$1 AND lower(email)=lower($2) ORDER BY id LIMIT 10", p.Issuer, email)
		return 200, result, err
	})
}
func createApplicationHandler(w http.ResponseWriter, r *http.Request) {
	var body struct{ Name, Slug string }
	if err := managementBody(w, r, &body); err != nil {
		respondError(w, err)
		return
	}
	if !validName(body.Name, body.Slug) {
		writeError(w, "name and lowercase slug required", 400)
		return
	}
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		team := r.PathValue("team_id")
		var id string
		if err := tx.QueryRow(ctx, "INSERT INTO applications(team_id,name,slug) VALUES($1,$2,$3) RETURNING id::text", team, strings.TrimSpace(body.Name), body.Slug).Scan(&id); err != nil {
			return 0, nil, err
		}
		return 201, map[string]string{"id": id, "name": body.Name}, auditAccess(ctx, tx, p, team, "application.created", id, map[string]string{"name": body.Name})
	})
}
func applicationStateHandler(w http.ResponseWriter, r *http.Request) {
	var body struct{ Enabled *bool }
	if err := managementBody(w, r, &body); err != nil {
		respondError(w, err)
		return
	}
	if body.Enabled == nil || !validUUID(r.PathValue("application_id")) {
		writeError(w, "enabled and valid application required", 400)
		return
	}
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		team, app := r.PathValue("team_id"), r.PathValue("application_id")
		tag, err := tx.Exec(ctx, "UPDATE applications SET enabled=$1 WHERE id=$2 AND team_id=$3", *body.Enabled, app, team)
		if err != nil {
			return 0, nil, err
		}
		if tag.RowsAffected() != 1 {
			return 0, nil, fail(404, "application not found")
		}
		return 204, nil, auditAccess(ctx, tx, p, team, "application.state_changed", app, map[string]bool{"enabled": *body.Enabled})
	})
}
func membersHandler(w http.ResponseWriter, r *http.Request) {
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		result, err := managementRows(ctx, tx, "SELECT jsonb_build_object('id',u.id,'name',u.name,'email',u.email,'enabled',u.enabled,'role',m.role) FROM team_memberships m JOIN users u ON u.id=m.user_id WHERE m.team_id=$1 ORDER BY u.name,u.id LIMIT 200", r.PathValue("team_id"))
		return 200, result, err
	})
}
func changeMemberHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		UserID string `json:"user_id"`
		Role   string
	}
	remove := r.Method == "DELETE"
	if remove {
		body.UserID = r.PathValue("user_id")
	} else if err := managementBody(w, r, &body); err != nil {
		respondError(w, err)
		return
	}
	if !validUUID(body.UserID) || (!remove && body.Role != "owner" && body.Role != "operator" && body.Role != "viewer") {
		writeError(w, "valid user and role required", 400)
		return
	}
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		team := r.PathValue("team_id")
		var old string
		err := tx.QueryRow(ctx, "SELECT role FROM team_memberships WHERE team_id=$1 AND user_id=$2", team, body.UserID).Scan(&old)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return 0, nil, err
		}
		if remove && errors.Is(err, pgx.ErrNoRows) {
			return 0, nil, fail(404, "member not found")
		}
		if old == "owner" && (remove || body.Role != "owner") {
			var count int
			if err = tx.QueryRow(ctx, "SELECT count(*) FROM team_memberships m JOIN users u ON u.id=m.user_id WHERE m.team_id=$1 AND m.role='owner' AND u.enabled AND m.user_id<>$2", team, body.UserID).Scan(&count); err != nil {
				return 0, nil, err
			}
			if count == 0 {
				return 0, nil, fail(409, "assign another enabled owner before removing the last owner")
			}
		}
		action := "member.changed"
		if remove {
			_, err = tx.Exec(ctx, "DELETE FROM team_memberships WHERE team_id=$1 AND user_id=$2", team, body.UserID)
			action = "member.removed"
		} else {
			var id string
			if err = tx.QueryRow(ctx, "SELECT id::text FROM users WHERE id=$1 AND enabled AND oidc_issuer=$2", body.UserID, p.Issuer).Scan(&id); err != nil {
				return 0, nil, err
			}
			_, err = tx.Exec(ctx, "INSERT INTO team_memberships(team_id,user_id,role) VALUES($1,$2,$3) ON CONFLICT(team_id,user_id) DO UPDATE SET role=excluded.role", team, id, body.Role)
		}
		if err != nil {
			return 0, nil, err
		}
		return 204, nil, auditAccess(ctx, tx, p, team, action, body.UserID, map[string]string{"previous_role": old, "role": body.Role})
	})
}
func applicationInTeam(ctx context.Context, tx pgx.Tx, r *http.Request, enabled bool) error {
	app := r.PathValue("application_id")
	if !validUUID(app) {
		return fail(400, "invalid application")
	}
	var id string
	return tx.QueryRow(ctx, "SELECT id::text FROM applications WHERE id=$1 AND team_id=$2 AND (NOT $3::boolean OR enabled)", app, r.PathValue("team_id"), enabled).Scan(&id)
}
func keysHandler(w http.ResponseWriter, r *http.Request) {
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		if err := applicationInTeam(ctx, tx, r, false); err != nil {
			return 0, nil, err
		}
		result, err := managementRows(ctx, tx, "SELECT jsonb_build_object('id',id,'name',name,'created_at',created_at,'expires_at',expires_at,'revoked_at',revoked_at) FROM api_keys WHERE application_id=$1 ORDER BY created_at DESC,id DESC LIMIT 100", r.PathValue("application_id"))
		return 200, result, err
	})
}
func createKeyHandler(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string
		Days int
	}
	if err := managementBody(w, r, &body); err != nil {
		respondError(w, err)
		return
	}
	if len(strings.TrimSpace(body.Name)) == 0 || len(body.Name) > 100 || body.Days < 1 || body.Days > 365 {
		writeError(w, "name and expiry between 1 and 365 days required", 400)
		return
	}
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		if err := applicationInTeam(ctx, tx, r, true); err != nil {
			return 0, nil, err
		}
		secret := newSecret()
		var id string
		var expiry time.Time
		err := tx.QueryRow(ctx, "INSERT INTO api_keys(application_id,name,secret_hash,expires_at,created_by_user_id) VALUES($1,$2,$3,clock_timestamp()+($4*interval '1 day'),$5) RETURNING id::text,expires_at", r.PathValue("application_id"), strings.TrimSpace(body.Name), hashSecret(secret), body.Days, p.UserID).Scan(&id, &expiry)
		if err != nil {
			return 0, nil, err
		}
		if err = auditAccess(ctx, tx, p, r.PathValue("team_id"), "key.created", id, map[string]string{"application_id": r.PathValue("application_id"), "name": body.Name}); err != nil {
			return 0, nil, err
		}
		return 201, map[string]any{"id": id, "name": body.Name, "expires_at": expiry, "api_key": "sj_" + id + "." + secret}, nil
	})
}
func revokeKeyHandler(w http.ResponseWriter, r *http.Request) {
	if !validUUID(r.PathValue("key_id")) {
		writeError(w, "invalid key", 400)
		return
	}
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		if err := applicationInTeam(ctx, tx, r, false); err != nil {
			return 0, nil, err
		}
		var id string
		err := tx.QueryRow(ctx, "UPDATE api_keys SET revoked_at=COALESCE(revoked_at,clock_timestamp()) WHERE id=$1 AND application_id=$2 RETURNING id::text", r.PathValue("key_id"), r.PathValue("application_id")).Scan(&id)
		if err != nil {
			return 0, nil, err
		}
		return 204, nil, auditAccess(ctx, tx, p, r.PathValue("team_id"), "key.revoked", id, map[string]string{"application_id": r.PathValue("application_id")})
	})
}
func auditHandler(w http.ResponseWriter, r *http.Request) {
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		// Resolve display labels for old events without modifying their recorded
		// details. Names are current directory labels; stored event names take
		// precedence in the UI. Application/key lookups remain within this team.
		result, err := managementRows(ctx, tx, `WITH recent AS (
 SELECT * FROM access_audit WHERE team_id=$1 ORDER BY created_at DESC,id DESC LIMIT 100
) SELECT jsonb_build_object(
 'id',a.id,'actor_name',u.name,'actor_email',u.email,'actor_user_id',u.id,
 'action',a.action,'resource_id',a.resource_id,'details',a.details,'created_at',a.created_at,
 'member_name',COALESCE(NULLIF(person.name,''),person.email),
 'application_name',app.name,'key_name',CASE WHEN app.id IS NOT NULL THEN k.name END
) FROM recent a JOIN users u ON u.id=a.actor_user_id
LEFT JOIN users person ON person.oidc_issuer=u.oidc_issuer AND person.id=CASE
 WHEN a.action IN ('member.changed','member.removed','team.first_owner_assigned') THEN a.resource_id
 WHEN a.action='team.created' THEN (a.details->>'owner_user_id')::uuid END
LEFT JOIN api_keys k ON k.id=a.resource_id AND a.action IN ('key.created','key.revoked')
LEFT JOIN applications app ON app.team_id=a.team_id AND app.id=CASE
 WHEN a.action IN ('application.created','application.state_changed') THEN a.resource_id
 WHEN a.action IN ('key.created','key.revoked') THEN k.application_id
 WHEN a.action IN ('webhook_key.staged','webhook_key.activated','webhook_key.revoked') THEN (a.details->>'application_id')::uuid END
ORDER BY a.created_at DESC,a.id DESC`, r.PathValue("team_id"))
		return 200, result, err
	})
}
