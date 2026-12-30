package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

type streamCleanupConfig struct {
	Interval, Retention, DLQRetention, PendingGrace time.Duration
	Batch                                           int
}

func defaultStreamCleanupConfig() streamCleanupConfig {
	return streamCleanupConfig{Interval: time.Second, Retention: 24 * time.Hour, DLQRetention: 7 * 24 * time.Hour, PendingGrace: time.Minute, Batch: 128}
}

func loadStreamCleanupConfig() (streamCleanupConfig, error) {
	c := defaultStreamCleanupConfig()
	for _, setting := range []struct {
		name     string
		min, max int
		set      func(int)
	}{
		{"STREAM_CLEANUP_INTERVAL_SECONDS", 1, 300, func(n int) { c.Interval = time.Duration(n) * time.Second }},
		{"STREAM_CLEANUP_BATCH_SIZE", 1, 512, func(n int) { c.Batch = n }},
		{"STREAM_RETENTION_SECONDS", 60, 2592000, func(n int) { c.Retention = time.Duration(n) * time.Second }},
		{"DLQ_RETENTION_SECONDS", 60, 7776000, func(n int) { c.DLQRetention = time.Duration(n) * time.Second }},
		{"STREAM_PENDING_GRACE_SECONDS", 5, 86400, func(n int) { c.PendingGrace = time.Duration(n) * time.Second }},
	} {
		if raw := os.Getenv(setting.name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < setting.min || n > setting.max {
				return c, fmt.Errorf("%s must be between %d and %d", setting.name, setting.min, setting.max)
			}
			setting.set(n)
		}
	}
	return c, nil
}

type streamMaintainer struct {
	db            *pgxpool.Pool
	redis         *redis.Client
	config        streamCleanupConfig
	pendingCursor string
	cursors       map[string]string
}

func (m *streamMaintainer) inspectPending(ctx context.Context) error {
	start := m.pendingCursor
	if start == "" {
		start = "-"
	}
	entries, err := m.redis.XPendingExt(ctx, &redis.XPendingExtArgs{Stream: "jobs", Group: "workers", Start: start, End: "+", Count: int64(m.config.Batch)}).Result()
	if err != nil {
		if strings.HasPrefix(err.Error(), "NOGROUP") {
			m.pendingCursor = ""
			return nil
		}
		return err
	}
	m.pendingCursor = ""
	if len(entries) == m.config.Batch {
		m.pendingCursor = "(" + entries[len(entries)-1].ID
	}
	pipe := m.redis.Pipeline()
	reads := make(map[string]*redis.XMessageSliceCmd)
	for _, entry := range entries {
		if entry.Idle >= m.config.PendingGrace {
			reads[entry.ID] = pipe.XRangeN(ctx, "jobs", entry.ID, entry.ID, 1)
		}
	}
	if len(reads) == 0 {
		return nil
	}
	if _, err = pipe.Exec(ctx); err != nil {
		return err
	}
	var failures []error
	for _, entry := range entries {
		read := reads[entry.ID]
		if read == nil {
			continue
		}
		messages := read.Val()
		message := redis.XMessage{ID: entry.ID}
		reason := "missing_stream_entry"
		if len(messages) > 0 {
			message = messages[0]
			if _, _, err := parseDelivery(message.Values); err != nil {
				reason = err.Error()
			} else {
				continue
			}
		}
		if err := quarantineDelivery(ctx, m.db, m.redis, "jobs", message, reason, m.config.PendingGrace); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (m *streamMaintainer) cleanStream(ctx context.Context, stream string, retention time.Duration) error {
	now, err := m.redis.Time(ctx).Result()
	if err != nil {
		return err
	}
	if m.cursors == nil {
		m.cursors = make(map[string]string)
	}
	start := m.cursors[stream]
	if start == "" {
		start = "-"
	}
	end := fmt.Sprintf("%d-18446744073709551615", max(now.Add(-retention).UnixMilli(), 0))
	messages, err := m.redis.XRangeN(ctx, stream, start, end, int64(m.config.Batch)).Result()
	if err != nil {
		return err
	}
	m.cursors[stream] = ""
	if len(messages) == m.config.Batch {
		m.cursors[stream] = "(" + messages[len(messages)-1].ID
	}
	ids := make([]string, 0, len(messages))
	for _, message := range messages {
		if id, _, err := parseDelivery(message.Values); err == nil {
			ids = append(ids, id)
		}
	}
	terminal := make(map[string]bool)
	if len(ids) > 0 {
		rows, err := m.db.Query(ctx, `SELECT id::text FROM jobs WHERE id=ANY($1::uuid[]) AND status IN ('completed','failed','cancelled')`, ids)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			terminal[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	var failures []error
	for _, message := range messages {
		id, _, parseErr := parseDelivery(message.Values)
		if parseErr != nil {
			if err := quarantineDelivery(ctx, m.db, m.redis, stream, message, parseErr.Error(), m.config.PendingGrace); err != nil {
				failures = append(failures, err)
				continue
			}
		} else if !terminal[strings.ToLower(id)] {
			streamMaintenanceEvents.WithLabelValues(stream, "skipped").Inc()
			continue
		}
		fingerprint, err := deliveryFingerprint(message.Values)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		result, err := releaseStreamEntry.Run(ctx, m.redis, []string{stream}, message.ID, fingerprint, "delete", retention.Milliseconds(), m.config.PendingGrace.Milliseconds()).Int()
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if result == 2 {
			streamMaintenanceEvents.WithLabelValues(stream, "deleted").Inc()
			slog.Debug("stream.entry_deleted", "stream", stream, "message_id", message.ID)
		} else {
			streamMaintenanceEvents.WithLabelValues(stream, "skipped").Inc()
		}
	}
	return errors.Join(failures...)
}

func (m *streamMaintainer) runOnce(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var failures []error
	for _, task := range []struct {
		stream string
		run    func() error
	}{
		{"jobs", func() error { return m.inspectPending(ctx) }},
		{"jobs", func() error { return m.cleanStream(ctx, "jobs", m.config.Retention) }},
		{"jobs:dlq", func() error { return m.cleanStream(ctx, "jobs:dlq", m.config.DLQRetention) }},
	} {
		if err := task.run(); err != nil {
			streamMaintenanceEvents.WithLabelValues(task.stream, "error").Inc()
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (m *streamMaintainer) run(ctx context.Context) {
	for ctx.Err() == nil {
		if err := m.runOnce(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("stream.maintenance_degraded", "error", logError(err))
		}
		timer := time.NewTimer(m.config.Interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
