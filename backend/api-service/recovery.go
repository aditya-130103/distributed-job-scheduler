package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	redis "github.com/redis/go-redis/v9"
)

type recoveryConfig struct {
	Grace, Interval time.Duration
	Batch           int
}

func loadRecoveryConfig() (recoveryConfig, error) {
	c := recoveryConfig{Grace: time.Minute, Interval: 10 * time.Second, Batch: 64}
	for _, setting := range []struct {
		name     string
		min, max int
		set      func(int)
	}{
		{"RECONCILE_AFTER_SECONDS", 5, 86400, func(n int) { c.Grace = time.Duration(n) * time.Second }},
		{"RECONCILE_INTERVAL_SECONDS", 1, 300, func(n int) { c.Interval = time.Duration(n) * time.Second }},
		{"RECONCILE_BATCH_SIZE", 1, 256, func(n int) { c.Batch = n }},
	} {
		if value := os.Getenv(setting.name); value != "" {
			n, err := strconv.Atoi(value)
			if err != nil || n < setting.min || n > setting.max {
				return c, fmt.Errorf("%s must be between %d and %d", setting.name, setting.min, setting.max)
			}
			setting.set(n)
		}
	}
	return c, nil
}

func (d *outboxDispatcher) recoverySettings() recoveryConfig {
	c := d.recovery
	if c.Grace <= 0 {
		c.Grace = time.Minute
	}
	if c.Interval <= 0 {
		c.Interval = 10 * time.Second
	}
	if c.Batch <= 0 {
		c.Batch = 64
	}
	return c
}

type deliveryInspection struct {
	EventID, JobID, Token string
	Receipt               *string // nil for publications made before receipt tracking
	Attempt, Version      int
	PublishedAt           time.Time
}

// A single SQL statement reserves candidates and commits before Redis I/O.
// next_check_at both expires crashed inspections and rotates healthy backlog.
func (d *outboxDispatcher) claimInspections(ctx context.Context) ([]deliveryInspection, error) {
	c := d.recoverySettings()
	rows, err := d.db.Query(ctx, `
		WITH due AS (
			SELECT o.id FROM jobs j JOIN job_outbox o
			  ON o.job_id=j.id AND o.attempt=j.retry_count AND o.topic='jobs'
			WHERE j.status='pending' AND j.execution_token IS NULL
			  AND (j.next_attempt_at IS NULL OR j.next_attempt_at<=now())
			  AND o.published_at <= now()-($1 * interval '1 millisecond')
			  AND o.next_check_at <= now()
			  AND (o.claim_until IS NULL OR o.claim_until <= now())
			ORDER BY o.next_check_at, o.id
			LIMIT $2 FOR UPDATE OF j,o SKIP LOCKED
		)
		UPDATE job_outbox o
		SET inspection_token=gen_random_uuid(), next_check_at=now()+interval '30 seconds'
		FROM due WHERE o.id=due.id
		RETURNING o.id::text, o.job_id::text, o.attempt, o.publish_attempts,
		          o.redis_message_id, o.published_at, o.inspection_token::text`, c.Grace.Milliseconds(), c.Batch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var inspections []deliveryInspection
	for rows.Next() {
		var e deliveryInspection
		if err := rows.Scan(&e.EventID, &e.JobID, &e.Attempt, &e.Version, &e.Receipt, &e.PublishedAt, &e.Token); err != nil {
			return nil, err
		}
		inspections = append(inspections, e)
	}
	return inspections, rows.Err()
}

type deliveryObservation struct {
	Reason string
	Repair bool
}

func ensureWorkerGroup(ctx context.Context, client *redis.Client) error {
	err := client.XGroupCreateMkStream(ctx, "jobs", "workers", "0").Err()
	if err != nil && strings.HasPrefix(err.Error(), "BUSYGROUP") {
		return nil
	}
	return err
}

// Redis IDs contain two unsigned numbers. String ordering is incorrect for
// IDs such as 9-0 and 10-0, or 100-2 and 100-10.
func compareStreamIDs(a, b string) (int, error) {
	parse := func(id string) ([2]uint64, error) {
		var parts [2]uint64
		words := strings.Split(id, "-")
		if len(words) != 2 {
			return parts, fmt.Errorf("invalid stream ID %q", id)
		}
		for i := range parts {
			v, err := strconv.ParseUint(words[i], 10, 64)
			if err != nil {
				return parts, err
			}
			parts[i] = v
		}
		return parts, nil
	}
	x, err := parse(a)
	if err != nil {
		return 0, err
	}
	y, err := parse(b)
	if err != nil {
		return 0, err
	}
	for i := range x {
		if x[i] < y[i] {
			return -1, nil
		}
		if x[i] > y[i] {
			return 1, nil
		}
	}
	return 0, nil
}

// Reads are bounded and pipelined, but not an atomic cross-store snapshot.
// Any failed observation is unknown, never evidence of message loss.
func (d *outboxDispatcher) inspectDeliveries(ctx context.Context, events []deliveryInspection) ([]deliveryObservation, error) {
	if err := ensureWorkerGroup(ctx, d.redis); err != nil {
		return nil, err
	}
	groups, err := d.redis.XInfoGroups(ctx, "jobs").Result()
	if err != nil {
		return nil, err
	}
	cursor := ""
	for _, group := range groups {
		if group.Name == "workers" {
			cursor = group.LastDeliveredID
		}
	}
	if cursor == "" {
		return nil, fmt.Errorf("worker group disappeared during inspection")
	}
	pipe := d.redis.Pipeline()
	entries := make([]*redis.XMessageSliceCmd, len(events))
	pending := make([]*redis.XPendingExtCmd, len(events))
	for i, e := range events {
		if e.Receipt == nil {
			continue
		}
		entries[i] = pipe.XRangeN(ctx, "jobs", *e.Receipt, *e.Receipt, 1)
		pending[i] = pipe.XPendingExt(ctx, &redis.XPendingExtArgs{Stream: "jobs", Group: "workers", Start: *e.Receipt, End: *e.Receipt, Count: 1})
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	observations := make([]deliveryObservation, len(events))
	for i, e := range events {
		if e.Receipt == nil {
			observations[i] = deliveryObservation{"legacy_receipt", true}
			continue
		}
		messages := entries[i].Val()
		if len(messages) == 0 {
			observations[i] = deliveryObservation{"missing", true}
			continue
		}
		fields := messages[0].Values
		if fields["event_id"] != e.EventID || fields["id"] != e.JobID || fields["attempt"] != strconv.Itoa(e.Attempt) || fields["schema_version"] != "1" {
			observations[i] = deliveryObservation{"identity_mismatch", true}
			continue
		}
		if pel := pending[i].Val(); len(pel) > 0 {
			if pel[0].Idle >= d.recoverySettings().Grace {
				observations[i] = deliveryObservation{"abandoned", true}
			} else {
				observations[i] = deliveryObservation{Reason: "assigned"}
			}
			continue
		}
		comparison, err := compareStreamIDs(cursor, *e.Receipt)
		if err != nil {
			return nil, err
		}
		if comparison < 0 {
			observations[i] = deliveryObservation{Reason: "unread"}
		} else {
			observations[i] = deliveryObservation{"untracked", true}
		}
	}
	return observations, nil
}

// The job lock serializes repair with claim/cancellation. Publication version,
// receipt and inspection token fence observations made before newer ownership.
func (d *outboxDispatcher) rearmDelivery(ctx context.Context, e deliveryInspection) (bool, error) {
	tx, err := d.db.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	var id string
	err = tx.QueryRow(ctx, `SELECT id::text FROM jobs
		WHERE id=$1 AND status='pending' AND retry_count=$2 AND execution_token IS NULL
		  AND (next_attempt_at IS NULL OR next_attempt_at<=clock_timestamp())
		FOR UPDATE`, e.JobID, e.Attempt).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE job_outbox
		SET published_at=NULL, available_at=GREATEST(now(),(SELECT next_attempt_at FROM jobs WHERE id=$2)), inspection_token=NULL,
		    claim_token=NULL, claim_until=NULL
		WHERE id=$1 AND job_id=$2 AND attempt=$3 AND topic='jobs'
		  AND publish_attempts=$4 AND redis_message_id IS NOT DISTINCT FROM $5::text
		  AND published_at=$6 AND inspection_token=$7
		  AND (claim_until IS NULL OR claim_until <= now())`,
		e.EventID, e.JobID, e.Attempt, e.Version, e.Receipt, e.PublishedAt, e.Token)
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (d *outboxDispatcher) finishInspection(ctx context.Context, e deliveryInspection) error {
	_, err := d.db.Exec(ctx, `UPDATE job_outbox
		SET inspection_token=NULL, next_check_at=now()+($6 * interval '1 millisecond')
		WHERE id=$1 AND inspection_token=$2 AND publish_attempts=$3
		  AND redis_message_id IS NOT DISTINCT FROM $4::text AND published_at=$5`,
		e.EventID, e.Token, e.Version, e.Receipt, e.PublishedAt, d.recoverySettings().Grace.Milliseconds())
	return err
}

// Only clean up an abandoned PEL entry AFTER its replacement obligation commits.
// Verify identity and idle time atomically in Redis in case the stream/group was
// recreated or another consumer received it since inspection. Missing tombstones
// cannot be identified safely here and are left to a future retention policy.
var acknowledgeAbandoned = redis.NewScript(`
local messages = redis.call('XRANGE', KEYS[1], ARGV[1], ARGV[1], 'COUNT', 1)
if #messages == 0 then return 0 end
local fields = {}
for i=1,#messages[1][2],2 do fields[messages[1][2][i]] = messages[1][2][i+1] end
if fields['event_id'] ~= ARGV[2] or fields['id'] ~= ARGV[3] or fields['attempt'] ~= ARGV[4] or fields['schema_version'] ~= '1' then return 0 end
local pending = redis.call('XPENDING', KEYS[1], 'workers', ARGV[1], ARGV[1], 1)
if #pending == 0 or pending[1][3] < tonumber(ARGV[5]) then return 0 end
return redis.call('XACK', KEYS[1], 'workers', ARGV[1])
`)

func (d *outboxDispatcher) reconcileOnce(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	events, err := d.claimInspections(ctx)
	if err != nil || len(events) == 0 {
		return 0, err
	}
	observations, inspectionErr := d.inspectDeliveries(ctx, events)
	var failures []error
	if inspectionErr != nil {
		failures = append(failures, inspectionErr)
	}
	repaired := 0
	for i, e := range events {
		if ctx.Err() != nil {
			return repaired, errors.Join(append(failures, ctx.Err())...)
		}
		observation := deliveryObservation{Reason: "unknown"}
		if inspectionErr == nil {
			observation = observations[i]
		}
		recoveryInspections.WithLabelValues(observation.Reason).Inc()
		logger := slog.With("job_id", e.JobID, "event_id", e.EventID, "attempt", e.Attempt,
			"publish_attempt", e.Version, "reason", observation.Reason)
		if e.Receipt != nil {
			logger = logger.With("message_id", *e.Receipt)
		}
		if observation.Repair {
			changed, err := d.rearmDelivery(ctx, e)
			if err != nil {
				failures = append(failures, err)
				continue
			}
			if changed {
				repaired++
				recoveryRepairs.WithLabelValues(observation.Reason).Inc()
				logger.Warn("delivery.rearmed")
				if observation.Reason == "abandoned" && e.Receipt != nil {
					if err := acknowledgeAbandoned.Run(ctx, d.redis, []string{"jobs"}, *e.Receipt, e.EventID, e.JobID, e.Attempt, d.recoverySettings().Grace.Milliseconds()).Err(); err != nil {
						logger.Warn("delivery.old_ack_failed", "repair_committed", true, "error", logError(err))
						failures = append(failures, err)
					}
				}
				continue
			}
			recoveryInspections.WithLabelValues("stale").Inc()
			logger.Debug("delivery.inspection_superseded")
		} else {
			logger.Debug("delivery.inspected")
		}
		if err := d.finishInspection(ctx, e); err != nil {
			failures = append(failures, err)
		}
	}
	return repaired, errors.Join(failures...)
}

func (d *outboxDispatcher) runRecovery(ctx context.Context) {
	interval := d.recoverySettings().Interval
	for ctx.Err() == nil {
		if _, err := d.reconcileOnce(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("delivery.inspection_degraded", "error", logError(err))
		}
		timer := time.NewTimer(interval + time.Duration(rand.Int64N(int64(interval/5)+1)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
