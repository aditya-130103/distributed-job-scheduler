package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func writeError(w http.ResponseWriter, message string, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{
		"error":  message,
		"status": code,
	})
}

func writeJSON(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(data)
}

func middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestID := uuid.NewString()
		r = r.WithContext(context.WithValue(r.Context(), requestIDKey{}, requestID))
		w.Header().Set("X-Request-ID", requestID)
		w.Header().Set("Cache-Control", "private, no-store")

		if r.URL.Path == "/favicon.ico" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rw := &responseWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		httpRequestDuration.WithLabelValues(r.Method, route, strconv.Itoa(rw.status)).Observe(time.Since(start).Seconds())
		level := slog.LevelInfo
		if r.Method == http.MethodGet {
			level = slog.LevelDebug
		}
		if rw.status >= 400 {
			level = slog.LevelWarn
		}
		if rw.status >= 500 {
			level = slog.LevelError
		}
		slog.Log(r.Context(), level, "http.request_completed", "request_id", requestID,
			"method", r.Method, "route", route, "job_id", r.PathValue("id"),
			"status_code", rw.status, "duration_ms", time.Since(start).Milliseconds())
	})
}

type requestIDKey struct{}

func requestID(r *http.Request) string {
	value, _ := r.Context().Value(requestIDKey{}).(string)
	return value
}

type responseWriter struct {
	http.ResponseWriter
	status int
}

func (rw *responseWriter) WriteHeader(code int) {
	rw.status = code
	rw.ResponseWriter.WriteHeader(code)
}

func homeHandler(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("API Service is running"))
}

func createJobHandler(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, "request body exceeds 1 MiB", http.StatusRequestEntityTooLarge)
		} else {
			writeError(w, "failed to read request body", http.StatusBadRequest)
		}
		return
	}
	defer r.Body.Close()

	var req CreateJobRequest
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&req); err != nil {
		writeError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err = decoder.Decode(&struct{}{}); err != io.EOF {
		writeError(w, "expected a single JSON object", 400)
		return
	}
	scope, err := resolveScope(r, true, req.ApplicationID)
	if err != nil {
		respondError(w, err)
		return
	}
	if scope.ApplicationID == "" {
		writeError(w, "application_id is required for submission", 400)
		return
	}
	if req.Payload == nil {
		req.Payload = json.RawMessage(`{}`)
	}
	if req.Type == "" {
		writeError(w, "type is required", http.StatusBadRequest)
		return
	}
	if req.Type != "noop" && req.Type != "http_call" && req.Type != "shell" {
		writeError(w, "invalid type. allowed types are: noop, http_call, shell", http.StatusBadRequest)
		return
	}
	if req.MaxRetries < 0 {
		writeError(w, "max_retries must be >= 0", http.StatusBadRequest)
		return
	}
	if req.TimeoutSeconds < 0 || req.TimeoutSeconds > 3600 {
		writeError(w, "timeout_seconds must be between 0 (default) and 3600", http.StatusBadRequest)
		return
	}

	if req.MaxRetries == 0 {
		req.MaxRetries = 3
	}
	if req.TimeoutSeconds == 0 {
		req.TimeoutSeconds = 30
	}

	now := time.Now()
	job := Job{
		ID: uuid.New().String(), TeamID: scope.TeamID, ApplicationID: scope.ApplicationID, CreatedByUserID: scope.UserID, CreatedByKeyID: scope.KeyID,
		Type:           req.Type,
		Status:         "pending",
		Payload:        req.Payload,
		MaxRetries:     req.MaxRetries,
		RetryCount:     0,
		TimeoutSeconds: req.TimeoutSeconds,
		CallbackURL:    req.CallbackURL,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	identity, err := identifySubmission(r.Header, job)
	if err != nil {
		respondError(w, err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	accepted, replayed, err := persistJob(ctx, job, identity)
	if err != nil {
		if executionpolicy.IsViolation(err) {
			rejectExecution(w, r, scope, job.Type, err)
			return
		}
		var denied *apiError
		if errors.As(err, &denied) {
			if denied.code == http.StatusConflict {
				requestLogger(r, scope).Warn("job.submission_conflict", "reason", denied.message)
			}
			respondError(w, err)
		} else {
			requestLogger(r, scope).Error("job.accept_failed", "job_id", job.ID, "error", logError(err))
			writeError(w, "failed to persist job", 500)
		}
		return
	}
	job = accepted
	if replayed {
		w.Header().Set("Idempotency-Replayed", "true")
		requestLogger(r, scope).Info("job.submission_replayed", "job_id", job.ID, "status", job.Status)
		writeJSON(w, http.StatusOK, job)
		return
	}
	if identity.keyHash != nil {
		w.Header().Set("Idempotency-Replayed", "false")
	}
	jobsSubmittedTotal.WithLabelValues(job.Type).Inc()
	requestLogger(r, scope).Info("job.accepted", "job_id", job.ID, "job_type", job.Type,
		"attempt", 0, "status", "pending", "max_retries", job.MaxRetries, "timeout_seconds", job.TimeoutSeconds,
		"callback_configured", job.CallbackURL != "", "outbox_committed", true)

	writeJSON(w, http.StatusCreated, job)
}

// Only fields that cannot bypass execution ownership are writable.
type updateJobRequest struct {
	Payload        json.RawMessage `json:"payload"`
	MaxRetries     *int            `json:"max_retries"`
	TimeoutSeconds *int            `json:"timeout_seconds"`
	CallbackURL    *string         `json:"callback_url"`
}

func updateJobHandler(w http.ResponseWriter, r *http.Request) {
	scope, err := resolveScope(r, true, "")
	if err != nil {
		respondError(w, err)
		return
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, "invalid job id", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var req updateJobRequest
	if err := decoder.Decode(&req); err != nil {
		writeError(w, "invalid update; only payload, max_retries, timeout_seconds and callback_url are editable", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeError(w, "expected a single JSON object", http.StatusBadRequest)
		return
	}
	if req.MaxRetries != nil && *req.MaxRetries < 0 {
		writeError(w, "max_retries must be >= 0", http.StatusBadRequest)
		return
	}
	if req.TimeoutSeconds != nil && (*req.TimeoutSeconds <= 0 || *req.TimeoutSeconds > 3600) {
		writeError(w, "timeout_seconds must be between 1 and 3600", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var current Job
	err = db.QueryRow(ctx, "SELECT type,payload,COALESCE(callback_url,''),application_id::text FROM jobs j WHERE j.id=$1 AND j.status='pending' AND j.retry_count=0 AND "+scopeSQL("j", 2), append([]any{id}, scope.args()...)...).Scan(&current.Type, &current.Payload, &current.CallbackURL, &current.ApplicationID)
	if errors.Is(err, pgx.ErrNoRows) {
		writeMutationConflict(ctx, w, scope, id, "job can only be edited before its first execution")
		return
	}
	if err != nil {
		respondError(w, err)
		return
	}
	if req.Payload != nil {
		current.Payload = req.Payload
	}
	if req.CallbackURL != nil {
		current.CallbackURL = *req.CallbackURL
	}
	if err := executionPolicy.ValidateJob(current.Type, current.Payload, current.CallbackURL); err != nil {
		rejectExecution(w, r, scope, current.Type, err)
		return
	}
	if err := requireCallbackSigning(ctx, db, current.ApplicationID, current.CallbackURL); err != nil {
		respondError(w, err)
		return
	}
	tag, err := db.Exec(ctx, `UPDATE jobs j
        SET payload=COALESCE($1::jsonb,payload), max_retries=COALESCE($2,max_retries),
            timeout_seconds=COALESCE($3,timeout_seconds), callback_url=COALESCE($4,callback_url), updated_at=now()
        WHERE j.id=$5 AND status='pending' AND retry_count=0 AND `+scopeSQL("j", 6),
		append([]any{req.Payload, req.MaxRetries, req.TimeoutSeconds, req.CallbackURL, id}, scope.args()...)...)
	if err != nil {
		requestLogger(r, scope).Error("job.update_failed", "job_id", id, "error", logError(err))
		writeError(w, "failed to update job", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		writeMutationConflict(ctx, w, scope, id, "job can only be edited before its first execution")
		return
	}
	requestLogger(r, scope).Info("job.updated", "job_id", id)
	writeJSON(w, http.StatusOK, map[string]any{"message": "job updated successfully"})
}

func cancelJobHandler(w http.ResponseWriter, r *http.Request) {
	scope, err := resolveScope(r, true, "")
	if err != nil {
		respondError(w, err)
		return
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, "invalid job id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	// Competes atomically with the worker's pending -> running claim.
	var kind string
	err = db.QueryRow(ctx, `UPDATE jobs j SET status='cancelled', next_attempt_at=NULL, deferred_reason=NULL, updated_at=now()
        WHERE j.id=$1 AND status='pending' AND `+scopeSQL("j", 2)+` RETURNING type`, append([]any{id}, scope.args()...)...).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		writeMutationConflict(ctx, w, scope, id, "only pending jobs can be cancelled")
		return
	}
	if err != nil {
		requestLogger(r, scope).Error("job.cancel_failed", "job_id", id, "error", logError(err))
		writeError(w, "failed to cancel job", http.StatusInternalServerError)
		return
	}
	jobOutcomes.WithLabelValues(metricJobType(kind), "cancelled").Inc()
	requestLogger(r, scope).Info("job.cancelled", "job_id", id, "status", "cancelled")
	writeJSON(w, http.StatusOK, map[string]any{"message": "job cancelled successfully"})
}

func writeMutationConflict(ctx context.Context, w http.ResponseWriter, scope accessScope, id, message string) {
	var exists bool
	if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM jobs j WHERE j.id=$1 AND "+scopeSQL("j", 2)+")", append([]any{id}, scope.args()...)...).Scan(&exists); err != nil {
		writeError(w, "failed to query job", http.StatusInternalServerError)
	} else if !exists {
		writeError(w, "job not found", http.StatusNotFound)
	} else {
		writeError(w, message, http.StatusConflict)
	}
}
