package main

import (
	"context"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestSigningDefersWithoutSpendingAttemptsAndRotatesAcrossRestart(t *testing.T) {
	pool := integrationDB(t)
	ctx := context.Background()
	const app = "20000000-0000-0000-0000-000000000001"
	const oldKey = "30000000-0000-0000-0000-000000000001"
	const newKey = "30000000-0000-0000-0000-000000000002"
	oldSecret, _ := testSigningRoots(t).Derive("test", app, oldKey)
	newSecret, _ := testSigningRoots(t).Derive("test", app, newKey)
	keys := map[string]webhooks.ReceiverKey{oldKey: {Secret: webhooks.EncodeSecret(oldSecret)}, newKey: {Secret: webhooks.EncodeSecret(newSecret)}}
	var mu sync.Mutex
	var seen []webhooks.Event
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		verified, err := webhooks.Verify(r.Header, body, app, keys, time.Now())
		if err != nil {
			t.Error("invalid signature received")
			w.WriteHeader(401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, verified)
		bodies = append(bodies, string(body))
		if len(seen) == 1 {
			w.WriteHeader(503)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	id := seedNotification(t, pool, server.URL, 3)
	n := testNotifier(t, pool)
	// Missing root and missing active key both preserve the pending delivery.
	n.roots = nil
	if worked, err := n.processOne(ctx); err != nil || !worked {
		t.Fatalf("deferral: %v %v", worked, err)
	}
	deliveryStatus(t, pool, id, "pending", 0)
	var reason string
	var attempts int
	var later bool
	if err := pool.QueryRow(ctx, "SELECT deferred_reason,next_attempt_at>now()+interval '20 seconds' FROM webhook_deliveries WHERE id=$1", id).Scan(&reason, &later); err != nil || reason != "signing_key_unavailable" || !later {
		t.Fatalf("deferral state: %s %v %v", reason, later, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE webhook_signing_keys SET state='revoked',revoked_at=now() WHERE id=$1", oldKey); err != nil {
		t.Fatal(err)
	}
	n.roots = testSigningRoots(t)
	dueNow(t, pool, id)
	if _, err := n.processOne(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM webhook_attempts").Scan(&attempts); err != nil || attempts != 0 {
		t.Fatal("configuration wait consumed attempt")
	}
	// Restore the test key, then rotate between retries using a fresh notifier.
	if _, err := pool.Exec(ctx, "UPDATE webhook_signing_keys SET state='active',revoked_at=NULL WHERE id=$1", oldKey); err != nil {
		t.Fatal(err)
	}
	dueNow(t, pool, id)
	if _, err := n.processOne(ctx); err != nil {
		t.Fatal(err)
	}
	deliveryStatus(t, pool, id, "pending", 1)
	if _, err := pool.Exec(ctx, `UPDATE webhook_signing_keys SET state='retiring',retire_at=now()+interval '1 hour' WHERE state='active';
 INSERT INTO webhook_signing_keys(id,application_id,root_key_id,state,activated_at) VALUES('30000000-0000-0000-0000-000000000002','20000000-0000-0000-0000-000000000001','test','active',now());`); err != nil {
		t.Fatal(err)
	}
	dueNow(t, pool, id)
	if _, err := testNotifier(t, pool).processOne(ctx); err != nil {
		t.Fatal(err)
	}
	deliveryStatus(t, pool, id, "delivered", 2)
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 2 || seen[0].ID != id || seen[1].ID != id || seen[0].KeyID != oldKey || seen[1].KeyID != newKey || bodies[0] != bodies[1] {
		t.Fatal("rotation changed identity/body or used wrong key")
	}
}

func TestMissingSigningKeyPreservesCircuitWaitDeadline(t *testing.T) {
	pool := integrationDB(t)
	id := seedNotification(t, pool, "http://example.invalid", 3)
	n := testNotifier(t, pool)
	n.roots = nil
	if _, err := pool.Exec(context.Background(), "UPDATE webhook_deliveries SET circuit_wait_started_at=now()-interval '2 hours' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	if _, err := n.processOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	deliveryStatus(t, pool, id, "exhausted", 0)
}
