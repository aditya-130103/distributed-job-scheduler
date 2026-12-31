package main

import (
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
)

func registerPoolMetrics(pool *pgxpool.Pool) {
	for state, value := range map[string]func() float64{
		"acquired": func() float64 { return float64(pool.Stat().AcquiredConns()) },
		"idle":     func() float64 { return float64(pool.Stat().IdleConns()) },
		"total":    func() float64 { return float64(pool.Stat().TotalConns()) },
		"limit":    func() float64 { return float64(pool.Config().MaxConns) },
	} {
		prometheus.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "database_pool_connections", Help: "Per-process database connections by bounded state.", ConstLabels: prometheus.Labels{"state": state}}, value))
	}
	prometheus.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "database_pool_acquire_seconds_total", Help: "Cumulative time spent acquiring database connections."}, func() float64 { return pool.Stat().AcquireDuration().Seconds() }))
	prometheus.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "database_pool_acquires_total", Help: "Successful database pool acquisitions."}, func() float64 { return float64(pool.Stat().AcquireCount()) }))
	prometheus.MustRegister(prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "database_pool_canceled_acquires_total", Help: "Database acquisitions cancelled while waiting for capacity."}, func() float64 { return float64(pool.Stat().CanceledAcquireCount()) }))
}
