package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

func (runner *jobRunner) claimJob(ctx context.Context, id string, attempt int) (*Job, error) {
	var job Job
	err := runner.db.QueryRow(ctx, `UPDATE jobs
        SET status='running', execution_token=gen_random_uuid(), updated_at=now()
        WHERE id=$1 AND status='pending' AND retry_count=$2
        RETURNING id::text, type, status, payload, max_retries, retry_count, timeout_seconds,
                  COALESCE(callback_url,''), COALESCE(error_message,''), created_at, updated_at, execution_token::text`,
		id, attempt).Scan(&job.ID, &job.Type, &job.Status, &job.Payload, &job.MaxRetries,
		&job.RetryCount, &job.TimeoutSeconds, &job.CallbackURL, &job.ErrorMessage,
		&job.CreatedAt, &job.UpdatedAt, &job.ExecutionToken)
	if err == nil {
		return &job, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	var currentAttempt int
	var status string
	if err := runner.db.QueryRow(ctx, "SELECT retry_count,status FROM jobs WHERE id=$1", id).Scan(&currentAttempt, &status); err != nil {
		return nil, err
	}
	if attempt > currentAttempt {
		return nil, fmt.Errorf("delivery attempt %d is ahead of durable attempt %d", attempt, currentAttempt)
	}
	// Already owned, terminal, cancelled, or an older attempt. A duplicate
	// delivery has no authority to run it again.
	slog.Info("job.claim_skipped", "job_id", id, "attempt", attempt, "current_attempt", currentAttempt,
		"current_status", status, "reason", "state_or_attempt_mismatch")
	return nil, nil
}

func (runner *jobRunner) finishJob(ctx context.Context, job Job, execErr error) error {
	status, attempt, errorMessage := "completed", job.RetryCount, ""
	if execErr != nil {
		errorMessage = execErr.Error()
		status = "failed"
		if job.RetryCount < job.MaxRetries {
			status = "pending"
			attempt++
		}
	}
	finishedAt := time.Now().UTC()
	tx, err := runner.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE jobs
        SET status=$1, retry_count=$2, error_message=NULLIF($3,''), updated_at=$4, execution_token=NULL
        WHERE id=$5 AND status='running' AND retry_count=$6 AND execution_token=$7`,
		status, attempt, errorMessage, finishedAt, job.ID, job.RetryCount, job.ExecutionToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("execution ownership lost for job %s attempt %d", job.ID, job.RetryCount)
	}
	switch status {
	case "pending":
		_, err = tx.Exec(ctx, `INSERT INTO job_outbox (job_id, attempt, topic) VALUES ($1,$2,'jobs')`, job.ID, attempt)
	case "failed":
		payload, marshalErr := json.Marshal(map[string]string{
			"type": job.Type, "payload": string(job.Payload), "retry_count": strconv.Itoa(attempt),
			"max_retries": strconv.Itoa(job.MaxRetries), "error": errorMessage,
			"callback_url": job.CallbackURL, "failed_at": finishedAt.Format(time.RFC3339),
		})
		if marshalErr != nil {
			return marshalErr
		}
		_, err = tx.Exec(ctx, `INSERT INTO job_outbox (job_id, attempt, topic, payload) VALUES ($1,$2,'jobs:dlq',$3)`, job.ID, attempt, payload)
	}
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
