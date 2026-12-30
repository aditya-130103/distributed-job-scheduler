package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func getNotificationHandler(w http.ResponseWriter, r *http.Request) {
	scope, err := resolveScope(r, false, "")
	if err != nil {
		respondError(w, err)
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, "invalid job id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var body []byte
	err = db.QueryRow(ctx, `SELECT jsonb_build_object(
		'event_id',d.id,'job_id',d.job_id,'status',d.status,'attempt_count',d.attempt_count,
		'max_attempts',d.max_attempts,'replay_count',d.replay_count,'next_attempt_at',d.next_attempt_at,
		'deferred_reason',d.deferred_reason,'circuit_wait_started_at',d.circuit_wait_started_at,'last_error',d.last_error,'last_http_status',d.last_http_status,'delivered_at',d.delivered_at,
		'created_at',d.created_at,'updated_at',d.updated_at,'last_replayed_at',d.last_replayed_at,
		'attempts',COALESCE((SELECT jsonb_agg(to_jsonb(a) ORDER BY a.replay_count DESC,a.attempt DESC) FROM (
		  SELECT replay_count,attempt,status,http_status,error,started_at,finished_at
		  FROM webhook_attempts WHERE delivery_id=d.id ORDER BY replay_count DESC,attempt DESC LIMIT 20
		) a),'[]'::jsonb)) FROM webhook_deliveries d JOIN jobs j ON j.id=d.job_id WHERE j.id=$1 AND `+scopeSQL("j", 2), append([]any{id.String()}, scope.args()...)...).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, "notification not found", http.StatusNotFound)
		return
	}
	if err != nil {
		writeError(w, "unable to read notification", http.StatusServiceUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, json.RawMessage(body))
}

func replayNotificationHandler(w http.ResponseWriter, r *http.Request) {
	scope, err := resolveScope(r, true, "")
	if err != nil {
		respondError(w, err)
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, "invalid job id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var eventID string
	var replay int
	err = db.QueryRow(ctx, `UPDATE webhook_deliveries d SET status='pending',attempt_count=0,replay_count=replay_count+1,
		next_attempt_at=clock_timestamp(),updated_at=clock_timestamp(),last_replayed_at=clock_timestamp(),
		last_error=NULL,last_http_status=NULL,deferred_reason=NULL,circuit_wait_started_at=NULL FROM jobs j WHERE d.job_id=j.id AND j.id=$1 AND d.status='exhausted' AND `+scopeSQL("j", 2)+`
 RETURNING d.id::text,d.replay_count`, append([]any{id.String()}, scope.args()...)...).Scan(&eventID, &replay)
	if errors.Is(err, pgx.ErrNoRows) {
		var exists bool
		if err = db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM webhook_deliveries d JOIN jobs j ON j.id=d.job_id WHERE j.id=$1 AND "+scopeSQL("j", 2)+")", append([]any{id.String()}, scope.args()...)...).Scan(&exists); err != nil {
			writeError(w, "unable to replay notification", http.StatusServiceUnavailable)
		} else if !exists {
			writeError(w, "notification not found", http.StatusNotFound)
		} else {
			writeError(w, "only exhausted notifications can be replayed", http.StatusConflict)
		}
		return
	}
	if err != nil {
		writeError(w, "unable to replay notification", http.StatusServiceUnavailable)
		return
	}
	requestLogger(r, scope).Warn("callback.replay_requested", "job_id", id.String(), "event_id", eventID, "replay_count", replay)
	writeJSON(w, http.StatusAccepted, map[string]any{"event_id": eventID, "status": "pending", "replay_count": replay})
}
