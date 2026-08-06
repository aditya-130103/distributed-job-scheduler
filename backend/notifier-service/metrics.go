package main

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var webhooksSentTotal = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "webhooks_sent_total",
		Help: "Total number of webhooks successfully sent",
	},
)

var webhooksFailedTotal = prometheus.NewCounter(
	prometheus.CounterOpts{
		Name: "webhooks_failed_total",
		Help: "Total number of webhooks failed after all retries",
	},
)

func initMetrics() {
	prometheus.MustRegister(webhooksSentTotal)
	prometheus.MustRegister(webhooksFailedTotal)

	go func() {
		http.Handle("/metrics", promhttp.Handler())
		http.ListenAndServe(":9091", nil)
	}()
}
