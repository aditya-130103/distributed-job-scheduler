package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
)

func TestLeaseExhaustionCreatesNotificationAndRollsBackOnFailure(t *testing.T) {
	for _, reject := range []bool{false, true} {
		pool := integrationDB(t)
		ctx := context.Background()
		id := seedExpiredExecution(t, pool, 1, 1)
		if reject {
			if _, err := pool.Exec(ctx, "ALTER TABLE webhook_deliveries ADD CONSTRAINT reject_notification CHECK(false)"); err != nil {
				t.Fatal(err)
			}
		}
		n, err := (&executionReaper{db: pool}).recoverOnce(ctx)
		if reject {
			if err == nil || n != 0 {
				t.Fatalf("expected rollback: %d %v", n, err)
			}
			var intact bool
			if err = pool.QueryRow(ctx, "SELECT status='running' AND NOT EXISTS(SELECT 1 FROM job_outbox WHERE job_id=$1) FROM jobs WHERE id=$1", id).Scan(&intact); err != nil || !intact {
				t.Fatalf("partial recovery: %v %v", intact, err)
			}
		} else {
			if err != nil || n != 1 {
				t.Fatalf("recovery: %d %v", n, err)
			}
			var correct bool
			if err = pool.QueryRow(ctx, "SELECT payload->>'status'='failed' AND payload->>'error'='execution_lease_expired' FROM webhook_deliveries WHERE job_id=$1", id).Scan(&correct); err != nil || !correct {
				t.Fatalf("notification: %v %v", correct, err)
			}
		}
	}
	pool := integrationDB(t)
	id := seedExpiredExecution(t, pool, 0, 1)
	if _, err := (&executionReaper{db: pool}).recoverOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM webhook_deliveries WHERE job_id=$1", id).Scan(&count); err != nil || count != 0 {
		t.Fatalf("notified intermediate retry: %d %v", count, err)
	}
}

func TestNotificationReadAndConcurrentReplay(t *testing.T) {
	pool := integrationDB(t)
	previous := db
	db = pool
	defer func() { db = previous }()
	ctx := context.Background()
	id := seedExpiredExecution(t, pool, 0, 0)
	if _, err := (&executionReaper{db: pool}).recoverOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var event string
	if err := pool.QueryRow(ctx, `UPDATE webhook_deliveries SET status='exhausted',attempt_count=1,last_error='http_status_400',deferred_reason='circuit_open',circuit_wait_started_at=clock_timestamp()-interval '2 hours' WHERE job_id=$1 RETURNING id::text`, id).Scan(&event); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO webhook_attempts(delivery_id,replay_count,attempt,status,http_status) VALUES ($1,0,1,'exhausted',400)`, event); err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, handler http.HandlerFunc) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.SetPathValue("id", id)
		w := httptest.NewRecorder()
		handler(w, fixtureRequest(req))
		return w
	}
	read := call("GET", "/jobs/"+id+"/notification", getNotificationHandler)
	var body struct {
		EventID  string `json:"event_id"`
		Status   string `json:"status"`
		Attempts []any  `json:"attempts"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &body); err != nil || read.Code != 200 || body.EventID != event || body.Status != "exhausted" || len(body.Attempts) != 1 {
		t.Fatalf("read: %d %s %v", read.Code, read.Body, err)
	}
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes <- call("POST", "/jobs/"+id+"/notification/replay", replayNotificationHandler).Code
		}()
	}
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	if counts[202] != 1 || counts[409] != 1 {
		t.Fatalf("concurrent replay: %v", counts)
	}
	var correct bool
	if err := pool.QueryRow(ctx, `SELECT d.id=$2 AND d.status='pending' AND d.attempt_count=0 AND d.replay_count=1
		AND d.deferred_reason IS NULL AND d.circuit_wait_started_at IS NULL AND j.status='failed' AND (SELECT count(*) FROM webhook_attempts WHERE delivery_id=d.id)=1
		FROM webhook_deliveries d JOIN jobs j ON j.id=d.job_id WHERE j.id=$1`, id, event).Scan(&correct); err != nil || !correct {
		t.Fatalf("replay changed identity/job/history: %v %v", correct, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE webhook_deliveries SET status='delivered',delivered_at=now() WHERE job_id=$1", id); err != nil {
		t.Fatal(err)
	}
	if got := call("POST", "/jobs/"+id+"/notification/replay", replayNotificationHandler).Code; got != 409 {
		t.Fatalf("delivered replay: %d", got)
	}
	for _, handler := range []http.HandlerFunc{getNotificationHandler, replayNotificationHandler} {
		r := httptest.NewRequest("GET", "/", nil)
		r.SetPathValue("id", "bad")
		w := httptest.NewRecorder()
		handler(w, fixtureRequest(r))
		if w.Code != 400 {
			t.Fatalf("bad UUID: %d", w.Code)
		}
		r.SetPathValue("id", "00000000-0000-0000-0000-000000000000")
		w = httptest.NewRecorder()
		handler(w, fixtureRequest(r))
		if w.Code != 404 {
			t.Fatalf("missing notification: %d", w.Code)
		}
	}
}
