package main

import (
	"net/http"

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

func initMetrics() {
	prometheus.MustRegister(jobsProcessedTotal)
	prometheus.MustRegister(jobsFailedTotal)
	prometheus.MustRegister(jobDurationSeconds)

	go func() {
		http.Handle("/metrics", promhttp.Handler())
		http.ListenAndServe(":9091", nil)
	}()
}
