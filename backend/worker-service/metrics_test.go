package main

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// Snapshot deltas exercise real claim/outcome paths without resetting globals.
type jobMetricCounts struct {
	completedAttempts, failedAttempts, retries, completed, failed float64
}

func counterValue(t *testing.T, metric prometheus.Metric) float64 {
	t.Helper()
	var value dto.Metric
	if err := metric.Write(&value); err != nil {
		t.Fatal(err)
	}
	return value.GetCounter().GetValue()
}

func jobMetricSnapshot(t *testing.T, kind string) jobMetricCounts {
	t.Helper()
	return jobMetricCounts{
		counterValue(t, jobAttemptOutcomes.WithLabelValues(kind, "completed")),
		counterValue(t, jobAttemptOutcomes.WithLabelValues(kind, "failed")),
		counterValue(t, jobRetriesScheduled.WithLabelValues(kind)),
		counterValue(t, jobOutcomes.WithLabelValues(kind, "completed")),
		counterValue(t, jobOutcomes.WithLabelValues(kind, "failed")),
	}
}

func assertJobMetricDelta(t *testing.T, kind string, before, want jobMetricCounts) {
	t.Helper()
	after := jobMetricSnapshot(t, kind)
	got := jobMetricCounts{after.completedAttempts - before.completedAttempts, after.failedAttempts - before.failedAttempts,
		after.retries - before.retries, after.completed - before.completed, after.failed - before.failed}
	if got != want {
		t.Fatalf("metric delta: got %+v, want %+v", got, want)
	}
}

func TestMetricsCountOneSuccessfulJobAfterTwoRetries(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	id := seedJob(t, pool, "pending", 0, 2)
	before := jobMetricSnapshot(t, "noop")
	runner := &jobRunner{db: pool, redis: client, execute: func(_ context.Context, job Job) error {
		if job.RetryCount < 2 {
			return httpFailure(503, "", time.Now())
		}
		return nil
	}}
	for attempt := 0; attempt <= 2; attempt++ {
		if _, err := pool.Exec(ctx, "UPDATE jobs SET next_attempt_at=clock_timestamp() WHERE id=$1", id); err != nil {
			t.Fatal(err)
		}
		for _, message := range deliveries(t, client, id, attempt, 2) {
			if err := runner.processMessage(ctx, message); err != nil {
				t.Fatal(err)
			}
		}
	}
	assertJobMetricDelta(t, "noop", before, jobMetricCounts{completedAttempts: 1, failedAttempts: 2, retries: 2, completed: 1})
}

func TestPermanentFailureMetricsDoNotScheduleRetry(t *testing.T) {
	pool := integrationDB(t)
	id := seedJob(t, pool, "pending", 0, 3)
	before := jobMetricSnapshot(t, "noop")
	runner := &jobRunner{db: pool}
	job, err := runner.claimJob(context.Background(), id, 0)
	if err != nil || job == nil {
		t.Fatalf("claim: %v %v", job, err)
	}
	if err := runner.finishJob(context.Background(), *job, httpFailure(400, "", time.Now())); err != nil {
		t.Fatal(err)
	}
	assertJobMetricDelta(t, "noop", before, jobMetricCounts{failedAttempts: 1, failed: 1})
}

func TestExecutionDurationExcludesBlockedOutcomeCommit(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id := seedJob(t, pool, "pending", 0, 0)
	metric := jobExecutionDuration.WithLabelValues("noop").(prometheus.Metric)
	var before dto.Metric
	if err := metric.Write(&before); err != nil {
		t.Fatal(err)
	}
	// Hold the row after claim so only outcome persistence blocks.
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.Background())
	executed := make(chan struct{})
	runner := &jobRunner{db: pool, redis: client, execute: func(ctx context.Context, job Job) error {
		_, err := blocker.Exec(ctx, "SELECT id FROM jobs WHERE id=$1 FOR UPDATE", job.ID)
		close(executed)
		return err
	}}
	message := deliveries(t, client, id, 0, 1)[0]
	done := make(chan error, 1)
	go func() { done <- runner.processMessage(ctx, message) }()
	select {
	case <-executed:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var during dto.Metric
	for {
		if err := metric.Write(&during); err != nil {
			t.Fatal(err)
		}
		if during.GetHistogram().GetSampleCount() == before.GetHistogram().GetSampleCount()+1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("duration was not recorded while outcome commit was blocked")
		case <-time.After(time.Millisecond):
		}
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var after dto.Metric
	if err := metric.Write(&after); err != nil {
		t.Fatal(err)
	}
	if during.GetHistogram().GetSampleSum() != after.GetHistogram().GetSampleSum() {
		t.Fatal("outcome persistence changed execution duration")
	}
}
