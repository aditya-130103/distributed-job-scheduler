package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestLeaseRenewalRejectsExpiredOrReplacedOwnership(t *testing.T) {
	for _, change := range []string{"lease_expires_at=clock_timestamp()-interval '1 second'", "execution_token=gen_random_uuid()"} {
		t.Run(change, func(t *testing.T) {
			pool := integrationDB(t)
			ctx := context.Background()
			id := seedJob(t, pool, "pending", 0, 1)
			runner := &jobRunner{db: pool, consumer: "lease-worker"}
			job, err := runner.claimJob(ctx, id, 0)
			if err != nil || job == nil {
				t.Fatalf("claim: %v %v", job, err)
			}
			if job.WorkerID != "lease-worker" || !job.LeaseUntil.After(time.Now()) {
				t.Fatal("claim omitted lease")
			}
			if _, err := pool.Exec(ctx, "UPDATE jobs SET "+change+" WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
			if _, err := runner.renewLease(ctx, *job); !errors.Is(err, errExecutionLeaseLost) {
				t.Fatalf("stale renewal: %v", err)
			}
			if err := runner.finishJob(ctx, *job, nil); err == nil {
				t.Fatal("stale completion committed")
			}
		})
	}
}

func TestLeaseValidityIsRecheckedAfterWaitingForRowLock(t *testing.T) {
	for _, operation := range []string{"renew", "finish"} {
		t.Run(operation, func(t *testing.T) {
			pool := integrationDB(t)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			runner := &jobRunner{db: pool, lease: leaseConfig{Duration: 400 * time.Millisecond}}
			job, err := runner.claimJob(ctx, seedJob(t, pool, "pending", 0, 1), 0)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, "SELECT id FROM jobs WHERE id=$1 FOR UPDATE", job.ID); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				if operation == "renew" {
					_, err := runner.renewLease(ctx, *job)
					done <- err
				} else {
					done <- runner.finishJob(ctx, *job, nil)
				}
			}()
			// Hold the row beyond expiry without modifying its version. A time
			// predicate evaluated only before lock waiting would wrongly succeed.
			time.Sleep(600 * time.Millisecond)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("expired operation succeeded after lock wait")
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestHeartbeatProtectsLongExecutionAndClearsLeaseOnCompletion(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id := seedJob(t, pool, "pending", 0, 1)
	started, release := make(chan struct{}), make(chan struct{})
	runner := &jobRunner{db: pool, redis: client, lease: leaseConfig{Duration: 600 * time.Millisecond}, execute: func(ctx context.Context, job Job) error {
		close(started)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	message := deliveries(t, client, id, 0, 1)[0]
	done := make(chan error, 1)
	go func() { done <- runner.processMessage(ctx, message) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
		}
	}()
	<-started
	time.Sleep(1400 * time.Millisecond) // More than twice the original lease.
	var healthy bool
	if err := pool.QueryRow(ctx, "SELECT status='running' AND lease_expires_at>clock_timestamp() FROM jobs WHERE id=$1", id).Scan(&healthy); err != nil || !healthy {
		t.Fatalf("active lease expired: %v %v", healthy, err)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := pool.QueryRow(ctx, `SELECT status='completed' AND execution_token IS NULL AND lease_expires_at IS NULL
		AND worker_id IS NULL AND execution_deadline IS NULL FROM jobs WHERE id=$1`, id).Scan(&healthy); err != nil || !healthy {
		t.Fatalf("completion did not release lease: %v %v", healthy, err)
	}
	assertPending(t, client, 0)
}

func TestRenewalDatabaseFailureCancelsExecutionWithoutAcknowledgement(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	id := seedJob(t, pool, "pending", 0, 1)
	started := make(chan struct{})
	runner := &jobRunner{db: pool, redis: client, lease: leaseConfig{Duration: 600 * time.Millisecond}, execute: func(ctx context.Context, job Job) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	message := deliveries(t, client, id, 0, 1)[0]
	done := make(chan error, 1)
	go func() { done <- runner.processMessage(ctx, message) }()
	<-started
	pool.Close()
	select {
	case err := <-done:
		if !errors.Is(err, errExecutionLeaseLost) {
			t.Fatalf("unexpected result: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("execution continued without confirmed lease")
	}
	assertPending(t, client, 1)
}

func TestRenewalCannotExtendPastTaskDeadlineAllowance(t *testing.T) {
	pool := integrationDB(t)
	ctx := context.Background()
	runner := &jobRunner{db: pool}
	job, err := runner.claimJob(ctx, seedJob(t, pool, "pending", 0, 1), 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE jobs SET execution_deadline=clock_timestamp()-interval '4 seconds' WHERE id=$1", job.ID); err != nil {
		t.Fatal(err)
	}
	remaining, err := runner.renewLease(ctx, *job)
	if err != nil || remaining > time.Second {
		t.Fatalf("renewed beyond task allowance: %s %v", remaining, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE jobs SET execution_deadline=clock_timestamp()-interval '6 seconds' WHERE id=$1", job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.renewLease(ctx, *job); !errors.Is(err, errExecutionLeaseLost) {
		t.Fatalf("revived timed out execution: %v", err)
	}
}

func TestHTTPExecutionRetryKeepsStableIdempotencyKey(t *testing.T) {
	keys := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys <- r.Header.Get("Idempotency-Key")
		w.WriteHeader(200)
	}))
	defer server.Close()
	payload, _ := json.Marshal(map[string]string{"url": server.URL})
	for attempt := 0; attempt < 2; attempt++ {
		if err := executorForURL(t, server.URL).execute(context.Background(), Job{ID: "logical-job", Type: "http_call", Payload: payload, TimeoutSeconds: 1, RetryCount: attempt}); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := <-keys, <-keys; a != "logical-job" || b != a {
		t.Fatalf("unstable retry keys: %s %s", a, b)
	}
}

func TestLeaseConfigAndShortTaskMargin(t *testing.T) {
	t.Setenv("WORKER_LEASE_SECONDS", "")
	c, err := loadLeaseConfig()
	if err != nil || c.Duration != 30*time.Second {
		t.Fatalf("defaults: %v %v", c, err)
	}
	for _, value := range []string{"0", "5", "301", "oops"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("WORKER_LEASE_SECONDS", value)
			if _, err := loadLeaseConfig(); err == nil {
				t.Fatal("invalid config accepted")
			}
		})
	}
	runner := &jobRunner{lease: leaseConfig{Duration: 300 * time.Second}}
	if margin := runner.leaseMargin(6 * time.Second); margin >= 6*time.Second {
		t.Fatal("long lease setting prevents short jobs from running")
	}
}
