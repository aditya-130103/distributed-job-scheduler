package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func counterValue(t *testing.T, metric prometheus.Metric) float64 {
	t.Helper()
	var value dto.Metric
	if err := metric.Write(&value); err != nil {
		t.Fatal(err)
	}
	return value.GetCounter().GetValue()
}

func TestRecoveryMetricsFollowCommittedOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name                                     string
		budget                                   int
		rollback                                 bool
		wantRetries, wantFailed, wantInterrupted float64
	}{
		{"retry", 1, false, 1, 0, 1},
		{"terminal", 0, false, 0, 1, 1},
		{"rollback", 1, true, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := integrationDB(t)
			ctx := context.Background()
			seedExpiredExecution(t, pool, 0, tc.budget)
			if tc.rollback {
				execAccess(t, pool, "ALTER TABLE job_outbox ADD CONSTRAINT reject_metric_events CHECK(attempt<0)")
			}
			retries := jobRetriesScheduled.WithLabelValues("noop")
			failed := jobOutcomes.WithLabelValues("noop", "failed")
			interrupted := jobAttemptOutcomes.WithLabelValues("noop", "interrupted")
			r0, f0, i0 := counterValue(t, retries), counterValue(t, failed), counterValue(t, interrupted)
			reaper := &executionReaper{db: pool}
			if _, err := reaper.recoverOnce(ctx); (err != nil) != tc.rollback {
				t.Fatalf("recovery: %v", err)
			}
			if !tc.rollback {
				if n, err := reaper.recoverOnce(ctx); err != nil || n != 0 {
					t.Fatalf("duplicate recovery: %d %v", n, err)
				}
			}
			if r, f, i := counterValue(t, retries)-r0, counterValue(t, failed)-f0, counterValue(t, interrupted)-i0; r != tc.wantRetries || f != tc.wantFailed || i != tc.wantInterrupted {
				t.Fatalf("retries=%v failed=%v interrupted=%v, want %v/%v/%v", r, f, i, tc.wantRetries, tc.wantFailed, tc.wantInterrupted)
			}
		})
	}
}

func TestCancellationMetricRequiresAuthorizedCommittedChange(t *testing.T) {
	pool := useTestDB(t)
	_, key := accessKey(t, pool, "20000000-0000-0000-0000-000000000001")
	auth := &authServer{pool: pool, config: authConfig{PublicURL: "http://localhost:3000"}, oidc: &oidcLogin{}}
	mux := newAPIMux(auth)
	var id string
	if err := pool.QueryRow(context.Background(), "INSERT INTO jobs(type,status) VALUES('noop','pending') RETURNING id::text").Scan(&id); err != nil {
		t.Fatal(err)
	}
	cancelled := jobOutcomes.WithLabelValues("noop", "cancelled")
	before := counterValue(t, cancelled)
	call := func(credential string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/jobs/"+id+"/cancel", nil)
		if credential != "" {
			r.Header.Set("Authorization", "Bearer "+credential)
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("cancel: %d %s", w.Code, w.Body)
		}
	}
	call("", 401)
	execAccess(t, pool, "ALTER TABLE jobs ADD CONSTRAINT reject_metric_cancel CHECK(status<>'cancelled')")
	call(key, 500)
	if counterValue(t, cancelled) != before {
		t.Fatal("uncommitted cancellation counted")
	}
	execAccess(t, pool, "ALTER TABLE jobs DROP CONSTRAINT reject_metric_cancel")
	call(key, 200)
	call(key, 409)
	if got := counterValue(t, cancelled) - before; got != 1 {
		t.Fatalf("cancellations=%v", got)
	}
}
