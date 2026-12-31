package main

import (
	"context"
	"encoding/json"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func seedNotification(t *testing.T, pool *pgxpool.Pool, destination string, max int) string {
	t.Helper()
	var id string
	err := pool.QueryRow(context.Background(), `WITH job AS (
		INSERT INTO jobs(type,status,callback_url) VALUES ('noop','completed',$1) RETURNING id
	) INSERT INTO webhook_deliveries(job_id,callback_url,max_attempts,payload)
	  SELECT id,$1,$2,jsonb_build_object('job_id',id::text,'status','completed') FROM job RETURNING id::text`, destination, max).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func testNotifier(t *testing.T, pool *pgxpool.Pool) *notifier {
	t.Helper()
	c := notifierConfig{Concurrency: 2, Poll: 10 * time.Millisecond, Timeout: time.Second}
	// Explicitly approve only receivers seeded in this disposable test database.
	rows, err := pool.Query(context.Background(), "SELECT DISTINCT callback_url FROM webhook_deliveries")
	if err != nil {
		t.Fatal(err)
	}
	var destinations []executionpolicy.Destination
	seen := map[string]bool{}
	for rows.Next() {
		var raw string
		if err = rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		origin := u.Scheme + "://" + u.Host
		if !seen[origin] {
			seen[origin] = true
			destinations = append(destinations, executionpolicy.Destination{Origin: origin, CIDRs: []string{"127.0.0.1/32", "::1/128"}})
		}
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	policy, err := executionpolicy.New(false, destinations)
	if err != nil {
		t.Fatal(err)
	}
	client := webhookClient(c.Timeout, policy)
	t.Cleanup(client.CloseIdleConnections)
	return &notifier{roots: testSigningRoots(t), db: pool, client: client, config: c}
}

func dueNow(t *testing.T, pool *pgxpool.Pool, id string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "UPDATE webhook_deliveries SET next_attempt_at=clock_timestamp()-interval '1 second' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
}

func deliveryStatus(t *testing.T, pool *pgxpool.Pool, id string, want string, attempt int) {
	t.Helper()
	var status string
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT status,attempt_count FROM webhook_deliveries WHERE id=$1", id).Scan(&status, &count); err != nil {
		t.Fatal(err)
	}
	if status != want || count != attempt {
		t.Fatalf("status=%s attempt=%d; want %s/%d", status, count, want, attempt)
	}
}

func TestDurableRetrySurvivesNotifierRestartAndKeepsIdentity(t *testing.T) {
	pool := integrationDB(t)
	var calls atomic.Int32
	var mu sync.Mutex
	var bodies [][]byte
	var keys []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, body)
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		mu.Unlock()
		if r.Header.Get("Idempotency-Key") != r.Header.Get("X-Scheduler-Event-ID") {
			t.Error("inconsistent event headers")
		}
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(503)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	id := seedNotification(t, pool, server.URL, 3)
	n := testNotifier(t, pool)
	if worked, err := n.processOne(context.Background()); err != nil || !worked {
		t.Fatalf("send: %v %v", worked, err)
	}
	deliveryStatus(t, pool, id, "pending", 1)
	var future bool
	if err := pool.QueryRow(context.Background(), "SELECT next_attempt_at>clock_timestamp()+interval '25 seconds' FROM webhook_deliveries WHERE id=$1", id).Scan(&future); err != nil || !future {
		t.Fatalf("Retry-After not persisted: %v %v", future, err)
	}
	// Fresh sender instance must read persisted timing rather than start over.
	restarted := testNotifier(t, pool)
	if worked, err := restarted.processOne(context.Background()); err != nil || worked {
		t.Fatalf("early retry: %v %v", worked, err)
	}
	dueNow(t, pool, id)
	if _, err := restarted.processOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	deliveryStatus(t, pool, id, "delivered", 2)
	mu.Lock()
	defer mu.Unlock()
	if len(keys) != 2 || keys[0] != id || keys[1] != id || string(bodies[0]) != string(bodies[1]) {
		t.Fatalf("identity changed: %v", keys)
	}
	var payload map[string]any
	if err := json.Unmarshal(bodies[0], &payload); err != nil || payload["event_id"] != id {
		t.Fatalf("body: %s %v", bodies[0], err)
	}
}

func TestConcurrentClaimsAndExpiredOwnerFencing(t *testing.T) {
	pool := integrationDB(t)
	id := seedNotification(t, pool, "http://example.invalid", 3)
	n := testNotifier(t, pool)
	var wg sync.WaitGroup
	claims := make(chan *notification, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, _, err := n.claim(context.Background())
			if err != nil {
				t.Error(err)
			}
			if d != nil {
				claims <- d
			}
		}()
	}
	wg.Wait()
	close(claims)
	var old *notification
	count := 0
	for d := range claims {
		old = d
		count++
	}
	if count != 1 {
		t.Fatalf("owners=%d", count)
	}
	if _, err := pool.Exec(context.Background(), "UPDATE webhook_deliveries SET claim_until=clock_timestamp()-interval '1 second',next_attempt_at=clock_timestamp()-interval '1 second' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := n.finish(context.Background(), *old, webhookResult{Status: 200}); err == nil {
		t.Fatal("expired owner finalized")
	}
	if d, worked, err := n.claim(context.Background()); err != nil || d != nil || !worked {
		t.Fatalf("recovery: %v %v %v", d, worked, err)
	}
	deliveryStatus(t, pool, id, "pending", 1)
	var unknown int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM webhook_attempts WHERE delivery_id=$1 AND status='unknown'", id).Scan(&unknown); err != nil || unknown != 1 {
		t.Fatalf("lost uncertain attempt: %d %v", unknown, err)
	}
	dueNow(t, pool, id)
	fresh, _, err := n.claim(context.Background())
	if err != nil || fresh == nil || fresh.Token == old.Token || fresh.ID != old.ID {
		t.Fatalf("new claim: %v %v", fresh, err)
	}
	if err = n.finish(context.Background(), *old, webhookResult{Status: 200}); err == nil {
		t.Fatal("stale owner overwrote new claim")
	}
	if err = n.finish(context.Background(), *fresh, webhookResult{Status: 204}); err != nil {
		t.Fatal(err)
	}
	deliveryStatus(t, pool, id, "delivered", 2)
}

func TestExhaustionAndFinalizationAreDurable(t *testing.T) {
	for _, crash := range []bool{false, true} {
		t.Run(map[bool]string{false: "http_failure", true: "crash"}[crash], func(t *testing.T) {
			pool := integrationDB(t)
			n := testNotifier(t, pool)
			id := seedNotification(t, pool, "http://example.invalid", 1)
			d, _, err := n.claim(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if crash {
				if _, err = pool.Exec(context.Background(), "UPDATE webhook_deliveries SET claim_until=now()-interval '1 second',next_attempt_at=now()-interval '1 second' WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
				if _, _, err = n.claim(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else if err = n.finish(context.Background(), *d, webhookResult{Status: 503, Error: "http_status_503", Retry: true}); err != nil {
				t.Fatal(err)
			}
			deliveryStatus(t, pool, id, "exhausted", 1)
			if next, worked, err := n.claim(context.Background()); err != nil || worked || next != nil {
				t.Fatalf("exhausted delivered again: %v %v %v", next, worked, err)
			}
		})
	}
	pool := integrationDB(t)
	n := testNotifier(t, pool)
	id := seedNotification(t, pool, "http://example.invalid", 3)
	d, _, err := n.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(context.Background(), "ALTER TABLE webhook_attempts ADD CONSTRAINT reject_outcome CHECK(status='in_flight')"); err != nil {
		t.Fatal(err)
	}
	if err = n.finish(context.Background(), *d, webhookResult{Status: 204}); err == nil {
		t.Fatal("partial outcome committed")
	}
	deliveryStatus(t, pool, id, "in_flight", 1)
}

func TestNotifierBoundsConcurrencyAndCancelsOnShutdown(t *testing.T) {
	pool := integrationDB(t)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer close(release)
	for i := 0; i < 4; i++ {
		seedNotification(t, pool, server.URL, 3)
	}
	n := testNotifier(t, pool)
	n.config.Timeout = 5 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); n.run(ctx) }()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("sender did not start")
		}
	}
	var active int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM webhook_deliveries WHERE status='in_flight'").Scan(&active); err != nil || active != 2 {
		t.Fatalf("active=%d %v", active, err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("shutdown did not finish")
	}
	var untouched, retrying int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FILTER(WHERE attempt_count=0),count(*) FILTER(WHERE status='pending' AND attempt_count=1) FROM webhook_deliveries").Scan(&untouched, &retrying); err != nil || untouched != 2 || retrying != 2 {
		t.Fatalf("shutdown state: %d %d %v", untouched, retrying, err)
	}
}

func TestNotifierDrainsCommittedClaimsWithoutClaimingMore(t *testing.T) {
	pool := integrationDB(t)
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var releaseOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		select {
		case <-release:
			w.WriteHeader(http.StatusNoContent)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	defer releaseOnce.Do(func() { close(release) })
	for i := 0; i < 4; i++ {
		seedNotification(t, pool, server.URL, 3)
	}
	n := testNotifier(t, pool)
	n.config.Timeout = 5 * time.Second
	fetchCtx, stopFetch := context.WithCancel(context.Background())
	defer stopFetch()
	workCtx, stopWork := context.WithCancel(context.Background())
	defer stopWork()
	done := make(chan struct{})
	go func() { defer close(done); n.runWithDrain(fetchCtx, workCtx) }()
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("callbacks did not start")
		}
	}
	stopFetch()
	select {
	case <-done:
		t.Fatal("active callbacks cancelled instead of drained")
	case <-time.After(50 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("drain did not finish")
	}
	var untouched, delivered, retries int
	err := pool.QueryRow(context.Background(), `SELECT count(*) FILTER(WHERE attempt_count=0),
        count(*) FILTER(WHERE status='delivered' AND attempt_count=1),
        count(*) FILTER(WHERE status='pending' AND attempt_count>0) FROM webhook_deliveries`).Scan(&untouched, &delivered, &retries)
	if err != nil || untouched != 2 || delivered != 2 || retries != 0 {
		t.Fatalf("drain state: untouched=%d delivered=%d retries=%d error=%v", untouched, delivered, retries, err)
	}
}
