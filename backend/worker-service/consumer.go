package main

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

type jobRunner struct {
	policy   *executionpolicy.Policy
	db       *pgxpool.Pool
	redis    *redis.Client
	execute  func(context.Context, Job) error
	consumer string
	lease    leaseConfig
}

func ensureConsumerGroup(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err := redisClient.XGroupCreateMkStream(ctx, "jobs", "workers", "0").Err()
	if err != nil && strings.HasPrefix(err.Error(), "BUSYGROUP") {
		return nil
	}
	if err == nil {
		slog.Warn("stream.group_created", "stream", "jobs", "group", "workers", "start_id", "0")
	}
	return err
}

func getString(values map[string]interface{}, key string) string {
	value, _ := values[key].(string)
	return value
}

func parseDelivery(values map[string]interface{}) (string, int, error) {
	if version := getString(values, "schema_version"); version != "" && version != "1" {
		return "", 0, errors.New("unsupported_schema")
	}
	id := getString(values, "id")
	if id == "" {
		return "", 0, errors.New("missing_job_id")
	}
	if !validDeliveryUUID(id) {
		return "", 0, errors.New("invalid_job_id")
	}
	attemptText := getString(values, "attempt")
	if attemptText == "" {
		attemptText = getString(values, "retry_count")
	} // legacy snapshots
	attempt, err := strconv.ParseInt(attemptText, 10, 32)
	if err != nil || attempt < 0 {
		return "", 0, errors.New("invalid_attempt")
	}
	return id, int(attempt), nil
}

func (runner *jobRunner) processMessage(ctx context.Context, message redis.XMessage) error {
	busySlots.Add(1)
	defer busySlots.Add(-1)
	logger := slog.With("message_id", message.ID, "consumer", runner.consumer)
	if eventID := getString(message.Values, "event_id"); validDeliveryUUID(eventID) {
		logger = logger.With("event_id", eventID)
	}
	id, attempt, err := parseDelivery(message.Values)
	if err != nil {
		quarantineCtx, stop := context.WithTimeout(ctx, 5*time.Second)
		defer stop()
		if quarantineErr := quarantineDelivery(quarantineCtx, runner.db, runner.redis, "jobs", message, err.Error(), 0); quarantineErr != nil {
			streamMaintenanceEvents.WithLabelValues("jobs", "error").Inc()
			logger.Error("delivery.quarantine_failed", "reason", err.Error(), "error", logError(quarantineErr), "acknowledged", false)
			return quarantineErr
		}
		return nil
	}
	logger = logger.With("job_id", id, "attempt", attempt)
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	job, err := runner.claimJob(claimCtx, id, attempt)
	cancel()
	if err != nil {
		if err == errAttemptNotDue {
			logger.Warn("job.claim_deferred", "reason", "attempt_not_due", "acknowledged", false)
			return err
		}
		logger.Error("job.claim_failed", "error", logError(err), "acknowledged", false)
		return err
	}
	if job != nil {
		if !time.Now().Before(job.LeaseUntil) {
			return errExecutionLeaseLost
		}
		ownedCtx, stopGuard := runner.guardLease(ctx, *job)
		defer stopGuard()
		logger = logger.With("job_type", job.Type, "execution_token", job.ExecutionToken)
		logger.Info("job.started", "timeout_seconds", job.TimeoutSeconds, "max_retries", job.MaxRetries,
			"job_age_ms", time.Since(job.CreatedAt).Milliseconds())
		taskCtx, stopTask := context.WithDeadline(ownedCtx, job.TaskUntil)
		started := time.Now()
		execErr := runner.execute(taskCtx, *job)
		duration := time.Since(started)
		jobExecutionDuration.WithLabelValues(metricJobType(job.Type)).Observe(duration.Seconds())
		stopTask()
		if ownedCtx.Err() != nil {
			return context.Cause(ownedCtx)
		}
		if executionpolicy.IsViolation(execErr) {
			logger.Warn("job.execution_blocked", "reason", executionpolicy.Reason(execErr))
		}
		if execErr != nil {
			decision := classifyFailure(execErr)
			logger.Warn("job.execution_failed", "duration_ms", duration.Milliseconds(), "error", decision.reason, "retryable", decision.retryable, "http_status", decision.httpStatus)
		}
		finishCtx, stop := context.WithTimeout(ownedCtx, 5*time.Second)
		err = runner.finishJob(finishCtx, *job, execErr)
		stop()
		stopGuard()
		if err != nil {
			logger.Error("job.outcome_commit_failed", "error", logError(err), "acknowledged", false,
				"execution_succeeded", execErr == nil, "recovery", "execution_lease_expiry")
			return err
		} // Do not acknowledge an uncommitted outcome.
		if execErr != nil {
			if job.RetryCount >= job.MaxRetries || !classifyFailure(execErr).retryable {
				logger.Warn("job.failed", "status", "failed", "duration_ms", duration.Milliseconds(), "dlq_outbox_committed", true)
			}
		} else {
			logger.Info("job.completed", "status", "completed", "duration_ms", duration.Milliseconds())
		}
	} else {
		logger.Info("delivery.skipped", "reason", "no_execution_required")
	}
	ackCtx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	acked, err := runner.redis.XAck(ackCtx, "jobs", "workers", message.ID).Result()
	if err != nil {
		logger.Error("delivery.ack_failed", "error", logError(err), "outcome_handled", true)
	} else {
		logger.Info("delivery.acknowledged", "newly_acknowledged", acked == 1)
	}
	return err
}

// Each slot reads only when its previous execution has finished. A read uses a
// finite block so shutdown can stop admission while active slots drain.
func consumeJobs(fetchCtx, workCtx context.Context, consumerName string, concurrency int, lease leaseConfig, execute func(context.Context, Job) error, policies ...*executionpolicy.Policy) {
	totalSlots.Store(int32(concurrency))
	runner := &jobRunner{db: db, redis: redisClient, execute: execute, consumer: consumerName, lease: lease}
	if len(policies) > 0 {
		runner.policy = policies[0]
	}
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
					slog.Error("stream.read_failed", "consumer", consumerName, "stream", "jobs", "error", logError(err))
					if strings.HasPrefix(err.Error(), "NOGROUP") {
						if restoreErr := ensureConsumerGroup(fetchCtx); restoreErr != nil {
							slog.Warn("stream.group_restore_failed", "stream", "jobs", "error", logError(restoreErr))
						}
					}
					select {
					case <-fetchCtx.Done():
						return
					case <-time.After(time.Second/2 + time.Duration(rand.Int64N(int64(time.Second)))):
					}
					continue
				}
				for _, stream := range streams {
					for _, message := range stream.Messages {
						if err := runner.processMessage(workCtx, message); err != nil {
							slog.Debug("delivery.pending", "message_id", message.ID, "consumer", consumerName)
						}
					}
				}
			}
		}()
	}
	slots.Wait()
}
