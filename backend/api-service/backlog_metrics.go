package main

import (
	"context"
	"github.com/prometheus/client_golang/prometheus"
	"log/slog"
	"time"
)

var readyJobs = prometheus.NewGauge(prometheus.GaugeOpts{Name: "queue_ready_jobs", Help: "Shared PostgreSQL pending jobs due now; max across API replicas, not sum."})
var oldestReadyJob = prometheus.NewGauge(prometheus.GaugeOpts{Name: "queue_oldest_ready_seconds", Help: "Age since the oldest pending job became due; excludes future waits."})
var waitingJobs = prometheus.NewGauge(prometheus.GaugeOpts{Name: "queue_waiting_jobs", Help: "Pending jobs intentionally waiting until a future attempt time."})
var runningJobs = prometheus.NewGauge(prometheus.GaugeOpts{Name: "queue_running_jobs", Help: "Durable running job states, including leases awaiting recovery."})
var readyCallbacks = prometheus.NewGauge(prometheus.GaugeOpts{Name: "callbacks_ready", Help: "Due pending callbacks or expired claims eligible for recovery."})
var oldestReadyCallback = prometheus.NewGauge(prometheus.GaugeOpts{Name: "callbacks_oldest_ready_seconds", Help: "Age since oldest outstanding callback became due."})
var snapshotTimestamp = prometheus.NewGauge(prometheus.GaugeOpts{Name: "scheduler_snapshot_timestamp_seconds", Help: "Last successful database backlog snapshot; detect stale gauge data."})
var snapshotErrors = prometheus.NewCounter(prometheus.CounterOpts{Name: "scheduler_snapshot_errors_total", Help: "Failed bounded database backlog snapshots."})

type backlogSnapshot struct {
	Ready, Waiting, Running, Callbacks int64
	JobAge, CallbackAge                float64
}

func readBacklog(ctx context.Context) (backlogSnapshot, error) {
	var s backlogSnapshot
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := db.QueryRow(ctx, `SELECT
  count(*) FILTER(WHERE status='pending' AND COALESCE(next_attempt_at,created_at)<=statement_timestamp()),
  count(*) FILTER(WHERE status='pending' AND next_attempt_at>statement_timestamp()),
  count(*) FILTER(WHERE status='running'),
  COALESCE(EXTRACT(EPOCH FROM statement_timestamp()-min(COALESCE(next_attempt_at,created_at)) FILTER(WHERE status='pending' AND COALESCE(next_attempt_at,created_at)<=statement_timestamp())),0)
 FROM jobs WHERE status IN ('pending','running')`).Scan(&s.Ready, &s.Waiting, &s.Running, &s.JobAge)
	if err != nil {
		return s, err
	}
	err = db.QueryRow(ctx, `SELECT count(*),COALESCE(EXTRACT(EPOCH FROM statement_timestamp()-min(next_attempt_at)),0)
 FROM webhook_deliveries WHERE status IN ('pending','in_flight') AND next_attempt_at<=statement_timestamp()
 AND (status='pending' OR claim_until<=statement_timestamp())`).Scan(&s.Callbacks, &s.CallbackAge)
	return s, err
}

func runBacklogMetrics(ctx context.Context) {
	timer := time.NewTicker(10 * time.Second)
	defer timer.Stop()
	for ctx.Err() == nil {
		s, err := readBacklog(ctx)
		if err == nil {
			readyJobs.Set(float64(s.Ready))
			waitingJobs.Set(float64(s.Waiting))
			runningJobs.Set(float64(s.Running))
			oldestReadyJob.Set(s.JobAge)
			readyCallbacks.Set(float64(s.Callbacks))
			oldestReadyCallback.Set(s.CallbackAge)
			snapshotTimestamp.SetToCurrentTime()
		} else if ctx.Err() == nil {
			snapshotErrors.Inc()
			slog.Warn("metrics.snapshot_failed", "error", logError(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}
