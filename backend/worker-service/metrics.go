package main

import (
	"log/slog"
	"net/http"
	"os"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var jobsProcessedTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "jobs_processed_total",
		Help: "Total number of jobs processed",
	},
	[]string{"job_type"},
)

var jobsFailedTotal = prometheus.NewCounterVec(
	prometheus.CounterOpts{
		Name: "jobs_failed_total",
		Help: "Total number of jobs failed",
	},
	[]string{"job_type"},
)

var jobDurationSeconds = prometheus.NewHistogramVec(
	prometheus.HistogramOpts{
		Name:    "job_duration_seconds",
		Help:    "Duration of job execution in seconds",
		Buckets: []float64{0.1, 0.5, 1, 5, 10, 30, 60, 120, 300},
	},
	[]string{"job_type"},
)

var circuitEvents = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "job_circuit_events_total", Help: "Committed circuit admission, deferral and observation outcomes."}, []string{"outcome"})

func initMetrics() {
	prometheus.MustRegister(circuitEvents)
	prometheus.MustRegister(executionLeaseRenewals, executionLeaseRenewalFailures, executionLeaseLosses)
	prometheus.MustRegister(jobsProcessedTotal)
	prometheus.MustRegister(jobsFailedTotal)
	prometheus.MustRegister(jobDurationSeconds)

	go func() {
		address := os.Getenv("METRICS_ADDR")
		if address == "" {
			address = ":9091"
		}
		mux := http.NewServeMux()
		mux.Handle("/metrics", promhttp.Handler())
		slog.Info("metrics.starting", "address", address)
		if err := http.ListenAndServe(address, mux); err != nil {
			slog.Error("metrics.listener_failed", "address", address, "error", logError(err))
		}
	}()
}

var executionLeaseRenewals = prometheus.NewCounter(prometheus.CounterOpts{Name: "execution_lease_renewals_total", Help: "Confirmed execution lease renewals."})
var executionLeaseRenewalFailures = prometheus.NewCounter(prometheus.CounterOpts{Name: "execution_lease_renewal_failures_total", Help: "Failed or uncertain execution lease renewals."})
var executionLeaseLosses = prometheus.NewCounter(prometheus.CounterOpts{Name: "execution_lease_losses_total", Help: "Executions cancelled because lease ownership could not be maintained."})
