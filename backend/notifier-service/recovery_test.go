package main

import (
	"context"
	"os"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
)

// Only a disposable TEST_REDIS_ADDR: this test owns the jobs:dlq stream.
func TestNotifierRestoresGroupAndConsumesRetainedDeliveries(t *testing.T) {
	address := os.Getenv("TEST_REDIS_ADDR")
	if address == "" {
		t.Skip("set TEST_REDIS_ADDR to a disposable Redis instance")
	}
	client := redis.NewClient(&redis.Options{Addr: address, ContextTimeoutEnabled: true, MaxRetries: -1, DialTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: time.Second})
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := client.Del(ctx, "jobs:dlq").Err(); err != nil {
		t.Fatal(err)
	}
	defer client.Del(context.Background(), "jobs:dlq")
	previous := redisClient
	redisClient = client
	defer func() { redisClient = previous }()
	done := make(chan struct{})
	go func() { defer close(done); consumeDLQ(ctx, "recovery-notifier") }()
	defer func() { cancel(); <-done }()
	for _, loss := range []string{"initial", "group", "stream"} {
		if loss == "group" {
			if err := client.XGroupDestroy(ctx, "jobs:dlq", "notifiers").Err(); err != nil {
				t.Fatal(err)
			}
		}
		if loss == "stream" {
			if err := client.Del(ctx, "jobs:dlq").Err(); err != nil {
				t.Fatal(err)
			}
		}
		id, err := client.XAdd(ctx, &redis.XAddArgs{Stream: "jobs:dlq", Values: map[string]any{"id": "no-callback", "attempt": 0}}).Result()
		if err != nil {
			t.Fatal(err)
		}
		for {
			groups, err := client.XInfoGroups(ctx, "jobs:dlq").Result()
			if err == nil && len(groups) == 1 && groups[0].LastDeliveredID == id && groups[0].Pending == 0 {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s recovery timed out: %v", loss, err)
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
	// Creating an already-existing group must also succeed.
	if err := ensureConsumerGroup(ctx); err != nil {
		t.Fatal(err)
	}
}
