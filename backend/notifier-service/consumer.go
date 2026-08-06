package main

import (
	"context"
	"log"

	redis "github.com/redis/go-redis/v9"
)

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func notifyJob(values map[string]interface{}, callbackURL string, messageID string) {
	payload := WebhookPayload{
		JobID:      getString(values, "id"),
		Type:       getString(values, "type"),
		Status:     "failed",
		Error:      getString(values, "error"),
		RetryCount: getString(values, "retry_count"),
		FailedAt:   getString(values, "failed_at"),
	}

	err := sendWebhookWithRetry(callbackURL, payload)
	if err != nil {
		log.Printf("failed to notify job %s: %v", payload.JobID, err)
	}

	if err := redisClient.XAck(context.Background(), "jobs:dlq", "notifiers", messageID).Err(); err != nil {
		log.Printf("failed to XACK message %s: %v", messageID, err)
	}
}

func consumeDLQ(consumerName string) {
	for {
		streams, err := redisClient.XReadGroup(context.Background(), &redis.XReadGroupArgs{
			Group:    "notifiers",
			Consumer: consumerName,
			Streams:  []string{"jobs:dlq", ">"},
			Block:    0,
			Count:    1,
		}).Result()
		if err != nil {
			log.Printf("failed to read DLQ stream: %v", err)
			continue
		}

		for _, stream := range streams {
			for _, message := range stream.Messages {
				callbackURL := getString(message.Values, "callback_url")
				if callbackURL == "" {
					log.Printf("job %s has no callback_url, skipping webhook", getString(message.Values, "id"))
					redisClient.XAck(context.Background(), "jobs:dlq", "notifiers", message.ID)
					continue
				}
				go notifyJob(message.Values, callbackURL, message.ID)
			}
		}
	}
}
