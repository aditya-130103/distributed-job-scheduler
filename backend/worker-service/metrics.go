package main

import (
	"github.com/prometheus/client_golang/prometheus"
	"sync/atomic"
)

// Keep these names, help text and labels aligned with API recovery metrics.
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

var jobExecutionDuration = prometheus.NewHistogramVec(
	prometheus.HistogramOpts{
		Name:    "job_execution_duration_seconds",
		Help:    "Executor duration for returned calls, including errors; excludes database and queue operations.",
		Buckets: []float64{0.001, 0.01, 0.1, 0.5, 1, 5, 10, 30, 60, 120, 300, 900, 1800, 3600},
	},
	[]string{"job_type"},
)

var circuitEvents = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "job_circuit_events_total", Help: "Committed circuit admission, deferral and observation outcomes."}, []string{"outcome"})
var streamMaintenanceEvents = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "stream_maintenance_events_total", Help: "Observed quarantine, acknowledgement, deletion, skip and error outcomes from bounded stream maintenance."}, []string{"stream", "outcome"})

func initMetrics() {
	registerSlots()
	prometheus.MustRegister(streamMaintenanceEvents)
	for _, kind := range []string{"noop", "http_call", "shell", "other"} {
		for _, outcome := range []string{"completed", "failed", "interrupted"} {
			jobAttemptOutcomes.WithLabelValues(kind, outcome)
		}
		for _, status := range []string{"completed", "failed", "cancelled"} {
			jobOutcomes.WithLabelValues(kind, status)
		}
		jobRetriesScheduled.WithLabelValues(kind)
	}
	prometheus.MustRegister(circuitEvents)
	prometheus.MustRegister(executionLeaseRenewals, executionLeaseRenewalFailures, executionLeaseLosses)
	prometheus.MustRegister(jobAttemptOutcomes, jobRetriesScheduled, jobOutcomes, jobExecutionDuration)

}

var executionLeaseRenewals = prometheus.NewCounter(prometheus.CounterOpts{Name: "execution_lease_renewals_total", Help: "Confirmed execution lease renewals."})
var executionLeaseRenewalFailures = prometheus.NewCounter(prometheus.CounterOpts{Name: "execution_lease_renewal_failures_total", Help: "Failed or uncertain execution lease renewals."})
var executionLeaseLosses = prometheus.NewCounter(prometheus.CounterOpts{Name: "execution_lease_losses_total", Help: "Executions cancelled because lease ownership could not be maintained."})

var busySlots atomic.Int32
var totalSlots atomic.Int32

func registerSlots() {
	prometheus.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "worker_busy_slots", Help: "Occupied processing slots, including outcome persistence."}, func() float64 { return float64(busySlots.Load()) }))
	prometheus.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "worker_available_slots", Help: "Configured slots minus occupied processing slots."}, func() float64 { return float64(totalSlots.Load() - busySlots.Load()) }))
}
