package main

import (
	"github.com/prometheus/client_golang/prometheus"
	"sync/atomic"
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
	registerSlots()
	prometheus.MustRegister(circuitEvents)
	prometheus.MustRegister(webhooksSentTotal)
	prometheus.MustRegister(webhooksFailedTotal)

}

var busySlots atomic.Int32
var totalSlots atomic.Int32

func registerSlots() {
	prometheus.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "notifier_busy_slots", Help: "Occupied processing slots, including outcome persistence."}, func() float64 { return float64(busySlots.Load()) }))
	prometheus.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "notifier_available_slots", Help: "Configured slots minus occupied processing slots."}, func() float64 { return float64(totalSlots.Load() - busySlots.Load()) }))
}
