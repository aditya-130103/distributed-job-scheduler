package main

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

type jobRunner struct {
	db      *pgxpool.Pool
	redis   *redis.Client
	execute func(context.Context, Job) error
}

func getString(values map[string]interface{}, key string) string {
	value, _ := values[key].(string)
	return value
}

func parseDelivery(values map[string]interface{}) (string, int, error) {
	if version := getString(values, "schema_version"); version != "" && version != "1" {
		return "", 0, fmt.Errorf("unsupported delivery schema %q", version)
	}
	id := getString(values, "id")
	if id == "" {
		return "", 0, fmt.Errorf("delivery has no job id")
	}
	attemptText := getString(values, "attempt")
	if attemptText == "" {
		attemptText = getString(values, "retry_count")
	} // legacy snapshots
	attempt, err := strconv.Atoi(attemptText)
	if err != nil || attempt < 0 {
		return "", 0, fmt.Errorf("invalid delivery attempt %q", attemptText)
	}
	return id, attempt, nil
}

func (runner *jobRunner) processMessage(ctx context.Context, message redis.XMessage) error {
	id, attempt, err := parseDelivery(message.Values)
	if err != nil {
		return err
	}
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	job, err := runner.claimJob(claimCtx, id, attempt)
	cancel()
	if err != nil {
		return err
	}
	if job != nil {
		started := time.Now()
		execErr := runner.execute(ctx, *job)
		finishCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		err = runner.finishJob(finishCtx, *job, execErr)
		stop()
		if err != nil {
			return err
		} // Do not acknowledge an uncommitted outcome.
		jobDurationSeconds.WithLabelValues(job.Type).Observe(time.Since(started).Seconds())
		if execErr != nil {
			jobsFailedTotal.WithLabelValues(job.Type).Inc()
		} else {
			jobsProcessedTotal.WithLabelValues(job.Type).Inc()
		}
	}
	ackCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	return runner.redis.XAck(ackCtx, "jobs", "workers", message.ID).Err()
}

// Each slot reads only when its previous execution has finished. A read uses a
// finite block so shutdown can stop admission while active slots drain.
func consumeJobs(fetchCtx, workCtx context.Context, consumerName string, concurrency int) {
	runner := &jobRunner{db: db, redis: redisClient, execute: executeJob}
	var slots sync.WaitGroup
	for i := 0; i < concurrency; i++ {
		slots.Add(1)
		go func() {
			defer slots.Done()
			for fetchCtx.Err() == nil {
				streams, err := redisClient.XReadGroup(fetchCtx, &redis.XReadGroupArgs{
					Group: "workers", Consumer: consumerName, Streams: []string{"jobs", ">"},
					Block: time.Second, Count: 1,
				}).Result()
				// Drain any entry already returned by Redis even if stopFetch
				// raced with the read; it is now a delivered pending entry.
				if err != nil && fetchCtx.Err() != nil {
					return
				}
				if err == redis.Nil {
					continue
				}
				if err != nil {
					log.Printf("failed to read stream: %v", err)
					select {
					case <-fetchCtx.Done():
						return
					case <-time.After(time.Second):
					}
					continue
				}
				for _, stream := range streams {
					for _, message := range stream.Messages {
						if err := runner.processMessage(workCtx, message); err != nil {
							log.Printf("delivery %s remains pending: %v", message.ID, err)
						}
					}
				}
			}
		}()
	}
	slots.Wait()
}
