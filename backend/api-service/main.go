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

	fmt.Println("Starting API Service")
	fmt.Println("API Service is running on http://localhost:3001")

	mux := http.NewServeMux()
	mux.HandleFunc("GET /", homeHandler)
	mux.HandleFunc("POST /jobs", createJobHandler)
	mux.HandleFunc("GET /jobs", getJobHandler)
	mux.HandleFunc("GET /jobs/{id}", getJobByIdHandler)
	mux.HandleFunc("PUT /jobs/{id}", updateJobHandler)
	mux.HandleFunc("POST /jobs/{id}/cancel", cancelJobHandler)
	mux.Handle("GET /metrics", promhttp.Handler())

	srv := &http.Server{
		Addr:    ":3001",
		Handler: middleware(mux),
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
		log.Fatalf("forced shutdown: %v", err)
	}
	log.Println("api-service stopped")
}
