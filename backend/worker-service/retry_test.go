package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
)

func TestHTTPRetryClassificationAndRetryAfter(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, status := range []int{400, 401, 403, 404, 408, 409, 422, 425, 429, 500, 501, 502, 503, 504, 505, 599} {
		decision := classifyFailure(httpFailure(status, "120", now))
		want := status == 408 || status == 425 || status == 429 || (status >= 500 && status != 501 && status != 505)
		if decision.retryable != want || decision.httpStatus != status {
			t.Fatalf("status %d: %+v", status, decision)
		}
		if want && decision.retryAfter != 2*time.Minute {
			t.Fatalf("lost retry-after: %+v", decision)
		}
		if !want && decision.retryAfter != 0 {
			t.Fatal("permanent failure has delay")
		}
	}
	for _, tc := range []struct {
		raw  string
		want time.Duration
	}{
		{"", 0}, {"garbage", 0}, {"-2", 0}, {"0", 0}, {"5", 5 * time.Second}, {"999999", 15 * time.Minute},
		{now.Add(5 * time.Second).Format(http.TimeFormat), 5 * time.Second}, {now.Add(-time.Second).Format(http.TimeFormat), 0},
	} {
		if got := retryAfterDelay(tc.raw, now); got != tc.want {
			t.Fatalf("%q got %s want %s", tc.raw, got, tc.want)
		}
	}
	if classifyFailure(executionpolicy.Denied("destination_not_allowed")).retryable {
		t.Fatal("policy denial retried")
	}
	if !classifyFailure(context.DeadlineExceeded).retryable {
		t.Fatal("timeout not retried")
	}
}

func TestHTTPFailureSchedulesDurablyAndBlocksEarlyClaim(t *testing.T) {
	pool := integrationDB(t)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Retry-After", "8"); w.WriteHeader(429) }))
	defer receiver.Close()
	ctx := context.Background()
	id := seedJob(t, pool, "pending", 0, 2)
	payload, _ := json.Marshal(map[string]string{"url": receiver.URL})
	if _, err := pool.Exec(ctx, "UPDATE jobs SET type='http_call',payload=$2 WHERE id=$1", id, payload); err != nil {
		t.Fatal(err)
	}
	runner := &jobRunner{db: pool, consumer: "retry-worker"}
	job, err := runner.claimJob(ctx, id, 0)
	if err != nil || job == nil {
		t.Fatalf("claim: %v", err)
	}
	failure := executorForURL(t, receiver.URL).execute(ctx, *job)
	if err := runner.finishJob(ctx, *job, failure); err != nil {
		t.Fatal(err)
	}
	var next, available, finished time.Time
	var status, historyStatus string
	var retryCount, historyCount, httpStatus, notifications int
	var retryable bool
	err = pool.QueryRow(ctx, `SELECT j.status,j.retry_count,j.next_attempt_at,o.available_at,a.status,a.finished_at,a.http_status,a.retryable,
  (SELECT count(*) FROM job_attempts WHERE job_id=j.id),(SELECT count(*) FROM webhook_deliveries WHERE job_id=j.id)
  FROM jobs j JOIN job_outbox o ON o.job_id=j.id JOIN job_attempts a ON a.job_id=j.id WHERE j.id=$1`, id).
		Scan(&status, &retryCount, &next, &available, &historyStatus, &finished, &httpStatus, &retryable, &historyCount, &notifications)
	if err != nil || status != "pending" || retryCount != 1 || historyStatus != "retry" || httpStatus != 429 || !retryable || historyCount != 1 || notifications != 0 || !next.Equal(available) || next.Sub(finished) < 8*time.Second {
		t.Fatalf("bad durable retry: %s %d %s %d %v %v", status, retryCount, historyStatus, httpStatus, next, err)
	}
	if _, err := runner.claimJob(ctx, id, 1); !errors.Is(err, errAttemptNotDue) {
		t.Fatalf("early claim: %v", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE jobs SET next_attempt_at=clock_timestamp() WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	nextJob, err := runner.claimJob(ctx, id, 1)
	if err != nil || nextJob == nil {
		t.Fatalf("due claim: %v", err)
	}
	if err := runner.finishJob(ctx, *nextJob, nil); err != nil {
		t.Fatal(err)
	}
	var complete bool
	if err := pool.QueryRow(ctx, "SELECT status='completed' AND next_attempt_at IS NULL,(SELECT count(*) FROM job_attempts WHERE job_id=$1),(SELECT count(*) FROM webhook_deliveries WHERE job_id=$1) FROM jobs WHERE id=$1", id).Scan(&complete, &historyCount, &notifications); err != nil || !complete || historyCount != 2 || notifications != 1 {
		t.Fatalf("completion: %v %d %d %v", complete, historyCount, notifications, err)
	}
}

func TestPermanentFailureAndExhaustedBudgetHaveTerminalHistory(t *testing.T) {
	for _, tc := range []struct {
		status, budget int
		retryable      bool
	}{{400, 3, false}, {503, 0, true}} {
		pool := integrationDB(t)
		ctx := context.Background()
		runner := &jobRunner{db: pool}
		job, err := runner.claimJob(ctx, seedJob(t, pool, "pending", 0, tc.budget), 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.finishJob(ctx, *job, httpFailure(tc.status, "", time.Now())); err != nil {
			t.Fatal(err)
		}
		var status string
		var retryable bool
		var retries, retryEvents, callbacks int
		err = pool.QueryRow(ctx, `SELECT j.status,j.retry_count,a.retryable,
   (SELECT count(*) FROM job_outbox WHERE job_id=j.id AND topic='jobs'),
   (SELECT count(*) FROM webhook_deliveries WHERE job_id=j.id)
   FROM jobs j JOIN job_attempts a ON a.job_id=j.id WHERE j.id=$1`, job.ID).Scan(&status, &retries, &retryable, &retryEvents, &callbacks)
		if err != nil || status != "failed" || retries != 0 || retryable != tc.retryable || retryEvents != 0 || callbacks != 1 {
			t.Fatalf("terminal outcome: %s %d %t %d %d %v", status, retries, retryable, retryEvents, callbacks, err)
		}
	}
}

func TestAttemptHistoryFailureRollsBackClaimAndOutcome(t *testing.T) {
	pool := integrationDB(t)
	ctx := context.Background()
	runner := &jobRunner{db: pool}
	id := seedJob(t, pool, "pending", 0, 2)
	if _, err := pool.Exec(ctx, "ALTER TABLE job_attempts ADD CONSTRAINT reject_claim CHECK(attempt<0)"); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.claimJob(ctx, id, 0); err == nil {
		t.Fatal("claim ignored history failure")
	}
	var pending bool
	if err := pool.QueryRow(ctx, "SELECT status='pending' AND execution_token IS NULL FROM jobs WHERE id=$1", id).Scan(&pending); err != nil || !pending {
		t.Fatalf("partial claim: %v %v", pending, err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE job_attempts DROP CONSTRAINT reject_claim"); err != nil {
		t.Fatal(err)
	}
	job, err := runner.claimJob(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "ALTER TABLE job_attempts ADD CONSTRAINT reject_outcome CHECK(status='running')"); err != nil {
		t.Fatal(err)
	}
	if err := runner.finishJob(ctx, *job, errors.New("temporary failure")); err == nil {
		t.Fatal("outcome ignored history failure")
	}
	var running bool
	var events int
	if err := pool.QueryRow(ctx, "SELECT status='running' AND retry_count=0 AND next_attempt_at IS NULL,(SELECT count(*) FROM job_outbox WHERE job_id=$1) FROM jobs WHERE id=$1", id).Scan(&running, &events); err != nil || !running || events != 0 {
		t.Fatalf("partial outcome: %v %d %v", running, events, err)
	}
}
