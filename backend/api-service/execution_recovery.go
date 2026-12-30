package main

import (
	"context"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

type executionRecoveryConfig struct {
	Interval time.Duration
	Batch    int
}

func loadExecutionRecoveryConfig() (executionRecoveryConfig, error) {
	c := executionRecoveryConfig{Interval: 5 * time.Second, Batch: 32}
	for _, setting := range []struct {
		name     string
		min, max int
		set      func(int)
	}{
		{"EXECUTION_RECOVERY_INTERVAL_SECONDS", 1, 300, func(n int) { c.Interval = time.Duration(n) * time.Second }},
		{"EXECUTION_RECOVERY_BATCH_SIZE", 1, 256, func(n int) { c.Batch = n }},
	} {
		if value := os.Getenv(setting.name); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < setting.min || n > setting.max {
				return c, fmt.Errorf("%s must be between %d and %d", setting.name, setting.min, setting.max)
			}
			setting.set(n)
		}
	}
	return c, nil
}

type executionReaper struct {
	db     *pgxpool.Pool
	config executionRecoveryConfig
}

func (r *executionReaper) settings() executionRecoveryConfig {
	c := r.config
	if c.Interval <= 0 {
		c.Interval = 5 * time.Second
	}
	if c.Batch <= 0 {
		c.Batch = 32
	}
	return c
}

// One atomic SQL statement: lock expired executions, revoke ownership, and
// persist the next publication obligation. No Redis call or network side effect
// occurs while locks are held. Any outbox insert failure rolls back the batch.
func (r *executionReaper) recoverOnce(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	rows, err := r.db.Query(ctx, `
		WITH expired AS MATERIALIZED (
			SELECT id,execution_token,worker_id,retry_count FROM jobs
			WHERE status='running' AND lease_expires_at<=statement_timestamp()
			ORDER BY lease_expires_at,id LIMIT $1 FOR UPDATE SKIP LOCKED
		), recovered AS (
			UPDATE jobs j SET
			  status=CASE WHEN j.retry_count<j.max_retries THEN 'pending' ELSE 'failed' END,
			  retry_count=CASE WHEN j.retry_count<j.max_retries THEN j.retry_count+1 ELSE j.retry_count END,
			  next_attempt_at=CASE WHEN j.retry_count<j.max_retries THEN LEAST(clock_timestamp()+(job_retry_delay_ms(j.retry_count+1,0) * interval '1 millisecond'),j.circuit_wait_started_at+interval '1 hour') ELSE NULL END,
			  error_message='execution_lease_expired',updated_at=clock_timestamp(),
			  execution_token=NULL,worker_id=NULL,lease_expires_at=NULL,execution_deadline=NULL
			FROM expired e WHERE j.id=e.id AND j.status='running'
			  AND j.execution_token=e.execution_token AND j.lease_expires_at<=clock_timestamp()
			RETURNING j.*,e.execution_token AS expired_token,e.worker_id AS expired_worker,e.retry_count AS expired_attempt
		), history AS (
			INSERT INTO job_attempts(job_id,attempt,execution_token,worker_id,status,started_at,finished_at,error,retryable,next_attempt_at)
			SELECT id,expired_attempt,expired_token,expired_worker,
			  CASE WHEN status='pending' THEN 'retry' ELSE 'failed' END,NULL,updated_at,error_message,true,next_attempt_at
			FROM recovered
			ON CONFLICT(job_id,attempt) DO UPDATE SET status=excluded.status,finished_at=excluded.finished_at,
			  error=excluded.error,retryable=true,next_attempt_at=excluded.next_attempt_at
			RETURNING job_id
		), events AS (
			INSERT INTO job_outbox (job_id,attempt,topic,payload,available_at)
			SELECT id,retry_count,CASE WHEN status='pending' THEN 'jobs' ELSE 'jobs:dlq' END,
			  CASE WHEN status='pending' THEN '{}'::jsonb ELSE jsonb_build_object(
			    'type',type,'payload',payload::text,'retry_count',retry_count::text,
			    'max_retries',max_retries::text,'error',error_message,
			    'callback_url',COALESCE(callback_url,''),'failed_at',
			    to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"')) END,COALESCE(next_attempt_at,updated_at)
			FROM recovered
			RETURNING id,job_id
		), notifications AS (
			INSERT INTO webhook_deliveries (job_id,callback_url,payload)
			SELECT id,callback_url,jsonb_build_object(
			  'job_id',id::text,'type',type,'status',status,'error',COALESCE(error_message,''),
			  'retry_count',retry_count::text,
			  'occurred_at',to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
			  'failed_at',to_char(updated_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))
			FROM recovered WHERE status='failed' AND COALESCE(callback_url,'')<>''
			RETURNING id
		)
		SELECT r.id::text,r.status,r.retry_count,r.expired_token::text,r.expired_worker,e.id::text,r.next_attempt_at,r.type
		FROM recovered r JOIN events e ON e.job_id=r.id JOIN history h ON h.job_id=r.id`, r.settings().Batch)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	// Consume the complete result before announcing committed recovery.
	type result struct {
		id, status, token, worker, event string
		attempt                          int
		nextAttemptAt                    *time.Time
		kind                             string
	}
	var recovered []result
	for rows.Next() {
		var x result
		if err := rows.Scan(&x.id, &x.status, &x.attempt, &x.token, &x.worker, &x.event, &x.nextAttemptAt, &x.kind); err != nil {
			return 0, err
		}
		recovered = append(recovered, x)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, x := range recovered {
		executionRecoveries.WithLabelValues(x.status).Inc()
		kind := metricJobType(x.kind)
		jobAttemptOutcomes.WithLabelValues(kind, "interrupted").Inc()
		if x.status == "pending" {
			jobRetriesScheduled.WithLabelValues(kind).Inc()
		} else {
			jobOutcomes.WithLabelValues(kind, x.status).Inc()
		}
		slog.Warn("execution.recovered", "job_id", x.id, "status", x.status, "attempt", x.attempt,
			"expired_execution_token", x.token, "expired_worker_id", x.worker, "event_id", x.event, "reason", "execution_lease_expired", "next_attempt_at", x.nextAttemptAt, "outbox_committed", true)
	}
	return len(recovered), nil
}

func (r *executionReaper) run(ctx context.Context) {
	interval := r.settings().Interval
	for ctx.Err() == nil {
		if _, err := r.recoverOnce(ctx); err != nil && ctx.Err() == nil {
			slog.Error("execution.recovery_failed", "error", logError(err))
		}
		timer := time.NewTimer(interval + time.Duration(rand.Int64N(int64(interval/5)+1)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
