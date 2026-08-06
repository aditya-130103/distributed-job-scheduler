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

func initMetrics() {
	prometheus.MustRegister(jobsSubmittedTotal)
	prometheus.MustRegister(httpRequestDuration)
}