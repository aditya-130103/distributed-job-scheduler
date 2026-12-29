package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file, reading from environment")
	}

	initDB()
	defer db.Close()

	initRedis()
	defer redisClient.Close()

	initMetrics()

	dispatchCtx, stopDispatch := context.WithCancel(context.Background())
	defer stopDispatch()
	dispatchDone := make(chan struct{})
	go func() {
		defer close(dispatchDone)
		(&outboxDispatcher{db: db, redis: redisClient}).run(dispatchCtx)
	}()

	fmt.Println("Starting API Service")
	address := os.Getenv("HTTP_ADDR")
	if address == "" {
		address = ":3001"
	}
	log.Printf("API Service listening on %s", address)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", homeHandler)
	mux.HandleFunc("POST /jobs", createJobHandler)
	mux.HandleFunc("GET /jobs", getJobHandler)
	mux.HandleFunc("GET /jobs/{id}", getJobByIdHandler)
	mux.HandleFunc("PUT /jobs/{id}", updateJobHandler)
	mux.HandleFunc("POST /jobs/{id}/cancel", cancelJobHandler)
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
	log.Println("api-service stopped")
}
