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

	"github.com/aditya-130103/distributed-job-scheduler/backend/circuitbreaker"
	"github.com/jackc/pgx/v5"
)

var errAttemptNotDue = errors.New("attempt_not_due")

func (runner *jobRunner) claimJob(ctx context.Context, id string, attempt int) (*Job, error) {
	tx, err := runner.db.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var job Job
	var next, first *time.Time
	var now time.Time
	err = tx.QueryRow(ctx, `SELECT type,payload,status,retry_count,timeout_seconds,next_attempt_at,circuit_wait_started_at,clock_timestamp()
 FROM jobs WHERE id=$1 FOR UPDATE`, id).Scan(&job.Type, &job.Payload, &job.Status, &job.RetryCount, &job.TimeoutSeconds, &next, &first, &now)
	if err != nil {
		return nil, err
	}
	if attempt > job.RetryCount {
		return nil, fmt.Errorf("delivery attempt %d is ahead of durable attempt %d", attempt, job.RetryCount)
	}
	if attempt != job.RetryCount || job.Status != "pending" {
		slog.Info("job.claim_skipped", "job_id", id, "attempt", attempt, "current_attempt", job.RetryCount, "current_status", job.Status, "reason", "state_or_attempt_mismatch")
		return nil, nil
	}
	if next != nil && next.After(now) {
		return nil, errAttemptNotDue
	}
	if circuitbreaker.Expired(first, now) {
		if err = failDeferredJob(ctx, tx, id); err != nil {
			return nil, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, err
		}
		slog.Warn("job.circuit_wait_expired", "job_id", id, "attempt", attempt)
		circuitEvents.WithLabelValues("expired").Inc()
		jobOutcomes.WithLabelValues(metricJobType(job.Type), "failed").Inc()
		return nil, nil
	}
	origin := ""
	if job.Type == "http_call" && (runner.policy == nil || runner.policy.ValidateJob(job.Type, job.Payload, "") == nil) {
		var payload struct {
			URL string `json:"url"`
		}
		if json.Unmarshal(job.Payload, &payload) == nil {
			origin = circuitbreaker.Origin(payload.URL)
		}
	}
	decision, err := circuitbreaker.Gate(ctx, tx, "job", origin, time.Duration(job.TimeoutSeconds+20)*time.Second)
	if err != nil {
		return nil, err
	}
	if !decision.Allowed {
		if first == nil {
			first = &now
		}
		due := circuitbreaker.Delay(decision, first, now)
		_, err = tx.Exec(ctx, `UPDATE jobs SET next_attempt_at=$2,deferred_reason=$3,circuit_wait_started_at=COALESCE(circuit_wait_started_at,clock_timestamp()),updated_at=clock_timestamp() WHERE id=$1`, id, due, circuitbreaker.Reason(decision))
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO job_outbox(job_id,attempt,topic,available_at) VALUES($1,$2,'jobs',$3)
   ON CONFLICT(job_id,attempt,topic) DO UPDATE SET available_at=excluded.available_at,published_at=NULL,
   claim_token=NULL,claim_until=NULL,inspection_token=NULL,redis_message_id=NULL,next_check_at=excluded.available_at`, id, attempt, due)
		if err != nil {
			return nil, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, err
		}
		circuitEvents.WithLabelValues("deferred").Inc()
		slog.Info("job.circuit_deferred", "job_id", id, "attempt", attempt, "origin", origin, "circuit_state", decision.State, "next_attempt_at", due, "outbox_committed", true)
		return nil, nil
	}
	job.Circuit = decision.Permit
	workerID := runner.consumer
	if workerID == "" {
		workerID = "worker-" + rand.Text()
	}
	started := time.Now()
	var leaseRemaining, taskRemaining float64
	err = tx.QueryRow(ctx, `WITH claimed AS (
 UPDATE jobs SET status='running',execution_token=gen_random_uuid(),updated_at=clock_timestamp(),next_attempt_at=NULL,deferred_reason=NULL,
 worker_id=$3,execution_deadline=clock_timestamp()+(timeout_seconds*interval '1 second'),
 lease_expires_at=clock_timestamp()+LEAST($4*interval '1 millisecond',(timeout_seconds+5)*interval '1 second')
 WHERE id=$1 AND status='pending' AND retry_count=$2 RETURNING *
 ), history AS (
 INSERT INTO job_attempts(job_id,attempt,execution_token,worker_id,status,started_at)
 SELECT id,retry_count,execution_token,worker_id,'running',updated_at FROM claimed RETURNING job_id
 ) SELECT c.id::text,type,status,payload,max_retries,retry_count,timeout_seconds,COALESCE(callback_url,''),COALESCE(error_message,''),created_at,updated_at,execution_token::text,worker_id,
 EXTRACT(EPOCH FROM(lease_expires_at-clock_timestamp()))::double precision,EXTRACT(EPOCH FROM(execution_deadline-clock_timestamp()))::double precision
 FROM claimed c JOIN history h ON h.job_id=c.id`, id, attempt, workerID, runner.leaseDuration().Milliseconds()).Scan(&job.ID, &job.Type, &job.Status, &job.Payload, &job.MaxRetries, &job.RetryCount, &job.TimeoutSeconds, &job.CallbackURL, &job.ErrorMessage, &job.CreatedAt, &job.UpdatedAt, &job.ExecutionToken, &job.WorkerID, &leaseRemaining, &taskRemaining)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	remaining := time.Duration(leaseRemaining * float64(time.Second))
	job.LeaseUntil = started.Add(remaining - runner.leaseMargin(remaining))
	job.TaskUntil = started.Add(time.Duration(taskRemaining * float64(time.Second)))
	if origin != "" {
		circuitEvents.WithLabelValues("admitted").Inc()
	}
	return &job, nil
}

func (runner *jobRunner) finishJob(ctx context.Context, job Job, execErr error) error {
	status, attempt, errorMessage := "completed", job.RetryCount, ""
	decision := classifyFailure(execErr)
	if execErr != nil {
		errorMessage = decision.reason
		status = "failed"
		if job.RetryCount < job.MaxRetries && decision.retryable {
			status = "pending"
			attempt++
		}
	}
	var finishedAt time.Time
	var nextAttemptAt *time.Time
	tx, err := runner.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var lockedID string
	if err := tx.QueryRow(ctx, "SELECT id::text FROM jobs WHERE id=$1 FOR UPDATE", job.ID).Scan(&lockedID); err != nil {
		return err
	}
	err = tx.QueryRow(ctx, `UPDATE jobs
        SET status=$1::text, retry_count=$2, error_message=NULLIF($3,''), updated_at=clock_timestamp(), execution_token=NULL,
            next_attempt_at=CASE WHEN $1::text='pending' THEN LEAST(clock_timestamp()+(job_retry_delay_ms($2,$7) * interval '1 millisecond'),circuit_wait_started_at+interval '1 hour') ELSE NULL END,
            worker_id=NULL,lease_expires_at=NULL,execution_deadline=NULL
        WHERE id=$4 AND status='running' AND retry_count=$5 AND execution_token=$6
          AND lease_expires_at>clock_timestamp()
        RETURNING updated_at,next_attempt_at`,
		status, attempt, errorMessage, job.ID, job.RetryCount, job.ExecutionToken, decision.retryAfter.Milliseconds()).Scan(&finishedAt, &nextAttemptAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("execution ownership lost for job %s attempt %d", job.ID, job.RetryCount)
	}
	if err != nil {
		return err
	}
	historyStatus := status
	if status == "pending" {
		historyStatus = "retry"
	}
	tag, err := tx.Exec(ctx, `UPDATE job_attempts SET status=$1,finished_at=$2,error=NULLIF($3,''),http_status=NULLIF($4,0),retryable=$5,next_attempt_at=$6
        WHERE job_id=$7 AND attempt=$8 AND execution_token=$9 AND status='running'`,
		historyStatus, finishedAt, errorMessage, decision.httpStatus, decision.retryable, nextAttemptAt, job.ID, job.RetryCount, job.ExecutionToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("execution attempt history missing or superseded")
	}
	switch status {
	case "pending":
		_, err = tx.Exec(ctx, `INSERT INTO job_outbox (job_id, attempt, topic, available_at) VALUES ($1,$2,'jobs',$3)`, job.ID, attempt, nextAttemptAt)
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
		if err = insertTerminalNotification(ctx, tx, job.ID); err != nil {
			return err
		}
	}
	observation, err := circuitbreaker.Observe(ctx, tx, job.Circuit, circuitbreaker.HTTPResult(decision.httpStatus, decision.reason))
	if err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	// Derive metrics from the committed transition, not from delivery count.
	kind, outcome := metricJobType(job.Type), "completed"
	if execErr != nil {
		outcome = "failed"
	}
	jobAttemptOutcomes.WithLabelValues(kind, outcome).Inc()
	if status == "pending" {
		jobRetriesScheduled.WithLabelValues(kind).Inc()
	} else {
		jobOutcomes.WithLabelValues(kind, status).Inc()
	}
	circuitbreaker.Log(job.Circuit, observation)
	if observation != "" {
		circuitEvents.WithLabelValues(observation).Inc()
	}
	if nextAttemptAt != nil {
		slog.Info("job.retry_scheduled", "job_id", job.ID, "attempt", job.RetryCount, "next_attempt", attempt, "status", "pending",
			"reason", decision.reason, "retryable", decision.retryable, "http_status", decision.httpStatus, "next_attempt_at", *nextAttemptAt,
			"retry_delay_ms", nextAttemptAt.Sub(finishedAt).Milliseconds(), "outbox_committed", true)
	}
	return nil
}

func insertTerminalNotification(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `INSERT INTO webhook_deliveries (job_id,callback_url,payload)
			SELECT id,callback_url,jsonb_strip_nulls(jsonb_build_object(
			  'job_id',id::text,'type',type,'status',status,'error',COALESCE(error_message,''),
			  'retry_count',retry_count::text,
			  'occurred_at',to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
			  'failed_at',CASE WHEN status='failed' THEN to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') END))
			FROM jobs WHERE id=$1 AND COALESCE(callback_url,'')<>''`, id)
	return err
}
func failDeferredJob(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `UPDATE jobs SET status='failed',next_attempt_at=NULL,deferred_reason=NULL,error_message='circuit_wait_expired',updated_at=clock_timestamp() WHERE id=$1`, id)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO job_outbox(job_id,attempt,topic,payload)
 SELECT id,retry_count,'jobs:dlq',jsonb_build_object('type',type,'payload',payload::text,'retry_count',retry_count::text,'max_retries',max_retries::text,'error',error_message,'callback_url',COALESCE(callback_url,''),'failed_at',updated_at::text) FROM jobs WHERE id=$1`, id)
	if err != nil {
		return err
	}
	return insertTerminalNotification(ctx, tx, id)
}
