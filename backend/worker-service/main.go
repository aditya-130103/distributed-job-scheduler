package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/joho/godotenv"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file, reading from environment")
	}
	consumerName, err := os.Hostname()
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
	initDB()
	defer db.Close()
	initRedis()
	defer redisClient.Close()
	initMetrics()
	setupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	err = redisClient.XGroupCreateMkStream(setupCtx, "jobs", "workers", "0").Err()
	stop()
	if err != nil && !strings.HasPrefix(err.Error(), "BUSYGROUP") {
		log.Fatalf("create consumer group: %v", err)
	}

	fetchCtx, stopFetch := context.WithCancel(context.Background())
	defer stopFetch()
	workCtx, stopWork := context.WithCancel(context.Background())
	defer stopWork()
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumeJobs(fetchCtx, workCtx, consumerName, concurrency)
	}()
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(quit)
	log.Printf("worker started with %d execution slots", concurrency)
	<-quit
	stopFetch()
	log.Println("stopped fetching; draining active jobs for up to 20 seconds")
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		stopWork()
		// Unfinished claims are intentionally left visible. Automatic recovery
		// needs the subsequent worker-lease/reclaimer milestone.
		log.Println("drain deadline exceeded; unfinished claims require recovery")
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}
