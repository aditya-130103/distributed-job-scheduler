package main

import (
	"github.com/prometheus/client_golang/prometheus"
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

}
