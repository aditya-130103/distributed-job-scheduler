package main

import (
	"context"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/aditya-130103/distributed-job-scheduler/backend/servicehealth"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"github.com/joho/godotenv"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()
	loadErr := godotenv.Load()
	initLogging()
	if loadErr != nil {
		slog.Debug("config.environment_only")
	}
	config, err := loadNotifierConfig()
	if err != nil {
		log.Fatal(err)
	}
	roots, err := webhooks.LoadEnvironment()
	if err != nil {
		log.Fatal(err)
	}
	policy, err := executionpolicy.LoadEnvironment()
	if err != nil {
		log.Fatal(err)
	}
	slog.Info("execution.policy_loaded", "approved_origins", len(policy.Origins()))
	pool, err := connectDB(signalCtx, 8)
	if err != nil {
		log.Fatal("unable to initialize notifier database: ", logError(err))
	}
	defer pool.Close()
	setupCtx, stopSetup := context.WithTimeout(signalCtx, 5*time.Second)
	defer stopSetup()
	var ready bool
	if err = pool.QueryRow(setupCtx, "SELECT to_regclass('webhook_signing_keys') IS NOT NULL").Scan(&ready); err != nil || !ready {
		log.Fatal("apply callback signing migration 000014 before starting notifier")
	}
	client := webhookClient(config.Timeout, policy)
	defer client.CloseIdleConnections()
	initMetrics()
	registerPoolMetrics(pool)
	health := servicehealth.New(pool.Ping)
	metricsAddress := os.Getenv("METRICS_ADDR")
	if metricsAddress == "" {
		metricsAddress = ":9091"
	}
	private, err := health.Listen(metricsAddress, promhttp.Handler())
	if err != nil {
		log.Fatal("private listener unavailable: ", logError(err))
	}
	defer private.Close()
	if signalCtx.Err() != nil {
		return
	}
	fetchCtx, stopFetch := context.WithCancel(context.Background())
	defer stopFetch()
	workCtx, stopWork := context.WithCancel(context.Background())
	defer stopWork()
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&notifier{roots: roots, db: pool, client: client, config: config, policy: policy}).runWithDrain(fetchCtx, workCtx)
	}()
	health.Started()
	slog.Info("service.started", "concurrency", config.Concurrency, "http_timeout_seconds", config.Timeout.Seconds(), "poll_seconds", config.Poll.Seconds())
	select {
	case <-signalCtx.Done():
	case err = <-private.Done:
		slog.Error("health.listener_failed", "error", logError(err))
	}
	health.Drain()
	time.AfterFunc(35*time.Second, func() { slog.Error("service.shutdown_deadline"); os.Exit(1) })
	stopFetch()
	slog.Info("service.draining", "drain_seconds", 20)
	if !servicehealth.Wait(done, 20*time.Second) {
		stopWork()
		slog.Warn("service.drain_expired", "recovery", "callback_retry_or_claim_expiry")
		if !servicehealth.Wait(done, 6*time.Second) {
			slog.Warn("service.work_shutdown_incomplete")
		}
	}
	slog.Info("service.stopped")
}
