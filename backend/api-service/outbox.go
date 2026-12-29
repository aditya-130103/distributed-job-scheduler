package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

type outboxEvent struct {
	ID, JobID, Topic, ClaimToken string
	Attempt, PublishAttempts     int
	Payload                      []byte
}

type outboxDispatcher struct {
	db       *pgxpool.Pool
	redis    *redis.Client
	recovery recoveryConfig
}

// claimEvents commits ownership before any network call to Redis. An expired
// claim is replayable; the token fences updates from an older dispatcher.
func (d *outboxDispatcher) claimEvents(ctx context.Context) ([]outboxEvent, error) {
	rows, err := d.db.Query(ctx, `
        WITH ready AS (
            SELECT id FROM job_outbox
            WHERE published_at IS NULL AND available_at <= now()
              AND (claim_until IS NULL OR claim_until <= now())
            ORDER BY available_at, created_at, id
            LIMIT 16 FOR UPDATE SKIP LOCKED
        )
        UPDATE job_outbox AS o
        SET claim_token=gen_random_uuid(), claim_until=now()+interval '60 seconds',
            publish_attempts=o.publish_attempts+1
        FROM ready WHERE o.id=ready.id
        RETURNING o.id::text, o.job_id::text, o.attempt, o.topic, o.payload,
                  o.claim_token::text, o.publish_attempts`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []outboxEvent
	for rows.Next() {
		var e outboxEvent
		if err := rows.Scan(&e.ID, &e.JobID, &e.Attempt, &e.Topic, &e.Payload, &e.ClaimToken, &e.PublishAttempts); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

func (d *outboxDispatcher) publish(ctx context.Context, e outboxEvent) (string, error) {
	fields := map[string]string{}
	if err := json.Unmarshal(e.Payload, &fields); err != nil {
		return "", fmt.Errorf("decode outbox payload: %w", err)
	}
	values := make(map[string]any, len(fields)+4)
	for k, v := range fields {
		values[k] = v
	}
	values["event_id"] = e.ID
	values["id"] = e.JobID
	values["attempt"] = e.Attempt
	values["schema_version"] = "1"
	// Never trim undelivered work by an arbitrary stream length. Retention must
	// be coordinated with consumer progress and durable-state reconciliation.
	messageID, err := d.redis.XAdd(ctx, &redis.XAddArgs{Stream: e.Topic, Values: values}).Result()
	if err == nil {
		slog.Info("outbox.published", "job_id", e.JobID, "event_id", e.ID, "attempt", e.Attempt,
			"stream", e.Topic, "message_id", messageID, "publish_attempt", e.PublishAttempts)
	}
	return messageID, err
}

func publicationBackoff(attempt int) time.Duration {
	ceiling := min(time.Second*time.Duration(1<<min(max(attempt-1, 0), 6)), time.Minute)
	return ceiling/2 + time.Duration(rand.Int64N(int64(ceiling/2)+1))
}

func (d *outboxDispatcher) finishPublication(ctx context.Context, e outboxEvent, messageID string, publishErr error) error {
	if publishErr == nil {
		if messageID == "" {
			return fmt.Errorf("cannot confirm publication without a Redis receipt")
		}
		tag, err := d.db.Exec(ctx, `UPDATE job_outbox
            SET published_at=now(), redis_message_id=$3,
                next_check_at=now()+($4 * interval '1 millisecond'), inspection_token=NULL,
                claim_token=NULL, claim_until=NULL, last_error=NULL
            WHERE id=$1 AND claim_token=$2 AND published_at IS NULL`,
			e.ID, e.ClaimToken, messageID, d.recoverySettings().Grace.Milliseconds())
		if err == nil {
			if tag.RowsAffected() == 1 {
				slog.Debug("outbox.confirmed", "job_id", e.JobID, "event_id", e.ID)
			} else {
				slog.Warn("outbox.confirmation_superseded", "job_id", e.JobID, "event_id", e.ID)
			}
		}
		return err
	}
	delay := publicationBackoff(e.PublishAttempts)
	tag, err := d.db.Exec(ctx, `UPDATE job_outbox
        SET available_at=now()+($3 * interval '1 millisecond'), last_error=$4,
            claim_token=NULL, claim_until=NULL
        WHERE id=$1 AND claim_token=$2 AND published_at IS NULL`,
		e.ID, e.ClaimToken, delay.Milliseconds(), publishErr.Error())
	if err == nil && tag.RowsAffected() == 1 {
		slog.Warn("outbox.retry_scheduled", "job_id", e.JobID, "event_id", e.ID, "attempt", e.Attempt,
			"stream", e.Topic, "publish_attempt", e.PublishAttempts, "retry_delay_ms", delay.Milliseconds(), "error", logError(publishErr))
	}
	return err
}

func (d *outboxDispatcher) dispatchOnce(ctx context.Context) (int, error) {
	claimCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	events, err := d.claimEvents(claimCtx)
	cancel()
	if err != nil {
		slog.Error("outbox.claim_failed", "error", logError(err))
		return 0, err
	}
	var failures []error
	for _, e := range events {
		slog.Debug("outbox.claimed", "job_id", e.JobID, "event_id", e.ID, "attempt", e.Attempt, "publish_attempt", e.PublishAttempts)
		if err := ctx.Err(); err != nil {
			return len(events), err
		}
		publishCtx, stop := context.WithTimeout(ctx, 2*time.Second)
		messageID, publishErr := d.publish(publishCtx, e)
		stop()
		if publishErr != nil {
			slog.Warn("outbox.publish_failed", "job_id", e.JobID, "event_id", e.ID, "attempt", e.Attempt,
				"stream", e.Topic, "error", logError(publishErr))
			outboxPublishFailuresTotal.Inc()
			failures = append(failures, fmt.Errorf("publish event %s: %w", e.ID, publishErr))
		} else {
			outboxPublishedTotal.Inc()
		}
		finishCtx, stop := context.WithTimeout(ctx, 2*time.Second)
		finishErr := d.finishPublication(finishCtx, e, messageID, publishErr)
		stop()
		if finishErr != nil {
			slog.Error("outbox.record_failed", "job_id", e.JobID, "event_id", e.ID,
				"publication_may_replay", true, "error", logError(finishErr))
			failures = append(failures, fmt.Errorf("record event %s: %w", e.ID, finishErr))
		}
	}
	return len(events), errors.Join(failures...)
}

func (d *outboxDispatcher) observeBacklog(ctx context.Context) {
	var count int64
	var age float64
	err := d.db.QueryRow(ctx, `SELECT count(*),
        COALESCE(EXTRACT(EPOCH FROM (now()-min(created_at))), 0)::double precision
        FROM job_outbox WHERE published_at IS NULL`).Scan(&count, &age)
	if err != nil {
		slog.Error("outbox.backlog_query_failed", "error", logError(err))
		return
	}
	outboxPending.Set(float64(count))
	outboxOldestAge.Set(max(age, 0))
}

func (d *outboxDispatcher) run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		count, err := d.dispatchOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("outbox.dispatch_degraded", "claimed_events", count, "retryable", true)
		}
		statsCtx, stop := context.WithTimeout(ctx, 2*time.Second)
		d.observeBacklog(statsCtx)
		stop()
		if count == 16 && err == nil {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
