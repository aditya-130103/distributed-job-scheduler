package main

import (
	"context"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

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
		log.Fatalf("Error getting hostname: %v", err)
	}

	initRedis()
	defer redisClient.Close()

	initMetrics()

	err = ensureConsumerGroup(context.Background())
	if err != nil {
		log.Fatalf("failed to create consumer group: %v", err)
	}

	slog.Info("service.started", "consumer", consumerName, "stream", "jobs:dlq")

	consumeCtx, stopConsume := context.WithCancel(context.Background())
	defer stopConsume()
	done := make(chan struct{})
	go func() { defer close(done); consumeDLQ(consumeCtx, consumerName) }()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	stopConsume()
	<-done
	slog.Warn("service.stopping", "inflight_callbacks_drained", false, "recovery", "not_implemented")
	log.Println("notifier-service stopped")
}
