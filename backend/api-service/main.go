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

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"github.com/joho/godotenv"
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
	authConfig, err := loadAuthConfig()
	if err != nil {
		log.Fatal(err)
	}
	executionPolicy, err = executionpolicy.LoadEnvironment()
	if err != nil {
		log.Fatal(err)
	}
	slog.Info("execution.policy_loaded", "shell_enabled", executionPolicy.ShellAllowed(), "approved_origins", len(executionPolicy.Origins()))
	signingRoots, err = webhooks.LoadEnvironment()
	if err != nil {
		log.Fatal(err)
	}
	initDB()
	defer db.Close()

	initRedis()
	defer redisClient.Close()

	var ready bool
	if err = db.QueryRow(context.Background(), "SELECT count(*)=2 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='jobs' AND column_name IN ('team_id','application_id') AND is_nullable='NO'").Scan(&ready); err != nil || !ready {
		log.Fatal("apply ownership migrations and map legacy jobs before starting API")
	}
	if err = db.QueryRow(context.Background(), "SELECT to_regclass('access_audit') IS NOT NULL").Scan(&ready); err != nil || !ready {
		log.Fatal("apply platform management migration 000009 before starting API")
	}
	if err = db.QueryRow(context.Background(), "SELECT to_regclass('webhook_signing_keys') IS NOT NULL").Scan(&ready); err != nil || !ready {
		log.Fatal("apply callback signing migration 000014 before starting API")
	}
	auth := &authServer{pool: db, config: authConfig, oidc: &oidcLogin{}}
	initMetrics()
	startPrivateMetrics()

	dispatchCtx, stopDispatch := context.WithCancel(context.Background())
	defer stopDispatch()
	go auth.cleanup(dispatchCtx)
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

	mux := newAPIMux(auth)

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
