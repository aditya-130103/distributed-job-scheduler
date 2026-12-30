package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var signingRoots *webhooks.RootRing

type queryRower interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func requireCallbackSigning(ctx context.Context, q queryRower, app, callback string) error {
	if callback == "" {
		return nil
	}
	var key, root string
	err := q.QueryRow(ctx, "SELECT id::text,root_key_id FROM webhook_signing_keys WHERE application_id=$1 AND state='active'", app).Scan(&key, &root)
	if errors.Is(err, pgx.ErrNoRows) {
		return fail(409, "configure and activate a callback signing key in application settings first")
	}
	if err != nil {
		return err
	}
	if _, err = signingRoots.Derive(root, app, key); err != nil {
		return fail(503, "callback signing unavailable; contact the platform operator")
	}
	return nil
}

func webhookKeysHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		if err := applicationInTeam(ctx, tx, r, false); err != nil {
			return 0, nil, err
		}
		result, err := managementRows(ctx, tx, `SELECT jsonb_build_object('id',id,'state',state,'created_at',created_at,'activated_at',activated_at,'retire_at',retire_at,'revoked_at',revoked_at)
   FROM webhook_signing_keys WHERE application_id=$1
   ORDER BY CASE WHEN state IN ('pending','active') THEN 0 WHEN state='retiring' AND retire_at>now() THEN 1 ELSE 2 END,created_at DESC,id LIMIT 100`, r.PathValue("application_id"))
		return 200, result, err
	})
}
func stageWebhookKeyHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		if err := applicationInTeam(ctx, tx, r, true); err != nil {
			return 0, nil, err
		}
		app, team := r.PathValue("application_id"), r.PathValue("team_id")
		var pending bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM webhook_signing_keys WHERE application_id=$1 AND state='pending')", app).Scan(&pending); err != nil {
			return 0, nil, err
		}
		if pending {
			return 0, nil, fail(409, "activate or revoke the pending signing key first")
		}
		// Canonicalize the application UUID before key derivation.
		app = uuid.MustParse(app).String()
		id, root := uuid.NewString(), signingRoots.ActiveID()
		secret, err := signingRoots.Derive(root, app, id)
		if err != nil {
			return 0, nil, fail(503, "callback signing unavailable; contact the platform operator")
		}
		_, err = tx.Exec(ctx, "INSERT INTO webhook_signing_keys(id,application_id,root_key_id,state,created_by_user_id) VALUES($1,$2,$3,'pending',$4)", id, app, root, p.UserID)
		if err != nil {
			return 0, nil, err
		}
		if err = auditAccess(ctx, tx, p, team, "webhook_key.staged", id, map[string]string{"application_id": app}); err != nil {
			return 0, nil, err
		}
		return 201, map[string]string{"id": id, "state": "pending", "secret": webhooks.EncodeSecret(secret)}, nil
	})
}
func activateWebhookKeyHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var body struct {
		OverlapMinutes int `json:"overlap_minutes"`
	}
	if err := managementBody(w, r, &body); err != nil {
		respondError(w, err)
		return
	}
	if body.OverlapMinutes == 0 {
		body.OverlapMinutes = 60
	}
	if body.OverlapMinutes < 5 || body.OverlapMinutes > 1440 || !validUUID(r.PathValue("key_id")) {
		writeError(w, "valid key and overlap between 5 and 1440 minutes required", 400)
		return
	}
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		if err := applicationInTeam(ctx, tx, r, true); err != nil {
			return 0, nil, err
		}
		app, team, key := uuid.MustParse(r.PathValue("application_id")).String(), r.PathValue("team_id"), uuid.MustParse(r.PathValue("key_id")).String()
		var state, root string
		if err := tx.QueryRow(ctx, "SELECT state,root_key_id FROM webhook_signing_keys WHERE id=$1 AND application_id=$2 FOR UPDATE", key, app).Scan(&state, &root); err != nil {
			return 0, nil, err
		}
		if state == "active" {
			return 204, nil, nil
		}
		if state != "pending" {
			return 0, nil, fail(409, "only a pending signing key can be activated")
		}
		if _, err := signingRoots.Derive(root, app, key); err != nil {
			return 0, nil, fail(503, "callback signing root unavailable; contact the platform operator")
		}
		var retireAt time.Time
		if err := tx.QueryRow(ctx, "SELECT clock_timestamp()+($1*interval '1 minute')", body.OverlapMinutes).Scan(&retireAt); err != nil {
			return 0, nil, err
		}
		if _, err := tx.Exec(ctx, "UPDATE webhook_signing_keys SET state='retiring',retire_at=$2 WHERE application_id=$1 AND state='active'", app, retireAt); err != nil {
			return 0, nil, err
		}
		if _, err := tx.Exec(ctx, "UPDATE webhook_signing_keys SET state='active',activated_at=clock_timestamp() WHERE id=$1", key); err != nil {
			return 0, nil, err
		}
		err := auditAccess(ctx, tx, p, team, "webhook_key.activated", key, map[string]any{"application_id": app, "overlap_minutes": body.OverlapMinutes, "previous_key_retire_at": retireAt})
		return 204, nil, err
	})
}
func revokeWebhookKeyHandler(w http.ResponseWriter, r *http.Request) {
	if !validUUID(r.PathValue("key_id")) {
		writeError(w, "invalid key", 400)
		return
	}
	management(w, r, false, func(ctx context.Context, tx pgx.Tx, p principal) (int, any, error) {
		if err := applicationInTeam(ctx, tx, r, false); err != nil {
			return 0, nil, err
		}
		var state string
		key, app := r.PathValue("key_id"), r.PathValue("application_id")
		if err := tx.QueryRow(ctx, "SELECT state FROM webhook_signing_keys WHERE id=$1 AND application_id=$2 FOR UPDATE", key, app).Scan(&state); err != nil {
			return 0, nil, err
		}
		if state == "revoked" {
			return 204, nil, nil
		}
		if _, err := tx.Exec(ctx, "UPDATE webhook_signing_keys SET state='revoked',revoked_at=clock_timestamp() WHERE id=$1", key); err != nil {
			return 0, nil, err
		}
		return 204, nil, auditAccess(ctx, tx, p, r.PathValue("team_id"), "webhook_key.revoked", key, map[string]string{"application_id": app, "previous_state": state})
	})
}
