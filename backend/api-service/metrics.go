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
	prometheus.MustRegister(executionRecoveries)
	prometheus.MustRegister(jobsSubmittedTotal)
	prometheus.MustRegister(httpRequestDuration)
	prometheus.MustRegister(outboxPublishedTotal, outboxPublishFailuresTotal, outboxPending, outboxOldestAge)
	prometheus.MustRegister(recoveryInspections, recoveryRepairs)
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
