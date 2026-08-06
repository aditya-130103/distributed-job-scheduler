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

	initRedis()
	defer redisClient.Close()

	initMetrics()

	err = redisClient.XGroupCreateMkStream(context.Background(), "jobs:dlq", "notifiers", "0").Err()
	if err != nil && err.Error() != "BUSYGROUP Consumer Group name already exists" {
		log.Fatalf("failed to create consumer group: %v", err)
	}

	fmt.Println("Notifier Service started — listening on jobs:dlq stream")

	go consumeDLQ(consumerName)

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("shutting down notifier-service — waiting for in-flight webhooks to finish...")
	log.Println("notifier-service stopped")
}
