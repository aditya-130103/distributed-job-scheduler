package main

import (
	"context"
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
	pool, err := connectDB(config.Concurrency + 2)
	if err != nil {
		log.Fatal("unable to initialize notifier database: ", logError(err))
	}
	defer pool.Close()
	client := webhookClient(config.Timeout)
	defer client.CloseIdleConnections()
	initMetrics()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	slog.Info("service.started", "concurrency", config.Concurrency, "http_timeout_seconds", config.Timeout.Seconds(), "poll_seconds", config.Poll.Seconds())
	(&notifier{db: pool, client: client, config: config}).run(ctx)
	slog.Info("service.stopped", "notification_slots_finished", true)
}
