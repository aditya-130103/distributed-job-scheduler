package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

func useTestDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	previous := db
	previousRoots := signingRoots
	signingRoots = testSigningRoots(t)
	t.Cleanup(func() { signingRoots = previousRoots })
	db = integrationDB(t)
	t.Cleanup(func() { db = previous })
	return db
}

func submitTestJob(t *testing.T) (int, Job) {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/jobs", strings.NewReader(`{"type":"noop"}`))
	response := httptest.NewRecorder()
	createJobHandler(response, fixtureRequest(request))
	var job Job
	if response.Code == http.StatusCreated {
		if err := json.Unmarshal(response.Body.Bytes(), &job); err != nil {
			t.Fatal(err)
		}
	}
	return response.Code, job
}

func TestAcceptDuringRedisOutageThenDispatch(t *testing.T) {
	pool := useTestDB(t)
	client := integrationRedis(t)
	unavailable := redis.NewClient(&redis.Options{Addr: client.Options().Addr})
	_ = unavailable.Close() // deterministic failure without disrupting another test's server
	previous := redisClient
	redisClient = unavailable
	t.Cleanup(func() { redisClient = previous })
	code, job := submitTestJob(t)
	if code != http.StatusCreated {
		t.Fatalf("submission returned %d", code)
	}
	ctx := context.Background()
	failedDispatcher := &outboxDispatcher{db: pool, redis: unavailable}
	if count, err := failedDispatcher.dispatchOnce(ctx); count != 1 || err == nil {
		t.Fatalf("failed dispatch: count=%d error=%v", count, err)
	}
	var published bool
	var attempts int
	var recordedError, released bool
	if err := pool.QueryRow(ctx, `SELECT published_at IS NOT NULL, publish_attempts,
        last_error IS NOT NULL, claim_token IS NULL FROM job_outbox WHERE job_id=$1`, job.ID).Scan(&published, &attempts, &recordedError, &released); err != nil {
		t.Fatal(err)
	}
	if published || attempts != 1 || !recordedError || !released {
		t.Fatalf("failed event not retryable: %v %d %v %v", published, attempts, recordedError, released)
	}
	if _, err := pool.Exec(ctx, "UPDATE job_outbox SET available_at=now()"); err != nil {
		t.Fatal(err)
	}
	recovered := &outboxDispatcher{db: pool, redis: client}
	if count, err := recovered.dispatchOnce(ctx); count != 1 || err != nil {
		t.Fatalf("recovery count=%d err=%v", count, err)
	}
	messages, err := client.XRange(ctx, "jobs", "-", "+").Result()
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].Values["id"] != job.ID || messages[0].Values["attempt"] != "0" {
		t.Fatalf("unexpected delivery: %#v", messages)
	}
	if err := pool.QueryRow(ctx, "SELECT published_at IS NOT NULL FROM job_outbox WHERE job_id=$1", job.ID).Scan(&published); err != nil || !published {
		t.Fatalf("publication not recorded: %v", err)
	}
}

func TestSubmissionRollsBackIfOutboxInsertFails(t *testing.T) {
	pool := useTestDB(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, "ALTER TABLE job_outbox ADD CONSTRAINT reject_test_events CHECK (attempt < 0)"); err != nil {
		t.Fatal(err)
	}
	code, _ := submitTestJob(t)
	if code != http.StatusInternalServerError {
		t.Fatalf("want 500, got %d", code)
	}
	for _, table := range []string{"jobs", "job_outbox"} {
		var count int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Errorf("%s retained %d rows after rollback", table, count)
		}
	}
}

func TestDispatcherReplaysAfterPublishBeforeConfirmation(t *testing.T) {
	pool := useTestDB(t)
	client := integrationRedis(t)
	if code, _ := submitTestJob(t); code != 201 {
		t.Fatal(code)
	}
	ctx := context.Background()
	first := &outboxDispatcher{db: pool, redis: client}
	events, err := first.claimEvents(ctx)
	if err != nil || len(events) != 1 {
		t.Fatalf("claim: %v %v", events, err)
	}
	if _, err := first.publish(ctx, events[0]); err != nil {
		t.Fatal(err)
	}
	// Simulate death after Redis accepts the event but before SQL confirmation.
	if _, err := pool.Exec(ctx, "UPDATE job_outbox SET claim_until=now()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	restarted := &outboxDispatcher{db: pool, redis: client}
	if count, err := restarted.dispatchOnce(ctx); count != 1 || err != nil {
		t.Fatalf("restart: %d %v", count, err)
	}
	messages, err := client.XRange(ctx, "jobs", "-", "+").Result()
	if err != nil || len(messages) != 2 {
		t.Fatalf("want replay: %v %v", messages, err)
	}
	for _, message := range messages {
		if message.Values["event_id"] != events[0].ID || message.Values["attempt"] != "0" {
			t.Errorf("replay lost identity: %#v", message.Values)
		}
	}
}

func TestConcurrentDispatchClaimsAndStaleOwner(t *testing.T) {
	pool := useTestDB(t)
	for i := 0; i < 32; i++ {
		if code, _ := submitTestJob(t); code != 201 {
			t.Fatal(code)
		}
	}
	ctx := context.Background()
	dispatcher := &outboxDispatcher{db: pool}
	var groups [2][]outboxEvent
	var errs [2]error
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i := range groups {
		workers.Add(1)
		go func(i int) { defer workers.Done(); <-start; groups[i], errs[i] = dispatcher.claimEvents(ctx) }(i)
	}
	close(start)
	workers.Wait()
	seen := map[string]bool{}
	for i, events := range groups {
		if errs[i] != nil || len(events) != 16 {
			t.Fatalf("claim %d: %d %v", i, len(events), errs[i])
		}
		for _, event := range events {
			if seen[event.ID] {
				t.Fatal("dispatchers claimed the same event")
			}
			seen[event.ID] = true
		}
	}
	old := groups[0][0]
	if _, err := pool.Exec(ctx, "UPDATE job_outbox SET claim_until=now()-interval '1 second' WHERE id=$1", old.ID); err != nil {
		t.Fatal(err)
	}
	next, err := dispatcher.claimEvents(ctx)
	if err != nil || len(next) != 1 {
		t.Fatalf("reclaim: %v %v", next, err)
	}
	if err := dispatcher.finishPublication(ctx, old, "1-0", nil); err != nil {
		t.Fatal(err)
	}
	var token string
	var published bool
	if err := pool.QueryRow(ctx, "SELECT claim_token::text,published_at IS NOT NULL FROM job_outbox WHERE id=$1", old.ID).Scan(&token, &published); err != nil {
		t.Fatal(err)
	}
	if token != next[0].ClaimToken || published {
		t.Fatal("stale owner changed the replacement claim")
	}
}

func TestFailureEventPreservesNotifierContract(t *testing.T) {
	pool := useTestDB(t)
	client := integrationRedis(t)
	code, job := submitTestJob(t)
	if code != 201 {
		t.Fatal(code)
	}
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `UPDATE job_outbox SET topic='jobs:dlq', payload=$1 WHERE job_id=$2`,
		`{"type":"http_call","callback_url":"https://example.com/callback","error":"failed","retry_count":"0","failed_at":"2026-12-29T00:00:00Z"}`, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := (&outboxDispatcher{db: pool, redis: client}).dispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	messages, err := client.XRange(ctx, "jobs:dlq", "-", "+").Result()
	if err != nil || len(messages) != 1 {
		t.Fatalf("DLQ: %v %v", messages, err)
	}
	fields := messages[0].Values
	if fields["id"] != job.ID || fields["callback_url"] != "https://example.com/callback" || fields["retry_count"] != "0" {
		t.Fatalf("notifier contract lost: %#v", fields)
	}
}

func TestMutationGuards(t *testing.T) {
	pool := useTestDB(t)
	code, job := submitTestJob(t)
	if code != 201 {
		t.Fatal(code)
	}
	call := func(method, path, body string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.SetPathValue("id", job.ID)
		response := httptest.NewRecorder()
		handler(response, fixtureRequest(req))
		return response
	}
	response := call(http.MethodPut, "/jobs/"+job.ID, `{"payload":{"changed":true},"max_retries":0}`, updateJobHandler)
	if response.Code != 200 {
		t.Fatalf("edit: %d %s", response.Code, response.Body.String())
	}
	response = call(http.MethodPut, "/jobs/"+job.ID, `{"status":"completed"}`, updateJobHandler)
	if response.Code != 400 {
		t.Fatal("status must not be publicly editable")
	}
	if _, err := pool.Exec(context.Background(), "UPDATE jobs SET status='running',execution_token=gen_random_uuid() WHERE id=$1", job.ID); err != nil {
		t.Fatal(err)
	}
	for _, handler := range []http.HandlerFunc{updateJobHandler, cancelJobHandler} {
		if response := call(http.MethodPost, "/jobs/"+job.ID, `{}`, handler); response.Code != 409 {
			t.Fatalf("running mutation returned %d", response.Code)
		}
	}
	missing := httptest.NewRequest(http.MethodPost, "/jobs/missing/cancel", nil)
	missing.SetPathValue("id", uuid.NewString())
	rec := httptest.NewRecorder()
	cancelJobHandler(rec, fixtureRequest(missing))
	if rec.Code != 404 {
		t.Fatalf("missing job: %d", rec.Code)
	}
}

func TestPublicationBackoffIsBounded(t *testing.T) {
	for _, attempt := range []int{0, 1, 2, 1000} {
		t.Run(fmt.Sprint(attempt), func(t *testing.T) {
			delay := publicationBackoff(attempt)
			if delay < 500*time.Millisecond || delay > time.Minute {
				t.Fatalf("unbounded backoff %s", delay)
			}
		})
	}
}

func fixtureRequest(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{TeamID: "10000000-0000-0000-0000-000000000001", ApplicationID: "20000000-0000-0000-0000-000000000001"}))
}
