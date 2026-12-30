package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

func seedJob(t *testing.T, pool *pgxpool.Pool, status string, attempt, maxRetries int) string {
	t.Helper()
	var id string
	err := pool.QueryRow(context.Background(), `INSERT INTO jobs
        (type,status,payload,retry_count,max_retries,callback_url)
        VALUES ('noop',$1,'{"source":"database"}',$2,$3,'https://example.com/callback') RETURNING id::text`,
		status, attempt, maxRetries).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func deliveries(t *testing.T, client *redis.Client, id string, attempt, count int) []redis.XMessage {
	t.Helper()
	ctx := context.Background()
	if err := client.XGroupCreateMkStream(ctx, "jobs", "workers", "0").Err(); err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
		t.Fatal(err)
	}
	for i := 0; i < count; i++ {
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: "jobs", Values: map[string]any{"id": id, "attempt": attempt, "schema_version": "1"}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	streams, err := client.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "workers", Consumer: "test-worker", Streams: []string{"jobs", ">"}, Count: int64(count)}).Result()
	if err != nil || len(streams) != 1 || len(streams[0].Messages) != count {
		t.Fatalf("deliveries: %v %v", streams, err)
	}
	return streams[0].Messages
}

func assertPending(t *testing.T, client *redis.Client, want int64) {
	t.Helper()
	pending, err := client.XPending(context.Background(), "jobs", "workers").Result()
	if err != nil {
		t.Fatal(err)
	}
	if pending.Count != want {
		t.Fatalf("pending deliveries=%d, want %d", pending.Count, want)
	}
}

func TestConcurrentDuplicateDeliveryExecutesOnce(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	before := jobMetricSnapshot(t, "noop")
	defer func() { assertJobMetricDelta(t, "noop", before, jobMetricCounts{completedAttempts: 1, completed: 1}) }()
	id := seedJob(t, pool, "pending", 0, 1)
	messages := deliveries(t, client, id, 0, 2)
	var calls atomic.Int32
	started, release := make(chan struct{}, 2), make(chan struct{})
	runner := &jobRunner{db: pool, redis: client, execute: func(ctx context.Context, job Job) error {
		calls.Add(1)
		started <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	errs := make(chan error, 2)
	for _, message := range messages {
		workers.Add(1)
		go func(message redis.XMessage) { defer workers.Done(); errs <- runner.processMessage(ctx, message) }(message)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("execution never started")
	}
	close(release)
	workers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("executions=%d", calls.Load())
	}
	var status string
	if err := pool.QueryRow(ctx, "SELECT status FROM jobs WHERE id=$1", id).Scan(&status); err != nil || status != "completed" {
		t.Fatalf("state=%s err=%v", status, err)
	}
	assertPending(t, client, 0)
}

func TestCancelledTerminalAndStaleAttemptsDoNotExecute(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	runner := &jobRunner{db: pool, redis: client, execute: func(context.Context, Job) error { return errors.New("must not execute") }}
	var calls int
	runner.execute = func(context.Context, Job) error { calls++; return nil }
	for _, tc := range []struct {
		status                          string
		storedAttempt, deliveredAttempt int
	}{
		{"cancelled", 0, 0}, {"completed", 0, 0}, {"failed", 0, 0}, {"running", 0, 0}, {"pending", 1, 0},
	} {
		id := seedJob(t, pool, tc.status, tc.storedAttempt, 3)
		message := deliveries(t, client, id, tc.deliveredAttempt, 1)[0]
		if err := runner.processMessage(context.Background(), message); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 0 {
		t.Fatalf("executed %d ineligible deliveries", calls)
	}
	assertPending(t, client, 0)
}

func TestRetryAndFailurePublishDurableEvents(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	before := jobMetricSnapshot(t, "noop")
	defer func() {
		assertJobMetricDelta(t, "noop", before, jobMetricCounts{failedAttempts: 2, retries: 1, failed: 1})
	}()
	id := seedJob(t, pool, "pending", 0, 1)
	calls := 0
	runner := &jobRunner{db: pool, redis: client, execute: func(context.Context, Job) error { calls++; return errors.New("endpoint unavailable") }}
	ctx := context.Background()
	first := deliveries(t, client, id, 0, 1)[0]
	if err := runner.processMessage(ctx, first); err != nil {
		t.Fatal(err)
	}
	var status string
	var attempt int
	if err := pool.QueryRow(ctx, "SELECT status,retry_count FROM jobs WHERE id=$1", id).Scan(&status, &attempt); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || attempt != 1 {
		t.Fatalf("retry state=%s attempt=%d", status, attempt)
	}
	var ready int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM job_outbox WHERE job_id=$1 AND attempt=1 AND topic='jobs' AND published_at IS NULL", id).Scan(&ready); err != nil || ready != 1 {
		t.Fatalf("retry event: %d %v", ready, err)
	}
	stale := deliveries(t, client, id, 0, 1)[0]
	if err := runner.processMessage(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatal("old attempt executed again")
	}
	// Advance this fixture's durable due time; normal publication waits for it.
	if _, err := pool.Exec(ctx, "UPDATE jobs SET next_attempt_at=clock_timestamp() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	retry := deliveries(t, client, id, 1, 1)[0]
	if err := runner.processMessage(ctx, retry); err != nil {
		t.Fatal(err)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, "SELECT payload FROM job_outbox WHERE job_id=$1 AND topic='jobs:dlq' AND attempt=1", id).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var fields map[string]string
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["callback_url"] != "https://example.com/callback" || fields["retry_count"] != "1" {
		t.Fatalf("bad failure event: %s", payload)
	}
	if err := pool.QueryRow(ctx, "SELECT status FROM jobs WHERE id=$1", id).Scan(&status); err != nil || status != "failed" {
		t.Fatalf("terminal state: %s %v", status, err)
	}
	assertPending(t, client, 0)
}

func TestFailedOutcomeTransactionIsNotAcknowledged(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	before := jobMetricSnapshot(t, "noop")
	defer func() { assertJobMetricDelta(t, "noop", before, jobMetricCounts{}) }()
	id := seedJob(t, pool, "pending", 0, 1)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "ALTER TABLE job_outbox ADD CONSTRAINT reject_events CHECK (attempt < 0)"); err != nil {
		t.Fatal(err)
	}
	runner := &jobRunner{db: pool, redis: client, execute: func(context.Context, Job) error { return errors.New("retry me") }}
	if err := runner.processMessage(ctx, deliveries(t, client, id, 0, 1)[0]); err == nil {
		t.Fatal("outcome must fail when retry event cannot commit")
	}
	var status string
	var attempt int
	if err := pool.QueryRow(ctx, "SELECT status,retry_count FROM jobs WHERE id=$1", id).Scan(&status, &attempt); err != nil {
		t.Fatal(err)
	}
	if status != "running" || attempt != 0 {
		t.Fatalf("partial transaction: %s %d", status, attempt)
	}
	assertPending(t, client, 1)
}

func TestStaleExecutionOwnerCannotFinish(t *testing.T) {
	pool := integrationDB(t)
	before := jobMetricSnapshot(t, "noop")
	defer func() { assertJobMetricDelta(t, "noop", before, jobMetricCounts{}) }()
	id := seedJob(t, pool, "pending", 0, 1)
	runner := &jobRunner{db: pool}
	ctx := context.Background()
	job, err := runner.claimJob(ctx, id, 0)
	if err != nil || job == nil {
		t.Fatalf("claim: %v %v", job, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE jobs SET execution_token=gen_random_uuid() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := runner.finishJob(ctx, *job, nil); err == nil {
		t.Fatal("stale execution token accepted")
	}
	var status string
	if err := pool.QueryRow(ctx, "SELECT status FROM jobs WHERE id=$1", id).Scan(&status); err != nil || status != "running" {
		t.Fatalf("stale writer changed state: %s %v", status, err)
	}
}

func TestLegacySnapshotUsesCurrentDatabasePayload(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	id := seedJob(t, pool, "pending", 0, 0)
	message := deliveries(t, client, id, 0, 1)[0]
	delete(message.Values, "attempt")
	delete(message.Values, "schema_version")
	message.Values["retry_count"] = "0"
	message.Values["payload"] = `{"source":"stale stream"}`
	runner := &jobRunner{db: pool, redis: client, execute: func(_ context.Context, job Job) error {
		var payload map[string]string
		if err := json.Unmarshal(job.Payload, &payload); err != nil {
			return err
		}
		if payload["source"] != "database" {
			return fmt.Errorf("executed stale payload: %s", job.Payload)
		}
		return nil
	}}
	if err := runner.processMessage(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := pool.QueryRow(context.Background(), "SELECT status FROM jobs WHERE id=$1", id).Scan(&status); err != nil || status != "completed" {
		t.Fatalf("database payload not used: %s %v", status, err)
	}
}

func TestDatabaseFailureLeavesDeliveryPending(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	id := seedJob(t, pool, "pending", 0, 0)
	message := deliveries(t, client, id, 0, 1)[0]
	pool.Close()
	runner := &jobRunner{db: pool, redis: client, execute: func(context.Context, Job) error { t.Error("executed without a database claim"); return nil }}
	if err := runner.processMessage(context.Background(), message); err == nil {
		t.Fatal("closed database should fail")
	}
	assertPending(t, client, 1)
}

func TestCancelAndClaimHaveOneWinner(t *testing.T) {
	pool := integrationDB(t)
	runner := &jobRunner{db: pool}
	// Exercise the database arbitration used by the API's conditional cancel
	// and the actual worker claim, repeatedly on separate jobs.
	for i := 0; i < 20; i++ {
		id := seedJob(t, pool, "pending", 0, 0)
		start := make(chan struct{})
		var claimed, cancelled bool
		var claimErr, cancelErr error
		var workers sync.WaitGroup
		workers.Add(2)
		go func() {
			defer workers.Done()
			<-start
			var job *Job
			job, claimErr = runner.claimJob(context.Background(), id, 0)
			claimed = job != nil
		}()
		go func() {
			defer workers.Done()
			<-start
			tag, err := pool.Exec(context.Background(), "UPDATE jobs SET status='cancelled' WHERE id=$1 AND status='pending'", id)
			cancelErr = err
			cancelled = tag.RowsAffected() == 1
		}()
		close(start)
		workers.Wait()
		if claimErr != nil || cancelErr != nil || claimed == cancelled {
			t.Fatalf("race: claimed=%v cancelled=%v errors=%v/%v", claimed, cancelled, claimErr, cancelErr)
		}
	}
}

func TestExecutionHTTPFailureAndTimeout(t *testing.T) {
	for _, code := range []int{http.StatusOK, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
			defer server.Close()
			payload, _ := json.Marshal(map[string]string{"url": server.URL})
			err := executorForURL(t, server.URL).execute(context.Background(), Job{Type: "http_call", Payload: payload, TimeoutSeconds: 1})
			if (err != nil) != (code >= 400) {
				t.Fatalf("HTTP %d: %v", code, err)
			}
		})
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	payload, _ := json.Marshal(map[string]string{"url": server.URL})
	if err := executorForURL(t, server.URL).execute(context.Background(), Job{Type: "http_call", Payload: payload, TimeoutSeconds: 1}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline not enforced: %v", err)
	}
}

func TestMalformedDeliveryIsRejected(t *testing.T) {
	for _, values := range []map[string]interface{}{
		{}, {"id": "job", "attempt": "-1"}, {"id": "job", "attempt": "bad"}, {"id": "job"},
		{"id": "job", "attempt": "0", "schema_version": "2"},
	} {
		if _, _, err := parseDelivery(values); err == nil {
			t.Errorf("accepted malformed delivery: %#v", values)
		}
	}
}

func TestWorkerSlotsAreBoundedAndDrain(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	previousDB, previousRedis := db, redisClient
	db, redisClient = pool, client
	t.Cleanup(func() { db, redisClient = previousDB, previousRedis })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
			w.WriteHeader(200)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	payload, _ := json.Marshal(map[string]string{"url": server.URL})
	if err := client.XGroupCreateMkStream(ctx, "jobs", "workers", "0").Err(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		id := seedJob(t, pool, "pending", 0, 0)
		if _, err := pool.Exec(ctx, "UPDATE jobs SET type='http_call',payload=$1 WHERE id=$2", payload, id); err != nil {
			t.Fatal(err)
		}
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: "jobs", Values: map[string]any{"id": id, "attempt": 0}}).Err(); err != nil {
			t.Fatal(err)
		}
	}
	fetchCtx, stopFetch := context.WithCancel(ctx)
	defer stopFetch()
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumeJobs(fetchCtx, ctx, "bounded-worker", 2, leaseConfig{}, executorForURL(t, server.URL).execute)
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("worker slots did not start")
		}
	}
	var running int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM jobs WHERE status='running'").Scan(&running); err != nil || running != 2 {
		t.Fatalf("active work: %d %v", running, err)
	}
	assertPending(t, client, 2)
	stopFetch()
	close(release)
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("worker failed to drain")
	}
	var completed, pending int
	if err := pool.QueryRow(ctx, "SELECT count(*) FILTER (WHERE status='completed'),count(*) FILTER (WHERE status='pending') FROM jobs").Scan(&completed, &pending); err != nil {
		t.Fatal(err)
	}
	if completed != 2 || pending != 2 {
		t.Fatalf("drain executed unread work or lost active work: completed=%d pending=%d", completed, pending)
	}
	assertPending(t, client, 0)
}
