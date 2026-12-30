package main

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

func seedExpiredExecution(t *testing.T, pool *pgxpool.Pool, attempt, maxRetries int) string {
	t.Helper()
	var id string
	err := pool.QueryRow(context.Background(), `INSERT INTO jobs
		(type,status,payload,retry_count,max_retries,callback_url,execution_token,worker_id,lease_expires_at,execution_deadline)
		VALUES ('noop','running','{}',$1,$2,'https://example.com/callback',gen_random_uuid(),'dead-worker',
		clock_timestamp()-interval '1 second',clock_timestamp()+interval '1 minute') RETURNING id::text`, attempt, maxRetries).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestExecutionRecoveryPersistsRetryDuringRedisOutage(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	id := seedExpiredExecution(t, pool, 0, 2)
	reaper := &executionReaper{db: pool}
	if n, err := reaper.recoverOnce(ctx); err != nil || n != 1 {
		t.Fatalf("recover: %d %v", n, err)
	}
	var status, reason string
	var attempt int
	var cleared bool
	if err := pool.QueryRow(ctx, `SELECT status,retry_count,error_message,
		execution_token IS NULL AND lease_expires_at IS NULL AND worker_id IS NULL AND execution_deadline IS NULL FROM jobs WHERE id=$1`, id).Scan(&status, &attempt, &reason, &cleared); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || attempt != 1 || reason != "execution_lease_expired" || !cleared {
		t.Fatalf("partial recovery: %s %d %s %v", status, attempt, reason, cleared)
	}
	closed := redis.NewClient(&redis.Options{Addr: client.Options().Addr})
	_ = closed.Close()
	dispatcher := &outboxDispatcher{db: pool, redis: closed}
	if n, err := dispatcher.dispatchOnce(ctx); n != 0 || err != nil {
		t.Fatalf("retry published before due: %d %v", n, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE jobs SET next_attempt_at=clock_timestamp() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE job_outbox SET available_at=clock_timestamp() WHERE job_id=$1", id); err != nil {
		t.Fatal(err)
	}
	if n, err := dispatcher.dispatchOnce(ctx); n != 1 || err == nil {
		t.Fatalf("Redis outage: %d %v", n, err)
	}
	var event string
	var unpublished bool
	if err := pool.QueryRow(ctx, "SELECT id::text,published_at IS NULL FROM job_outbox WHERE job_id=$1 AND attempt=1 AND topic='jobs'", id).Scan(&event, &unpublished); err != nil || !unpublished {
		t.Fatalf("retry obligation lost: %v %v", unpublished, err)
	}
	if n, err := reaper.recoverOnce(ctx); n != 0 || err != nil {
		t.Fatalf("pending work recovered twice: %d %v", n, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE job_outbox SET available_at=now() WHERE job_id=$1", id); err != nil {
		t.Fatal(err)
	}
	dispatcher.redis = client
	if n, err := dispatcher.dispatchOnce(ctx); n != 1 || err != nil {
		t.Fatalf("publication after Redis returns: %d %v", n, err)
	}
	messages, err := client.XRange(ctx, "jobs", "-", "+").Result()
	if err != nil || len(messages) != 1 || messages[0].Values["id"] != id || messages[0].Values["attempt"] != "1" || messages[0].Values["event_id"] != event {
		t.Fatalf("incorrect retry delivery: %v %v", messages, err)
	}
	if err := pool.QueryRow(ctx, "SELECT retry_count FROM jobs WHERE id=$1", id).Scan(&attempt); err != nil || attempt != 1 {
		t.Fatalf("publication consumed execution retries: %d %v", attempt, err)
	}
}

func TestExecutionRecoveryExhaustionCommitsDLQWithoutRedis(t *testing.T) {
	pool := integrationDB(t)
	id := seedExpiredExecution(t, pool, 2, 2)
	ctx := context.Background()
	reaper := &executionReaper{db: pool}
	if n, err := reaper.recoverOnce(ctx); err != nil || n != 1 {
		t.Fatalf("recover: %d %v", n, err)
	}
	var status, topic string
	var attempt int
	var payload []byte
	if err := pool.QueryRow(ctx, `SELECT j.status,j.retry_count,o.topic,o.payload FROM jobs j JOIN job_outbox o ON o.job_id=j.id WHERE j.id=$1`, id).Scan(&status, &attempt, &topic, &payload); err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	if status != "failed" || attempt != 2 || topic != "jobs:dlq" || fields["error"] != "execution_lease_expired" || fields["retry_count"] != "2" || fields["callback_url"] != "https://example.com/callback" {
		t.Fatalf("DLQ contract: %s %d %s %s", status, attempt, topic, payload)
	}
	if _, err := time.Parse(time.RFC3339Nano, fields["failed_at"]); err != nil {
		t.Fatal(err)
	}
	if n, err := reaper.recoverOnce(ctx); err != nil || n != 0 {
		t.Fatalf("terminal replay: %d %v", n, err)
	}
}

func TestExecutionRecoveryRollsBackWhenOutboxFails(t *testing.T) {
	pool := integrationDB(t)
	id := seedExpiredExecution(t, pool, 0, 1)
	ctx := context.Background()
	var token string
	if err := pool.QueryRow(ctx, "SELECT execution_token::text FROM jobs WHERE id=$1", id).Scan(&token); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE job_outbox ADD CONSTRAINT reject_test_events CHECK (attempt<0)"); err != nil {
		t.Fatal(err)
	}
	if n, err := (&executionReaper{db: pool}).recoverOnce(ctx); n != 0 || err == nil {
		t.Fatalf("expected rollback: %d %v", n, err)
	}
	var unchanged bool
	if err := pool.QueryRow(ctx, `SELECT status='running' AND retry_count=0 AND execution_token=$2
		AND lease_expires_at IS NOT NULL FROM jobs WHERE id=$1`, id, token).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("partial state update: %v %v", unchanged, err)
	}
	var events int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM job_outbox").Scan(&events); err != nil || events != 0 {
		t.Fatalf("partial event: %d %v", events, err)
	}
}

func TestConcurrentExecutionRecoverySkipsHealthyLegacyAndLockedJobs(t *testing.T) {
	pool := integrationDB(t)
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		seedExpiredExecution(t, pool, 0, 1)
	}
	healthy := seedExpiredExecution(t, pool, 0, 1)
	if _, err := pool.Exec(ctx, "UPDATE jobs SET lease_expires_at=clock_timestamp()+interval '1 minute' WHERE id=$1", healthy); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO jobs (type,status) VALUES ('noop','running'),('noop','pending'),('noop','cancelled'),('noop','completed')"); err != nil {
		t.Fatal(err)
	}
	locked := seedExpiredExecution(t, pool, 0, 1)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT id FROM jobs WHERE id=$1 FOR UPDATE", locked); err != nil {
		t.Fatal(err)
	}
	reaper := &executionReaper{db: pool, config: executionRecoveryConfig{Batch: 4}}
	var counts [2]int
	var errs [2]error
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range counts {
		wg.Add(1)
		go func(i int) { defer wg.Done(); <-start; counts[i], errs[i] = reaper.recoverOnce(ctx) }(i)
	}
	close(start)
	wg.Wait()
	for i := range counts {
		if errs[i] != nil || counts[i] != 4 {
			t.Fatalf("batch %d: %d %v", i, counts[i], errs[i])
		}
	}
	if n, err := reaper.recoverOnce(ctx); n != 0 || err != nil {
		t.Fatalf("ineligible row selected: %d %v", n, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := reaper.recoverOnce(ctx); n != 1 || err != nil {
		t.Fatalf("unlocked expired lease not recovered: %d %v", n, err)
	}
	var events, uniqueJobs int
	if err := pool.QueryRow(ctx, "SELECT count(*),count(DISTINCT job_id) FROM job_outbox").Scan(&events, &uniqueJobs); err != nil || events != 9 || uniqueJobs != 9 {
		t.Fatalf("duplicate recovery: %d %d %v", events, uniqueJobs, err)
	}
}

func TestExecutionRecoveryAndCompletionHaveOneDurableOutcome(t *testing.T) {
	pool := integrationDB(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reaper := &executionReaper{db: pool}
	for i := 0; i < 12; i++ {
		id := seedExpiredExecution(t, pool, 0, 1)
		if i%2 == 0 {
			if _, err := pool.Exec(ctx, "UPDATE jobs SET lease_expires_at=clock_timestamp()+interval '2 milliseconds' WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
		}
		var token string
		if err := pool.QueryRow(ctx, "SELECT execution_token::text FROM jobs WHERE id=$1", id).Scan(&token); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var completed bool
		var completionErr, recoveryErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			// Exercise the worker's lock-then-check completion protocol against
			// the actual API reaper. Worker-module tests verify finishJob itself.
			tx, err := pool.Begin(ctx)
			if err != nil {
				completionErr = err
				return
			}
			defer tx.Rollback(ctx)
			if _, err = tx.Exec(ctx, "SELECT id FROM jobs WHERE id=$1 FOR UPDATE", id); err != nil {
				completionErr = err
				return
			}
			tag, err := tx.Exec(ctx, `UPDATE jobs SET status='completed',execution_token=NULL,worker_id=NULL,lease_expires_at=NULL,execution_deadline=NULL
				WHERE id=$1 AND status='running' AND retry_count=0 AND execution_token=$2 AND lease_expires_at>clock_timestamp()`, id, token)
			if err != nil {
				completionErr = err
				return
			}
			completed = tag.RowsAffected() == 1
			completionErr = tx.Commit(ctx)
		}()
		go func() { defer wg.Done(); <-start; _, recoveryErr = reaper.recoverOnce(ctx) }()
		close(start)
		wg.Wait()
		if completionErr != nil || recoveryErr != nil {
			t.Fatalf("race failed: %v %v", completionErr, recoveryErr)
		}
		// Both may initially observe a still-live lease. A subsequent pass
		// must settle any interrupted execution once its short lease expires.
		time.Sleep(3 * time.Millisecond)
		if _, err := reaper.recoverOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var status string
		var events, attempt int
		if err := pool.QueryRow(ctx, `SELECT status,retry_count,(SELECT count(*) FROM job_outbox WHERE job_id=$1) FROM jobs WHERE id=$1`, id).Scan(&status, &attempt, &events); err != nil {
			t.Fatal(err)
		}
		if completed {
			if status != "completed" || attempt != 0 || events != 0 {
				t.Fatalf("completed job retried: %s %d %d", status, attempt, events)
			}
		} else if status != "pending" || attempt != 1 || events != 1 {
			t.Fatalf("expired job not recovered atomically: %s %d %d", status, attempt, events)
		}
	}
}

func TestExecutionRecoveryConfig(t *testing.T) {
	for _, key := range []string{"EXECUTION_RECOVERY_INTERVAL_SECONDS", "EXECUTION_RECOVERY_BATCH_SIZE"} {
		t.Setenv(key, "")
	}
	c, err := loadExecutionRecoveryConfig()
	if err != nil || c.Interval != 5*time.Second || c.Batch != 32 {
		t.Fatalf("defaults: %v %v", c, err)
	}
	for _, key := range []string{"EXECUTION_RECOVERY_INTERVAL_SECONDS", "EXECUTION_RECOVERY_BATCH_SIZE"} {
		for _, value := range []string{"0", "-1", "oops", "999999"} {
			t.Run(key+value, func(t *testing.T) {
				t.Setenv(key, value)
				if _, err := loadExecutionRecoveryConfig(); err == nil {
					t.Fatal("invalid config accepted")
				}
			})
		}
	}
}
