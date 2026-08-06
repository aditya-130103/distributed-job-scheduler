package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"time"

	redis "github.com/redis/go-redis/v9"
)

func jobExecuter(job *Job, messageID string) {
	var execErr error
	start := time.Now()

	switch job.Type {
	case "noop":
		job.Status = "completed"
		job.UpdatedAt = time.Now()
	case "http_call":
		var p struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			execErr = err
			break
		}
		resp, err := http.Get(p.URL)
		if err != nil {
			execErr = err
			break
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		log.Printf("http_call status=%d response=%s", resp.StatusCode, string(body))
		job.Status = "completed"
		job.UpdatedAt = time.Now()
	case "shell":
		var p struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(job.Payload, &p); err != nil {
			execErr = err
			break
		}
		cmd := exec.Command("sh", "-c", p.Command)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			execErr = err
			break
		}
		job.Status = "completed"
		job.UpdatedAt = time.Now()
	default:
		execErr = fmt.Errorf("unknown job type: %s", job.Type)
	}

	if execErr != nil {
		job.UpdatedAt = time.Now()
		if job.RetryCount < job.MaxRetries {
			job.RetryCount++
			log.Printf("job %s failed (attempt %d/%d): %v — re-queuing", job.ID, job.RetryCount, job.MaxRetries, execErr)
			_, err := db.Exec(context.Background(),
				"UPDATE jobs SET retry_count = $1, updated_at = $2 WHERE id = $3",
				job.RetryCount, job.UpdatedAt, job.ID)
			if err != nil {
				log.Printf("failed to update retry_count for job %s: %v", job.ID, err)
			}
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
				log.Printf("failed to re-queue job %s: %v", job.ID, err)
			}
		} else {
			job.Status = "failed"
			job.ErrorMessage = execErr.Error()
			log.Printf("job %s exhausted all retries (%d/%d): %v — moving to DLQ", job.ID, job.RetryCount, job.MaxRetries, execErr)
			_, err := db.Exec(context.Background(),
				"UPDATE jobs SET status = $1, error_message = $2, updated_at = $3 WHERE id = $4",
				job.Status, job.ErrorMessage, job.UpdatedAt, job.ID)
			if err != nil {
				log.Printf("failed to update job %s status: %v", job.ID, err)
			}
			err = redisClient.XAdd(context.Background(), &redis.XAddArgs{
				Stream: "jobs:dlq",
				MaxLen: 10000,
				Approx: true,
				Values: map[string]any{
					"id":           job.ID,
					"type":         job.Type,
					"payload":      string(job.Payload),
					"retry_count":  job.RetryCount,
					"max_retries":  job.MaxRetries,
					"error":        execErr.Error(),
					"callback_url": job.CallbackURL,
					"failed_at":    job.UpdatedAt.Format(time.RFC3339),
				},
			}).Err()
			if err != nil {
				log.Printf("failed to push job %s to DLQ: %v", job.ID, err)
			}
		}
	} else {
		_, err := db.Exec(context.Background(),
			"UPDATE jobs SET status = $1, updated_at = $2 WHERE id = $3",
			job.Status, job.UpdatedAt, job.ID)
		if err != nil {
			log.Printf("failed to update job %s status: %v", job.ID, err)
		}
	}

	if err := redisClient.XAck(context.Background(), "jobs", "workers", messageID).Err(); err != nil {
		log.Printf("failed to XACK message %s: %v", messageID, err)
	}

	jobDurationSeconds.WithLabelValues(job.Type).Observe(time.Since(start).Seconds())
	if execErr != nil {
		jobsFailedTotal.WithLabelValues(job.Type).Inc()
	} else {
		jobsProcessedTotal.WithLabelValues(job.Type).Inc()
	}
}
