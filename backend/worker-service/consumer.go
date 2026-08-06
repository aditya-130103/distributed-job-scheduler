package main

import (
	"context"
	"encoding/json"
	"log"
	"strconv"

	redis "github.com/redis/go-redis/v9"
)

func parseJobFromMessage(values map[string]interface{}) Job {
	job := Job{
		ID:      getString(values, "id"),
		Type:    getString(values, "type"),
		Status:  getString(values, "status"),
		Payload: json.RawMessage(getString(values, "payload")),
	}
	job.MaxRetries, _ = strconv.Atoi(getString(values, "max_retries"))
	job.RetryCount, _ = strconv.Atoi(getString(values, "retry_count"))
	job.TimeoutSeconds, _ = strconv.Atoi(getString(values, "timeout_seconds"))
	job.CallbackURL = getString(values, "callback_url")
	return job
}

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func consumeJobs(consumerName string) {
	for {
		streams, err := redisClient.XReadGroup(context.Background(), &redis.XReadGroupArgs{
			Group:    "workers",
			Consumer: consumerName,
			Streams:  []string{"jobs", ">"},
			Block:    0,
			Count:    1,
		}).Result()
		if err != nil {
			log.Printf("failed to read stream: %v", err)
			continue
		}

		for _, stream := range streams {
			for _, message := range stream.Messages {
				job := parseJobFromMessage(message.Values)
				go jobExecuter(&job, message.ID)
			}
		}
	}
}
