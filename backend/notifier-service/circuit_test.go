package main

import (
	"context"
	"github.com/aditya-130103/distributed-job-scheduler/backend/circuitbreaker"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestCallbackCircuitDefersAcrossRestartAndRecovers(t *testing.T) {
	p := integrationDB(t)
	ctx := context.Background()
	var healthy atomic.Bool
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if healthy.Load() {
			w.WriteHeader(204)
		} else {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	for i := 0; i < 5; i++ {
		id := seedNotification(t, p, srv.URL, 1)
		n := testNotifier(t, p)
		if _, e := n.processOne(ctx); e != nil {
			t.Fatal(e)
		}
		deliveryStatus(t, p, id, "exhausted", 1)
	}
	id := seedNotification(t, p, srv.URL, 2)
	n := testNotifier(t, p)
	if _, e := n.processOne(ctx); e != nil {
		t.Fatal(e)
	}
	deliveryStatus(t, p, id, "pending", 0)
	var waiting bool
	if e := p.QueryRow(ctx, `SELECT deferred_reason='circuit_open' AND circuit_wait_started_at IS NOT NULL AND next_attempt_at>clock_timestamp()
 AND NOT EXISTS(SELECT 1 FROM webhook_attempts WHERE delivery_id=$1) FROM webhook_deliveries WHERE id=$1`, id).Scan(&waiting); e != nil || !waiting || calls.Load() != 5 {
		t.Fatalf("deferral %v %v", waiting, e)
	}
	n = testNotifier(t, p)
	if worked, e := n.processOne(ctx); e != nil || worked {
		t.Fatalf("early %v %v", worked, e)
	}
	healthy.Store(true)
	dueNow(t, p, id)
	if _, e := p.Exec(ctx, "UPDATE destination_circuits SET open_until=clock_timestamp()-interval '1 second' WHERE traffic='callback'"); e != nil {
		t.Fatal(e)
	}
	if _, e := n.processOne(ctx); e != nil {
		t.Fatal(e)
	}
	deliveryStatus(t, p, id, "delivered", 1)
	if calls.Load() != 6 {
		t.Fatal("extra calls")
	}
	var closed bool
	if e := p.QueryRow(ctx, "SELECT state='closed' FROM destination_circuits WHERE origin=$1", circuitbreaker.Origin(srv.URL)).Scan(&closed); e != nil || !closed {
		t.Fatalf("close %v", e)
	}
}
func TestCallbackDeferralExpiryAndRollback(t *testing.T) {
	p := integrationDB(t)
	ctx := context.Background()
	url := "http://receiver.invalid"
	id := seedNotification(t, p, url, 3)
	if _, e := p.Exec(ctx, `INSERT INTO destination_circuits(traffic,origin,state,open_until) VALUES('callback',$1,'open',clock_timestamp()+interval '30 seconds')`, circuitbreaker.Origin(url)); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, "ALTER TABLE webhook_deliveries ADD CONSTRAINT reject_wait CHECK(circuit_wait_started_at IS NULL)"); e != nil {
		t.Fatal(e)
	}
	n := testNotifier(t, p)
	if _, _, e := n.claim(ctx); e == nil {
		t.Fatal("ignored deferral rollback")
	}
	deliveryStatus(t, p, id, "pending", 0)
	if _, e := p.Exec(ctx, "ALTER TABLE webhook_deliveries DROP CONSTRAINT reject_wait"); e != nil {
		t.Fatal(e)
	}
	if d, _, e := n.claim(ctx); e != nil || d != nil {
		t.Fatalf("wait %v %v", d, e)
	}
	if _, e := p.Exec(ctx, `UPDATE webhook_deliveries SET next_attempt_at=clock_timestamp(),circuit_wait_started_at=clock_timestamp()-interval '2 hours' WHERE id=$1`, id); e != nil {
		t.Fatal(e)
	}
	if d, _, e := n.claim(ctx); e != nil || d != nil {
		t.Fatalf("expire %v %v", d, e)
	}
	deliveryStatus(t, p, id, "exhausted", 0)
	var reason string
	if e := p.QueryRow(ctx, "SELECT last_error FROM webhook_deliveries WHERE id=$1", id).Scan(&reason); e != nil || reason != "circuit_wait_expired" {
		t.Fatalf("reason %s %v", reason, e)
	}
}
