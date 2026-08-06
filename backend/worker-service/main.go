package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/joho/godotenv"
)

func main() {
	if err := godotenv.Load(); err != nil {
		log.Println("no .env file, reading from environment")
	}

	consumerName, err := os.Hostname()
	if err != nil {
		log.Fatalf("Error getting hostname: %v", err)
	}

	initDB()
	defer db.Close()

	initRedis()
	defer redisClient.Close()

	initMetrics()

	err = redisClient.XGroupCreateMkStream(context.Background(), "jobs", "workers", "0").Err()
	if err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
		log.Fatalf("failed to create consumer group: %v", err)
	}

	fmt.Println("Worker Service started — listening on Redis stream")

	ctx, cancel := context.WithCancel(context.Background())

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)

	go consumeJobs(consumerName)

	<-quit
	log.Println("shutting down worker-service — waiting for in-flight jobs to finish...")
	cancel()
	_ = ctx
	log.Println("worker-service stopped")
}
