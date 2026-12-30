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
	"github.com/joho/godotenv"
)

func main() {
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
	initDB()
	defer db.Close()
	setupDBCtx, stopDBCheck := context.WithTimeout(context.Background(), 5*time.Second)
	var quarantineReady bool
	err = db.QueryRow(setupDBCtx, "SELECT to_regclass('stream_quarantine') IS NOT NULL").Scan(&quarantineReady)
	stopDBCheck()
	if err != nil || !quarantineReady {
		log.Fatal("apply stream quarantine migration 000013 before starting workers")
	}
	initRedis()
	defer redisClient.Close()
	initMetrics()
	setupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	err = ensureConsumerGroup(setupCtx)
	stop()
	if err != nil {
		log.Fatalf("create consumer group: %v", err)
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
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)
	slog.Info("service.started", "consumer", consumerName, "concurrency", concurrency, "drain_seconds", 20, "execution_lease_seconds", lease.Duration.Seconds())
	<-quit
	stopFetch()
	log.Println("stopped fetching; draining active jobs for up to 20 seconds")
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		stopWork()
		log.Println("drain deadline exceeded; unfinished claims recover after lease expiry")
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
	<-maintenanceDone
}
