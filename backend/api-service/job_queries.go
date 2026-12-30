package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const jobColumns = `j.id::text,j.type,j.status,j.payload,j.max_retries,j.retry_count,j.timeout_seconds,
 COALESCE(j.callback_url,''),j.error_message,j.created_at,j.updated_at,j.team_id::text,j.application_id::text,a.name,j.next_attempt_at,j.deferred_reason,j.circuit_wait_started_at`

func scanJob(row pgx.Row) (Job, error) {
	var j Job
	err := row.Scan(&j.ID, &j.Type, &j.Status, &j.Payload, &j.MaxRetries, &j.RetryCount, &j.TimeoutSeconds, &j.CallbackURL, &j.ErrorMessage, &j.CreatedAt, &j.UpdatedAt, &j.TeamID, &j.ApplicationID, &j.ApplicationName, &j.NextAttemptAt, &j.DeferredReason, &j.CircuitWaitStartedAt)
	return j, err
}

type jobCursor struct {
	CreatedAt                 time.Time
	ID, TeamID, ApplicationID string
}

func getJobHandler(w http.ResponseWriter, r *http.Request) {
	scope, err := resolveScope(r, false, "")
	if err != nil {
		respondError(w, err)
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 200 {
			writeError(w, "limit must be between 1 and 200", 400)
			return
		}
	}
	status := r.URL.Query().Get("status")
	switch status {
	case "", "pending", "running", "completed", "failed", "cancelled":
	default:
		writeError(w, "invalid status", 400)
		return
	}
	args := scope.args()
	query := "SELECT " + jobColumns + " FROM jobs j JOIN applications a ON a.id=j.application_id WHERE " + scopeSQL("j", 1)
	args = append(args, status)
	query += " AND ($5::text='' OR j.status=$5)"
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		var cursor jobCursor
		decoded, e := base64.RawURLEncoding.DecodeString(raw)
		if len(raw) > 1024 || e != nil || json.Unmarshal(decoded, &cursor) != nil || cursor.TeamID != scope.TeamID || cursor.ApplicationID != scope.ApplicationID || cursor.CreatedAt.IsZero() {
			writeError(w, "invalid cursor for scope", 400)
			return
		}
		if _, e = uuid.Parse(cursor.ID); e != nil {
			writeError(w, "invalid cursor", 400)
			return
		}
		args = append(args, cursor.CreatedAt, cursor.ID)
		query += " AND (j.created_at,j.id)<($6,$7::uuid)"
	}
	query += " ORDER BY j.created_at DESC,j.id DESC LIMIT " + strconv.Itoa(limit+1)
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		respondError(w, err)
		return
	}
	defer rows.Close()
	jobs := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			respondError(w, err)
			return
		}
		jobs = append(jobs, job)
	}
	if err = rows.Err(); err != nil {
		respondError(w, err)
		return
	}
	next := ""
	if len(jobs) > limit {
		jobs = jobs[:limit]
		last := jobs[len(jobs)-1]
		raw, _ := json.Marshal(jobCursor{last.CreatedAt, last.ID, scope.TeamID, scope.ApplicationID})
		next = base64.RawURLEncoding.EncodeToString(raw)
	}
	writeJSON(w, 200, map[string]any{"jobs": jobs, "next_cursor": next})
}
func getJobByIdHandler(w http.ResponseWriter, r *http.Request) {
	scope, err := resolveScope(r, false, "")
	if err != nil {
		respondError(w, err)
		return
	}
	id := r.PathValue("id")
	if _, err = uuid.Parse(id); err != nil {
		writeError(w, "invalid job id", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	job, err := scanJob(db.QueryRow(ctx, "SELECT "+jobColumns+" FROM jobs j JOIN applications a ON a.id=j.application_id WHERE j.id=$1 AND "+scopeSQL("j", 2), append([]any{id}, scope.args()...)...))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, "job not found", 404)
		return
	}
	if err != nil {
		respondError(w, err)
		return
	}
	writeJSON(w, 200, job)
}
func jobSummaryHandler(w http.ResponseWriter, r *http.Request) {
	scope, err := resolveScope(r, false, "")
	if err != nil {
		respondError(w, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var raw []byte
	err = db.QueryRow(ctx, `SELECT jsonb_build_object('total',count(*),'pending',count(*) FILTER(WHERE status='pending'),
 'running',count(*) FILTER(WHERE status='running'),'completed',count(*) FILTER(WHERE status='completed'),
 'failed',count(*) FILTER(WHERE status='failed'),'cancelled',count(*) FILTER(WHERE status='cancelled')) FROM jobs j WHERE `+scopeSQL("j", 1), scope.args()...).Scan(&raw)
	if err != nil {
		respondError(w, err)
		return
	}
	writeJSON(w, 200, json.RawMessage(raw))
}
