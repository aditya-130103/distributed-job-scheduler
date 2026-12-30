package main

import (
	"context"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"github.com/joho/godotenv"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
)

func main() {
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
	pool, err := connectDB(config.Concurrency + 2)
	if err != nil {
		log.Fatal("unable to initialize notifier database: ", logError(err))
	}
	defer pool.Close()
	var ready bool
	if err = pool.QueryRow(context.Background(), "SELECT to_regclass('webhook_signing_keys') IS NOT NULL").Scan(&ready); err != nil || !ready {
		log.Fatal("apply callback signing migration 000014 before starting notifier")
	}
	client := webhookClient(config.Timeout, policy)
	defer client.CloseIdleConnections()
	initMetrics()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("service.started", "concurrency", config.Concurrency, "http_timeout_seconds", config.Timeout.Seconds(), "poll_seconds", config.Poll.Seconds())
	(&notifier{roots: roots, db: pool, client: client, config: config, policy: policy}).run(ctx)
	slog.Info("service.stopped", "notification_slots_finished", true)
}
