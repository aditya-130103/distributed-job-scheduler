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

func getJobAttemptsHandler(w http.ResponseWriter, r *http.Request) {
	scope, err := resolveScope(r, false, "")
	if err != nil {
		respondError(w, err)
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, "invalid job id", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var body []byte
	err = db.QueryRow(ctx, `SELECT jsonb_build_object(
  'attempts',COALESCE((SELECT jsonb_agg(to_jsonb(a) ORDER BY a.attempt DESC) FROM (
   SELECT attempt,worker_id,status,started_at,finished_at,error,http_status,retryable,next_attempt_at
   FROM job_attempts WHERE job_id=j.id ORDER BY attempt DESC LIMIT 50
  ) a),'[]'::jsonb),
  'has_more',EXISTS(SELECT 1 FROM job_attempts WHERE job_id=j.id ORDER BY attempt DESC OFFSET 50 LIMIT 1))
  FROM jobs j WHERE j.id=$1 AND `+scopeSQL("j", 2), append([]any{id.String()}, scope.args()...)...).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, "job not found", 404)
		return
	}
	if err != nil {
		writeError(w, "unable to read execution attempts", 503)
		return
	}
	writeJSON(w, 200, json.RawMessage(body))
}
