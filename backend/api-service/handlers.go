package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"time"

	redis "github.com/redis/go-redis/v9"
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
		w.Header().Set("Access-Control-Allow-Origin", "*")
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
		log.Println(r.Method, r.URL.Path)
		next.ServeHTTP(rw, r)
		httpRequestDuration.WithLabelValues(r.Method, r.URL.Path, strconv.Itoa(rw.status)).Observe(time.Since(start).Seconds())
	})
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
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, err.Error(), http.StatusInternalServerError)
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
	if req.TimeoutSeconds < 0 {
		writeError(w, "timeout_seconds must be >= 0", http.StatusBadRequest)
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

	_, err = db.Exec(context.Background(),
		"INSERT INTO jobs (id, type, status, payload, max_retries, retry_count, timeout_seconds, callback_url, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)",
		job.ID, job.Type, job.Status, job.Payload, job.MaxRetries, job.RetryCount, job.TimeoutSeconds, job.CallbackURL, job.CreatedAt, job.UpdatedAt)
	if err != nil {
		writeError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	jobsSubmittedTotal.WithLabelValues(job.Type).Inc()

	err = redisClient.XAdd(context.Background(), &redis.XAddArgs{
		Stream: "jobs",
		MaxLen: 10000,
		Approx: true,
		Values: map[string]any{
			"id":              job.ID,
			"type":            job.Type,
			"status":          job.Status,
			"payload":         string(job.Payload),
			"max_retries":     job.MaxRetries,
			"retry_count":     job.RetryCount,
			"timeout_seconds": job.TimeoutSeconds,
			"callback_url":    job.CallbackURL,
			"created_at":      job.CreatedAt.Format(time.RFC3339),
			"updated_at":      job.UpdatedAt.Format(time.RFC3339),
		},
	}).Err()
	if err != nil {
		log.Printf("failed to publish job %s to Redis: %v", job.ID, err)
	}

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

func updateJobHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	row := db.QueryRow(context.Background(),
		"SELECT id, type, status, payload, max_retries, retry_count, timeout_seconds, callback_url, error_message, created_at, updated_at FROM jobs WHERE id = $1", id)

	var job Job
	if err := row.Scan(&job.ID, &job.Type, &job.Status, &job.Payload, &job.MaxRetries, &job.RetryCount, &job.TimeoutSeconds, &job.CallbackURL, &job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt); err != nil {
		writeError(w, "job not found", http.StatusNotFound)
		return
	}

	defer r.Body.Close()
	var req Job
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, err.Error(), http.StatusBadRequest)
		return
	}

	if req.Status != "" {
		job.Status = req.Status
	}
	if req.Payload != nil {
		job.Payload = req.Payload
	}
	if req.MaxRetries != 0 {
		job.MaxRetries = req.MaxRetries
	}
	if req.RetryCount != 0 {
		job.RetryCount = req.RetryCount
	}
	if req.TimeoutSeconds != 0 {
		job.TimeoutSeconds = req.TimeoutSeconds
	}
	if req.CallbackURL != "" {
		job.CallbackURL = req.CallbackURL
	}

	_, err := db.Exec(context.Background(),
		"UPDATE jobs SET status = $1, payload = $2, max_retries = $3, retry_count = $4, timeout_seconds = $5, callback_url = $6, updated_at = $7 WHERE id = $8",
		job.Status, job.Payload, job.MaxRetries, job.RetryCount, job.TimeoutSeconds, job.CallbackURL, time.Now(), id)
	if err != nil {
		writeError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"message": "job updated successfully"})
}

func cancelJobHandler(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	row := db.QueryRow(context.Background(),
		"SELECT id, type, status, payload, max_retries, retry_count, timeout_seconds, callback_url, error_message, created_at, updated_at FROM jobs WHERE id = $1", id)

	var job Job
	if err := row.Scan(&job.ID, &job.Type, &job.Status, &job.Payload, &job.MaxRetries, &job.RetryCount, &job.TimeoutSeconds, &job.CallbackURL, &job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt); err != nil {
		writeError(w, "job not found", http.StatusNotFound)
		return
	}

	if job.Status == "running" || job.Status == "completed" || job.Status == "cancelled" {
		writeError(w, "job is not cancellable", http.StatusBadRequest)
		return
	}

	_, err := db.Exec(context.Background(),
		"UPDATE jobs SET status = 'cancelled', updated_at = $1 WHERE id = $2", time.Now(), id)
	if err != nil {
		writeError(w, err.Error(), http.StatusInternalServerError)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"message": "job cancelled successfully"})
}
