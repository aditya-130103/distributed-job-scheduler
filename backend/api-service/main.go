package main

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	loadErr := godotenv.Load()
	initLogging()
	if loadErr != nil {
		slog.Debug("config.environment_only")
	}

	recovery, err := loadRecoveryConfig()
	if err != nil {
		log.Fatal(err)
	}
	executionRecovery, err := loadExecutionRecoveryConfig()
	if err != nil {
		log.Fatal(err)
	}
	initDB()
	defer db.Close()

	initRedis()
	defer redisClient.Close()

	initMetrics()

	dispatchCtx, stopDispatch := context.WithCancel(context.Background())
	defer stopDispatch()
	dispatchDone := make(chan struct{})
	recoveryDone := make(chan struct{})
	executionRecoveryDone := make(chan struct{})
	dispatcher := &outboxDispatcher{db: db, redis: redisClient, recovery: recovery}
	go func() {
		defer close(dispatchDone)
		dispatcher.run(dispatchCtx)
	}()
	go func() { defer close(recoveryDone); dispatcher.runRecovery(dispatchCtx) }()
	go func() {
		defer close(executionRecoveryDone)
		(&executionReaper{db: db, config: executionRecovery}).run(dispatchCtx)
	}()

	address := os.Getenv("HTTP_ADDR")
	if address == "" {
		address = ":3001"
	}
	slog.Info("service.starting", "http_addr", address, "dispatch_batch", 16, "dispatch_lease_seconds", 60)
	slog.Info("delivery.recovery_started", "grace_seconds", recovery.Grace.Seconds(), "interval_seconds", recovery.Interval.Seconds(), "batch", recovery.Batch)
	slog.Info("execution.recovery_started", "interval_seconds", executionRecovery.Interval.Seconds(), "batch", executionRecovery.Batch)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", homeHandler)
	mux.HandleFunc("POST /jobs", createJobHandler)
	mux.HandleFunc("GET /jobs", getJobHandler)
	mux.HandleFunc("GET /jobs/{id}", getJobByIdHandler)
	mux.HandleFunc("PUT /jobs/{id}", updateJobHandler)
	mux.HandleFunc("POST /jobs/{id}/cancel", cancelJobHandler)
	mux.HandleFunc("GET /jobs/{id}/notification", getNotificationHandler)
	mux.HandleFunc("POST /jobs/{id}/notification/replay", replayNotificationHandler)
	mux.Handle("GET /metrics", promhttp.Handler())

	srv := &http.Server{
		Addr:              address,
		Handler:           middleware(mux),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Println("shutting down api-service...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		log.Printf("forced shutdown: %v", err)
	}
	stopDispatch()
	<-dispatchDone
	<-recoveryDone
	<-executionRecoveryDone
	log.Println("api-service stopped")
}
