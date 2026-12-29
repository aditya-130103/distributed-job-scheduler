package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	redis "github.com/redis/go-redis/v9"
)

func getString(m map[string]interface{}, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func notifyJob(values map[string]interface{}, callbackURL string, messageID string) {
	logger := slog.With("job_id", getString(values, "id"), "event_id", getString(values, "event_id"), "message_id", messageID)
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
		logger.Error("callback.delivery_abandoned", "error", logError(err), "durable_retry", false)
	}

	if ackErr := redisClient.XAck(context.Background(), "jobs:dlq", "notifiers", messageID).Err(); ackErr != nil {
		logger.Error("dlq.ack_failed", "error", logError(ackErr), "callback_delivered", err == nil)
	} else {
		logger.Info("dlq.acknowledged", "callback_delivered", err == nil)
	}
}

func ensureConsumerGroup(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := redisClient.XGroupCreateMkStream(ctx, "jobs:dlq", "notifiers", "0").Err()
	if err != nil && strings.HasPrefix(err.Error(), "BUSYGROUP") {
		return nil
	}
	if err == nil {
		slog.Warn("stream.group_created", "stream", "jobs:dlq", "group", "notifiers", "start_id", "0")
	}
	return err
}

func consumeDLQ(ctx context.Context, consumerName string) {
	for ctx.Err() == nil {
		streams, err := redisClient.XReadGroup(ctx, &redis.XReadGroupArgs{
			Group:    "notifiers",
			Consumer: consumerName,
			Streams:  []string{"jobs:dlq", ">"},
			Block:    time.Second,
			Count:    1,
		}).Result()
		if ctx.Err() != nil {
			return
		}
		if err == redis.Nil {
			continue
		}
		if err != nil {
			slog.Error("stream.read_failed", "stream", "jobs:dlq", "consumer", consumerName, "error", logError(err))
			if strings.HasPrefix(err.Error(), "NOGROUP") {
				if restoreErr := ensureConsumerGroup(ctx); restoreErr != nil {
					slog.Warn("stream.group_restore_failed", "stream", "jobs:dlq", "error", logError(restoreErr))
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			continue
		}

		for _, stream := range streams {
			for _, message := range stream.Messages {
				logger := slog.With("job_id", getString(message.Values, "id"), "event_id", getString(message.Values, "event_id"), "message_id", message.ID)
				logger.Info("dlq.received", "consumer", consumerName)
				callbackURL := getString(message.Values, "callback_url")
				if callbackURL == "" {
					logger.Info("callback.skipped", "reason", "no_callback_configured")
					if err := redisClient.XAck(context.Background(), "jobs:dlq", "notifiers", message.ID).Err(); err != nil {
						logger.Error("dlq.ack_failed", "error", logError(err))
					} else {
						logger.Info("dlq.acknowledged", "callback_delivered", false)
					}
					continue
				}
				go notifyJob(message.Values, callbackURL, message.ID)
			}
		}
	}
}
