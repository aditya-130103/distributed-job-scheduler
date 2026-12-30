package main

import (
	"context"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
)

func TestConsumerRestoresMissingAndDeletedGroupsWithoutRestart(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	previousDB, previousRedis := db, redisClient
	db, redisClient = pool, client
	t.Cleanup(func() { db, redisClient = previousDB, previousRedis })
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		consumeJobs(ctx, ctx, "recovery-worker", 1, leaseConfig{}, newJobExecutor(executionpolicy.DenyAll()).execute)
	}()
	defer func() { cancel(); <-done }()
	for _, loss := range []string{"initial", "group", "stream"} {
		if loss == "group" {
			if err := client.XGroupDestroy(ctx, "jobs", "workers").Err(); err != nil {
				t.Fatal(err)
			}
		}
		if loss == "stream" {
			if err := client.Del(ctx, "jobs").Err(); err != nil {
				t.Fatal(err)
			}
		}
		id := seedJob(t, pool, "pending", 0, 0)
		if err := client.XAdd(ctx, &redis.XAddArgs{Stream: "jobs", Values: map[string]any{"id": id, "attempt": 0, "schema_version": 1}}).Err(); err != nil {
			t.Fatal(err)
		}
		for {
			var status string
			if err := pool.QueryRow(ctx, "SELECT status FROM jobs WHERE id=$1", id).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if status == "completed" {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatalf("%s recovery timed out", loss)
			case <-time.After(20 * time.Millisecond):
			}
		}
	}
}
