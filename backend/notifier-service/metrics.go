package main

import (
	"log/slog"
	"net/http"
	"os"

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
		Help: "Total notification deliveries exhausted by permanent failure, attempt budget, or final claim expiry",
	},
)

var circuitEvents = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "callback_circuit_events_total", Help: "Committed circuit admission, deferral and observation outcomes."}, []string{"outcome"})

func initMetrics() {
	prometheus.MustRegister(circuitEvents)
	prometheus.MustRegister(webhooksSentTotal)
	prometheus.MustRegister(webhooksFailedTotal)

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
