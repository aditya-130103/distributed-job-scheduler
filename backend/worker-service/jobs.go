package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/jackc/pgx/v5"
)

func (runner *jobRunner) claimJob(ctx context.Context, id string, attempt int) (*Job, error) {
	var job Job
	started := time.Now()
	workerID := runner.consumer
	if workerID == "" {
		workerID = "worker-" + rand.Text()
	}
	var leaseRemaining, taskRemaining float64
	err := runner.db.QueryRow(ctx, `UPDATE jobs
        SET status='running', execution_token=gen_random_uuid(), updated_at=clock_timestamp(),
            worker_id=$3, execution_deadline=clock_timestamp()+(timeout_seconds * interval '1 second'),
            lease_expires_at=clock_timestamp()+LEAST($4 * interval '1 millisecond',(timeout_seconds+5) * interval '1 second')
        WHERE id=$1 AND status='pending' AND retry_count=$2
        RETURNING id::text, type, status, payload, max_retries, retry_count, timeout_seconds,
                  COALESCE(callback_url,''), COALESCE(error_message,''), created_at, updated_at, execution_token::text,worker_id,
                  EXTRACT(EPOCH FROM (lease_expires_at-clock_timestamp()))::double precision,
                  EXTRACT(EPOCH FROM (execution_deadline-clock_timestamp()))::double precision`,
		id, attempt, workerID, runner.leaseDuration().Milliseconds()).Scan(&job.ID, &job.Type, &job.Status, &job.Payload, &job.MaxRetries,
		&job.RetryCount, &job.TimeoutSeconds, &job.CallbackURL, &job.ErrorMessage,
		&job.CreatedAt, &job.UpdatedAt, &job.ExecutionToken, &job.WorkerID, &leaseRemaining, &taskRemaining)
	if err == nil {
		remaining := time.Duration(leaseRemaining * float64(time.Second))
		job.LeaseUntil = started.Add(remaining - runner.leaseMargin(remaining))
		job.TaskUntil = started.Add(time.Duration(taskRemaining * float64(time.Second)))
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
		if job.RetryCount < job.MaxRetries && !executionpolicy.IsViolation(execErr) {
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
	var lockedID string
	if err := tx.QueryRow(ctx, "SELECT id::text FROM jobs WHERE id=$1 FOR UPDATE", job.ID).Scan(&lockedID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE jobs
        SET status=$1, retry_count=$2, error_message=NULLIF($3,''), updated_at=clock_timestamp(), execution_token=NULL,
            worker_id=NULL,lease_expires_at=NULL,execution_deadline=NULL
        WHERE id=$4 AND status='running' AND retry_count=$5 AND execution_token=$6
          AND lease_expires_at>clock_timestamp()`,
		status, attempt, errorMessage, job.ID, job.RetryCount, job.ExecutionToken)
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
	if status == "completed" || status == "failed" {
		// Snapshot the notification atomically with the terminal outcome.
		_, err = tx.Exec(ctx, `INSERT INTO webhook_deliveries (job_id,callback_url,payload)
			SELECT id,callback_url,jsonb_strip_nulls(jsonb_build_object(
			  'job_id',id::text,'type',type,'status',status,'error',COALESCE(error_message,''),
			  'retry_count',retry_count::text,
			  'occurred_at',to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
			  'failed_at',CASE WHEN status='failed' THEN to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') END))
			FROM jobs WHERE id=$1 AND COALESCE(callback_url,'')<>''`, job.ID)
		if err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
