package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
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
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Expose-Headers", "X-Request-ID")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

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

func getJobHandler(w http.ResponseWriter, r *http.Request) {
	rows, err := db.Query(context.Background(),
		"SELECT id, type, status, payload, max_retries, retry_count, timeout_seconds, callback_url, error_message, created_at, updated_at FROM jobs")
	if err != nil {
		writeError(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	var jobs []Job
	for rows.Next() {
		var job Job
		err = rows.Scan(&job.ID, &job.Type, &job.Status, &job.Payload, &job.MaxRetries, &job.RetryCount, &job.TimeoutSeconds, &job.CallbackURL, &job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt)
		if err != nil {
			writeError(w, err.Error(), http.StatusInternalServerError)
			return
		}
		jobs = append(jobs, job)
	}

	writeJSON(w, http.StatusOK, jobs)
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
	if err = json.Unmarshal(body, &req); err != nil {
		writeError(w, err.Error(), http.StatusBadRequest)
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
		ID:             uuid.New().String(),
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

	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if err := persistJob(ctx, job); err != nil {
		slog.Error("job.accept_failed", "job_id", job.ID, "request_id", requestID(r), "error", logError(err))
		writeError(w, "failed to persist job", http.StatusInternalServerError)
		return
	}
	jobsSubmittedTotal.WithLabelValues(job.Type).Inc()
	slog.Info("job.accepted", "job_id", job.ID, "request_id", requestID(r), "job_type", job.Type,
		"attempt", 0, "status", "pending", "max_retries", job.MaxRetries, "timeout_seconds", job.TimeoutSeconds,
		"callback_configured", job.CallbackURL != "", "outbox_committed", true)

	writeJSON(w, http.StatusCreated, job)
}

func getJobByIdHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	row := db.QueryRow(context.Background(),
		"SELECT id, type, status, payload, max_retries, retry_count, timeout_seconds, callback_url, error_message, created_at, updated_at FROM jobs WHERE id = $1", id)

	var job Job
	if err := row.Scan(&job.ID, &job.Type, &job.Status, &job.Payload, &job.MaxRetries, &job.RetryCount, &job.TimeoutSeconds, &job.CallbackURL, &job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt); err != nil {
		writeError(w, "job not found", http.StatusNotFound)
		return
	}

	writeJSON(w, http.StatusOK, job)
}

// Only fields that cannot bypass execution ownership are writable.
type updateJobRequest struct {
	Payload        json.RawMessage `json:"payload"`
	MaxRetries     *int            `json:"max_retries"`
	TimeoutSeconds *int            `json:"timeout_seconds"`
	CallbackURL    *string         `json:"callback_url"`
}

func updateJobHandler(w http.ResponseWriter, r *http.Request) {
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
	tag, err := db.Exec(ctx, `UPDATE jobs
        SET payload=COALESCE($1::jsonb,payload), max_retries=COALESCE($2,max_retries),
            timeout_seconds=COALESCE($3,timeout_seconds), callback_url=COALESCE($4,callback_url), updated_at=now()
        WHERE id=$5 AND status='pending' AND retry_count=0`,
		req.Payload, req.MaxRetries, req.TimeoutSeconds, req.CallbackURL, id)
	if err != nil {
		slog.Error("job.update_failed", "job_id", id, "request_id", requestID(r), "error", logError(err))
		writeError(w, "failed to update job", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		writeMutationConflict(ctx, w, id, "job can only be edited before its first execution")
		return
	}
	slog.Info("job.updated", "job_id", id, "request_id", requestID(r))
	writeJSON(w, http.StatusOK, map[string]any{"message": "job updated successfully"})
}

func cancelJobHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, "invalid job id", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	// Competes atomically with the worker's pending -> running claim.
	tag, err := db.Exec(ctx, `UPDATE jobs SET status='cancelled', updated_at=now()
        WHERE id=$1 AND status='pending'`, id)
	if err != nil {
		slog.Error("job.cancel_failed", "job_id", id, "request_id", requestID(r), "error", logError(err))
		writeError(w, "failed to cancel job", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		writeMutationConflict(ctx, w, id, "only pending jobs can be cancelled")
		return
	}
	slog.Info("job.cancelled", "job_id", id, "request_id", requestID(r), "status", "cancelled")
	writeJSON(w, http.StatusOK, map[string]any{"message": "job cancelled successfully"})
}

func writeMutationConflict(ctx context.Context, w http.ResponseWriter, id, message string) {
	var exists bool
	if err := db.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM jobs WHERE id=$1)", id).Scan(&exists); err != nil {
		writeError(w, "failed to query job", http.StatusInternalServerError)
	} else if !exists {
		writeError(w, "job not found", http.StatusNotFound)
	} else {
		writeError(w, message, http.StatusConflict)
	}
}
