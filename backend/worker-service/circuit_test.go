package main

import (
	"context"
	"encoding/json"
	"github.com/aditya-130103/distributed-job-scheduler/backend/circuitbreaker"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func circuitJob(t *testing.T, p *pgxpool.Pool, url string) string {
	t.Helper()
	id := seedJob(t, p, "pending", 0, 0)
	payload, _ := json.Marshal(map[string]string{"url": url})
	if _, e := p.Exec(context.Background(), "UPDATE jobs SET type='http_call',payload=$2 WHERE id=$1", id, payload); e != nil {
		t.Fatal(e)
	}
	return id
}
func TestJobCircuitDefersWithoutAttemptThenRecovers(t *testing.T) {
	p := integrationDB(t)
	ctx := context.Background()
	var calls atomic.Int32
	var healthy atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if !healthy.Load() {
			w.WriteHeader(503)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	executor := executorForURL(t, srv.URL)
	r := &jobRunner{db: p, execute: executor.execute, policy: executor.policy}
	for i := 0; i < 5; i++ {
		id := circuitJob(t, p, srv.URL)
		j, e := r.claimJob(ctx, id, 0)
		if e != nil || j == nil {
			t.Fatalf("claim %v", e)
		}
		if e = r.finishJob(ctx, *j, r.execute(ctx, *j)); e != nil {
			t.Fatal(e)
		}
	}
	id := circuitJob(t, p, srv.URL)
	if j, e := r.claimJob(ctx, id, 0); e != nil || j != nil {
		t.Fatalf("open claim %v %v", j, e)
	}
	var consistent bool
	e := p.QueryRow(ctx, `SELECT j.status='pending' AND j.retry_count=0 AND j.next_attempt_at=o.available_at AND j.deferred_reason='circuit_open'
 AND o.published_at IS NULL AND o.claim_token IS NULL AND NOT EXISTS(SELECT 1 FROM job_attempts WHERE job_id=j.id)
 FROM jobs j JOIN job_outbox o ON o.job_id=j.id WHERE j.id=$1`, id).Scan(&consistent)
	if e != nil || !consistent || calls.Load() != 5 {
		t.Fatalf("deferral %v %v calls=%d", consistent, e, calls.Load())
	}
	restarted := &jobRunner{db: p, execute: executor.execute, policy: executor.policy}
	if j, e := restarted.claimJob(ctx, id, 0); j != nil || e != errAttemptNotDue {
		t.Fatalf("early %v %v", j, e)
	}
	healthy.Store(true)
	if _, e = p.Exec(ctx, `UPDATE destination_circuits SET open_until=clock_timestamp()-interval '1 second';UPDATE jobs SET next_attempt_at=clock_timestamp() WHERE status='pending'`); e != nil {
		t.Fatal(e)
	}
	j, e := restarted.claimJob(ctx, id, 0)
	if e != nil || j == nil || j.Circuit.Token == "" {
		t.Fatalf("probe %v %v", j, e)
	}
	if e = restarted.finishJob(ctx, *j, restarted.execute(ctx, *j)); e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 6 {
		t.Fatal("unexpected calls")
	}
	var closed bool
	if e = p.QueryRow(ctx, "SELECT state='closed' FROM destination_circuits WHERE origin=$1", circuitbreaker.Origin(srv.URL)).Scan(&closed); e != nil || !closed {
		t.Fatalf("close %v", e)
	}
}
func TestCircuitDeferralRollbackAndMaximumWait(t *testing.T) {
	p := integrationDB(t)
	before := jobMetricSnapshot(t, "http_call")
	ctx := context.Background()
	url := "http://receiver.invalid/task"
	origin := circuitbreaker.Origin(url)
	if _, e := p.Exec(ctx, `INSERT INTO destination_circuits(traffic,origin,state,open_until) VALUES('job',$1,'open',clock_timestamp()+interval '30 seconds')`, origin); e != nil {
		t.Fatal(e)
	}
	id := circuitJob(t, p, url)
	if _, e := p.Exec(ctx, "ALTER TABLE job_outbox ADD CONSTRAINT reject_defer CHECK(topic='jobs:dlq')"); e != nil {
		t.Fatal(e)
	}
	r := &jobRunner{db: p}
	if _, e := r.claimJob(ctx, id, 0); e == nil {
		t.Fatal("ignored deferral failure")
	}
	var intact bool
	if e := p.QueryRow(ctx, "SELECT next_attempt_at IS NULL AND circuit_wait_started_at IS NULL AND deferred_reason IS NULL FROM jobs WHERE id=$1", id).Scan(&intact); e != nil || !intact {
		t.Fatalf("partial deferral %v", e)
	}
	if _, e := p.Exec(ctx, "ALTER TABLE job_outbox DROP CONSTRAINT reject_defer"); e != nil {
		t.Fatal(e)
	}
	if _, e := r.claimJob(ctx, id, 0); e != nil {
		t.Fatal(e)
	}
	assertJobMetricDelta(t, "http_call", before, jobMetricCounts{})
	if _, e := p.Exec(ctx, `UPDATE jobs SET next_attempt_at=clock_timestamp(),circuit_wait_started_at=clock_timestamp()-interval '2 hours' WHERE id=$1`, id); e != nil {
		t.Fatal(e)
	}
	if j, e := r.claimJob(ctx, id, 0); e != nil || j != nil {
		t.Fatalf("expiration %v %v", j, e)
	}
	var expired bool
	if e := p.QueryRow(ctx, `SELECT status='failed' AND retry_count=0 AND error_message='circuit_wait_expired' AND next_attempt_at IS NULL
 AND NOT EXISTS(SELECT 1 FROM job_attempts WHERE job_id=$1)
 AND EXISTS(SELECT 1 FROM webhook_deliveries WHERE job_id=$1)
 AND EXISTS(SELECT 1 FROM job_outbox WHERE job_id=$1 AND topic='jobs:dlq') FROM jobs WHERE id=$1`, id).Scan(&expired); e != nil || !expired {
		t.Fatalf("expiration incomplete %v", e)
	}
	assertJobMetricDelta(t, "http_call", before, jobMetricCounts{failed: 1})
}
func TestCircuitOutcomeRollbackDoesNotOpen(t *testing.T) {
	p := integrationDB(t)
	ctx := context.Background()
	id := circuitJob(t, p, "http://receiver.invalid/task")
	r := &jobRunner{db: p}
	j, e := r.claimJob(ctx, id, 0)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, "ALTER TABLE destination_circuits ADD CONSTRAINT reject_observation CHECK(failures=0)"); e != nil {
		t.Fatal(e)
	}
	if e = r.finishJob(ctx, *j, httpFailure(503, "", time.Now())); e == nil {
		t.Fatal("outcome ignored circuit failure")
	}
	var running bool
	if e = p.QueryRow(ctx, "SELECT status='running' AND NOT EXISTS(SELECT 1 FROM webhook_deliveries WHERE job_id=$1) FROM jobs WHERE id=$1", id).Scan(&running); e != nil || !running {
		t.Fatalf("partial finish %v", e)
	}
}
