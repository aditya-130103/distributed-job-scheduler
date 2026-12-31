package main

import (
	"github.com/prometheus/client_golang/prometheus"
)

var jobsSubmittedTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "jobs_submitted_total",
		Help: "Total number of jobs submitted",
	},
	[]string{"job_type"},
)

var httpRequestDuration = prometheus.NewHistogramVec(
	prometheus.HistogramOpts{
		Name:    "http_request_duration_seconds",
		Help:    "Duration of HTTP requests in seconds",
		Buckets: prometheus.DefBuckets,
	},
	[]string{"method", "path", "status"},
)

var outboxPublishedTotal = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "outbox_publications_total", Help: "Confirmed Redis publications, including replay after uncertain outcomes.",
})
var outboxPublishFailuresTotal = prometheus.NewCounter(prometheus.CounterOpts{
	Name: "outbox_publication_failures_total", Help: "Failed or uncertain Redis publication attempts.",
})
var outboxPending = prometheus.NewGauge(prometheus.GaugeOpts{
	Name: "outbox_pending_events", Help: "Events awaiting confirmed publication (shared database backlog).",
})
var outboxOldestAge = prometheus.NewGauge(prometheus.GaugeOpts{
	Name: "outbox_oldest_pending_seconds", Help: "Age of the oldest unpublished event (shared database backlog).",
})

func initMetrics() {
	prometheus.MustRegister(readyJobs, oldestReadyJob, waitingJobs, runningJobs, readyCallbacks, oldestReadyCallback, snapshotTimestamp, snapshotErrors)
	for _, kind := range []string{"noop", "http_call", "shell", "other"} {
		for _, outcome := range []string{"completed", "failed", "interrupted"} {
			jobAttemptOutcomes.WithLabelValues(kind, outcome)
		}
		for _, status := range []string{"completed", "failed", "cancelled"} {
			jobOutcomes.WithLabelValues(kind, status)
		}
		jobRetriesScheduled.WithLabelValues(kind)
	}
	prometheus.MustRegister(jobAttemptOutcomes, jobRetriesScheduled, jobOutcomes)
	prometheus.MustRegister(executionRecoveries)
	prometheus.MustRegister(jobsSubmittedTotal)
	prometheus.MustRegister(httpRequestDuration)
	prometheus.MustRegister(outboxPublishedTotal, outboxPublishFailuresTotal, outboxPending, outboxOldestAge)
	prometheus.MustRegister(recoveryInspections, recoveryRepairs)
}

// Same metric contract as the worker; sum rates across both services.
var jobAttemptOutcomes = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "job_attempt_outcomes_total", Help: "Observed committed attempt outcomes; interrupted means execution lease expiry.",
}, []string{"job_type", "outcome"})
var jobRetriesScheduled = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "job_retries_scheduled_total", Help: "Observed committed execution retries with a durable outbox obligation.",
}, []string{"job_type"})
var jobOutcomes = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "job_outcomes_total", Help: "Observed committed terminal job outcomes.",
}, []string{"job_type", "status"})

func metricJobType(kind string) string {
	switch kind {
	case "noop", "http_call", "shell":
		return kind
	default:
		return "other"
	}
}

var executionRecoveries = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "execution_recoveries_total", Help: "Committed expired-execution recoveries by resulting pending or failed state.",
}, []string{"status"})

var recoveryInspections = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "delivery_inspections_total", Help: "Delivery observations by bounded outcome; stale also counts a rejected repair.",
}, []string{"outcome"})
var recoveryRepairs = prometheus.NewCounterVec(prometheus.CounterOpts{
	Name: "delivery_repairs_total", Help: "Committed outbox redeliveries by bounded reason; these do not consume execution retries.",
}, []string{"reason"})
