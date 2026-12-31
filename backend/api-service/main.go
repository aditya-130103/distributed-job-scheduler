package main

import (
	"context"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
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
	initDB(signalCtx)
	defer db.Close()

	initRedis()
	defer redisClient.Close()

	setupCtx, stopSetup := context.WithTimeout(signalCtx, 5*time.Second)
	defer stopSetup()
	var ready bool
	if err = db.QueryRow(setupCtx, "SELECT count(*)=2 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='jobs' AND column_name IN ('team_id','application_id') AND is_nullable='NO'").Scan(&ready); err != nil || !ready {
		log.Fatal("apply ownership migrations and map legacy jobs before starting API")
	}
	if err = db.QueryRow(setupCtx, "SELECT to_regclass('access_audit') IS NOT NULL").Scan(&ready); err != nil || !ready {
		log.Fatal("apply platform management migration 000009 before starting API")
	}
	if err = db.QueryRow(setupCtx, "SELECT to_regclass('webhook_signing_keys') IS NOT NULL").Scan(&ready); err != nil || !ready {
		log.Fatal("apply callback signing migration 000014 before starting API")
	}
	auth := &authServer{pool: db, config: authConfig, oidc: &oidcLogin{}}
	initMetrics()
	registerPoolMetrics(db)
	health := servicehealth.New(db.Ping)
	metricsAddress := os.Getenv("METRICS_ADDR")
	if metricsAddress == "" {
		metricsAddress = ":9090"
	}
	private, err := health.Listen(metricsAddress, promhttp.Handler())
	if err != nil {
		log.Fatal("private listener unavailable: ", logError(err))
	}
	defer private.Close()
	if signalCtx.Err() != nil {
		return
	}

	dispatchCtx, stopDispatch := context.WithCancel(context.Background())
	defer stopDispatch()
	var background sync.WaitGroup
	dispatcher := &outboxDispatcher{db: db, redis: redisClient, recovery: recovery}
	for _, run := range []func(context.Context){runBacklogMetrics, auth.cleanup, dispatcher.run, dispatcher.runRecovery,
		(&executionReaper{db: db, config: executionRecovery}).run} {
		background.Add(1)
		go func() { defer background.Done(); run(dispatchCtx) }()
	}
	backgroundDone := make(chan struct{})
	go func() { background.Wait(); close(backgroundDone) }()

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
		Handler:           health.Admit(middleware(mux)),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	listener, err := net.Listen("tcp", address)
	if err != nil {
		log.Fatal("public listener unavailable: ", logError(err))
	}
	publicDone := make(chan error, 1)
	go func() { publicDone <- srv.Serve(listener) }()
	health.Started()
	slog.Info("service.started", "http_addr", address, "metrics_addr", metricsAddress)
	select {
	case <-signalCtx.Done():
	case err = <-publicDone:
		slog.Error("http.listener_failed", "error", logError(err))
	case err = <-private.Done:
		slog.Error("health.listener_failed", "error", logError(err))
	}
	health.Drain()
	// Leave this armed through deferred pool cleanup; main exit ends the timer.
	time.AfterFunc(35*time.Second, func() { slog.Error("service.shutdown_deadline"); os.Exit(1) })
	slog.Info("service.draining", "drain_seconds", 10)
	stopDispatch()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		slog.Warn("service.drain_expired", "active_requests_cancelled", true)
		_ = srv.Close()
	}
	if !servicehealth.Wait(backgroundDone, 6*time.Second) {
		slog.Warn("service.background_shutdown_incomplete")
	}
	slog.Info("service.stopped")
}
