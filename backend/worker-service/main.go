package main

import (
	"context"
	"crypto/rand"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/aditya-130103/distributed-job-scheduler/backend/servicehealth"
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
	consumerName, err := os.Hostname()
	if err != nil {
		log.Fatal(err)
	}
	consumerName += "-" + rand.Text()
	lease, err := loadLeaseConfig()
	if err != nil {
		log.Fatal(err)
	}
	cleanup, err := loadStreamCleanupConfig()
	if err != nil {
		log.Fatal(err)
	}
	concurrency := 8
	if value := os.Getenv("WORKER_CONCURRENCY"); value != "" {
		concurrency, err = strconv.Atoi(value)
		if err != nil || concurrency < 1 || concurrency > 128 {
			log.Fatal("WORKER_CONCURRENCY must be between 1 and 128")
		}
	}
	policy, err := executionpolicy.LoadEnvironment()
	if err != nil {
		log.Fatal(err)
	}
	executor := newJobExecutor(policy)
	defer executor.client.CloseIdleConnections()
	slog.Info("execution.policy_loaded", "shell_enabled", policy.ShellAllowed(), "approved_origins", len(policy.Origins()))
	initDB(signalCtx)
	defer db.Close()
	setupDBCtx, stopDBCheck := context.WithTimeout(signalCtx, 5*time.Second)
	var quarantineReady bool
	err = db.QueryRow(setupDBCtx, "SELECT to_regclass('stream_quarantine') IS NOT NULL").Scan(&quarantineReady)
	stopDBCheck()
	if err != nil || !quarantineReady {
		log.Fatal("apply stream quarantine migration 000013 before starting workers")
	}
	initRedis(signalCtx)
	defer redisClient.Close()
	initMetrics()
	registerPoolMetrics(db)
	setupCtx, stop := context.WithTimeout(signalCtx, 5*time.Second)
	err = ensureConsumerGroup(setupCtx)
	stop()
	if err != nil {
		log.Fatalf("create consumer group: %v", err)
	}

	health := servicehealth.New(db.Ping, func(ctx context.Context) error { return redisClient.Ping(ctx).Err() })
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
	maintenanceDone := make(chan struct{})
	go func() {
		defer close(maintenanceDone)
		(&streamMaintainer{db: db, redis: redisClient, config: cleanup}).run(fetchCtx)
	}()
	slog.Info("stream.maintenance_started", "batch", cleanup.Batch, "interval_seconds", cleanup.Interval.Seconds(), "retention_seconds", cleanup.Retention.Seconds(), "dlq_retention_seconds", cleanup.DLQRetention.Seconds(), "pending_grace_seconds", cleanup.PendingGrace.Seconds())
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumeJobs(fetchCtx, workCtx, consumerName, concurrency, lease, executor.execute, policy)
	}()
	health.Started()
	slog.Info("service.started", "consumer", consumerName, "concurrency", concurrency, "drain_seconds", 20, "execution_lease_seconds", lease.Duration.Seconds())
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
		slog.Warn("service.drain_expired", "recovery", "execution_lease_expiry")
		if !servicehealth.Wait(done, 6*time.Second) {
			slog.Warn("service.work_shutdown_incomplete")
		}
	}
	if !servicehealth.Wait(maintenanceDone, 2*time.Second) {
		slog.Warn("service.maintenance_shutdown_incomplete")
	}
	slog.Info("service.stopped")
}
