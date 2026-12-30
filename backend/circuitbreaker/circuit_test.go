package circuitbreaker

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"sync"
	"testing"
	"time"
)

func gate(t *testing.T, p *pgxpool.Pool, kind, origin string) Decision {
	t.Helper()
	ctx := context.Background()
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	d, e := Gate(ctx, tx, kind, origin, time.Second)
	if e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	return d
}
func observe(t *testing.T, p *pgxpool.Pool, d Decision, result string) string {
	t.Helper()
	ctx := context.Background()
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	v, e := Observe(ctx, tx, d.Permit, result)
	if e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	return v
}
func execSQL(t *testing.T, p *pgxpool.Pool, q string) {
	t.Helper()
	if _, e := p.Exec(context.Background(), q); e != nil {
		t.Fatal(e)
	}
}
func TestOriginsAndSignals(t *testing.T) {
	for _, c := range []struct{ url, want string }{{"https://EXAMPLE.com/a?token=secret", "https://example.com:443"}, {"http://[::1]:8080/x", "http://[::1]:8080"}, {"https://a:443", "https://a:443"}, {"http://u:p@a", ""}, {"ftp://a", ""}} {
		if Origin(c.url) != c.want {
			t.Fatalf("origin %q", c.url)
		}
	}
	for _, c := range []struct {
		status       int
		reason, want string
	}{{200, "", "success"}, {503, "http_status_503", "failure"}, {408, "http_status_408", "failure"}, {429, "http_status_429", "neutral"}, {400, "http_status_400", "neutral"}, {501, "http_status_501", "neutral"}, {0, "transport_error", "failure"}, {0, "context canceled", "neutral"}, {0, "destination_not_allowed", "neutral"}, {0, "execution_lease_expired", "neutral"}} {
		if v := HTTPResult(c.status, c.reason); v != c.want {
			t.Fatalf("%+v: %s", c, v)
		}
	}
}
func TestSharedProbeFencingIsolationAndRestart(t *testing.T) {
	p := integrationDB(t)
	ctx := context.Background()
	origin := "https://receiver:443"
	old := gate(t, p, "job", origin)
	for i := 0; i < 5; i++ {
		d := gate(t, p, "job", origin)
		if !d.Allowed {
			t.Fatal("opened early")
		}
		observe(t, p, d, "failure")
	}
	if gate(t, p, "job", origin).Allowed {
		t.Fatal("open admitted")
	}
	if !gate(t, p, "callback", origin).Allowed || !gate(t, p, "job", "https://other:443").Allowed {
		t.Fatal("isolation")
	}
	if observe(t, p, old, "success") != "stale" {
		t.Fatal("old response closed circuit")
	}
	execSQL(t, p, "UPDATE destination_circuits SET open_until=clock_timestamp()-interval '1 second' WHERE traffic='job' AND state='open'")
	var wg sync.WaitGroup
	results := make(chan Decision, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); results <- gate(t, p, "job", origin) }()
	}
	wg.Wait()
	close(results)
	var probe Decision
	allowed := 0
	for d := range results {
		if d.Allowed {
			probe = d
			allowed++
		}
	}
	if allowed != 1 {
		t.Fatalf("probes=%d", allowed)
	}
	execSQL(t, p, "UPDATE destination_circuits SET probe_until=clock_timestamp()-interval '1 second' WHERE state='half_open'")
	fresh := gate(t, p, "job", origin)
	if !fresh.Allowed || fresh.Permit.Token == probe.Permit.Token {
		t.Fatal("expired probe stuck")
	}
	if observe(t, p, probe, "success") != "stale" {
		t.Fatal("expired probe closed new generation")
	}
	if observe(t, p, fresh, "success") != "closed" {
		t.Fatal("probe did not close")
	}
	if !gate(t, p, "job", origin).Allowed {
		t.Fatal("recovered blocked")
	}
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = Observe(ctx, tx, gate(t, p, "job", origin).Permit, "failure"); e != nil {
		t.Fatal(e)
	}
	tx.Rollback(ctx)
	var count int
	if e = p.QueryRow(ctx, "SELECT failures FROM destination_circuits WHERE traffic='job' AND origin=$1", origin).Scan(&count); e != nil || count != 0 {
		t.Fatalf("rolled-back observation persisted: %d %v", count, e)
	}
}
func TestWindowSuccessResetAndFailedProbe(t *testing.T) {
	p := integrationDB(t)
	o := "https://a:443"
	for i := 0; i < 4; i++ {
		observe(t, p, gate(t, p, "job", o), "failure")
	}
	observe(t, p, gate(t, p, "job", o), "success")
	observe(t, p, gate(t, p, "job", o), "failure")
	execSQL(t, p, "UPDATE destination_circuits SET window_started_at=clock_timestamp()-interval '2 minutes'")
	observe(t, p, gate(t, p, "job", o), "failure")
	var n int
	if e := p.QueryRow(context.Background(), "SELECT failures FROM destination_circuits").Scan(&n); e != nil || n != 1 {
		t.Fatalf("window: %d %v", n, e)
	}
	for i := 0; i < 4; i++ {
		observe(t, p, gate(t, p, "job", o), "failure")
	}
	execSQL(t, p, "UPDATE destination_circuits SET open_until=clock_timestamp()-interval '1 second'")
	d := gate(t, p, "job", o)
	if observe(t, p, d, "failure") != "opened" || gate(t, p, "job", o).Allowed {
		t.Fatal("failed probe did not reopen")
	}
}
