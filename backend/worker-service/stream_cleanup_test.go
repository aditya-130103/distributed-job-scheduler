package main

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
)

func addCleanupMessage(t *testing.T, client *redis.Client, stream, receipt string, fields map[string]interface{}) redis.XMessage {
	t.Helper()
	id, err := client.XAdd(context.Background(), &redis.XAddArgs{Stream: stream, ID: receipt, Values: fields}).Result()
	if err != nil {
		t.Fatal(err)
	}
	messages, err := client.XRangeN(context.Background(), stream, id, id, 1).Result()
	if err != nil || len(messages) != 1 {
		t.Fatalf("read added entry: %v %v", messages, err)
	}
	return messages[0]
}
func cleanupFields(id string) map[string]interface{} {
	return map[string]interface{}{"id": id, "attempt": "0", "schema_version": "1"}
}
func readCleanupGroup(t *testing.T, client *redis.Client, stream, group string, count int64) {
	t.Helper()
	err := client.XGroupCreateMkStream(context.Background(), stream, group, "0").Err()
	if err != nil && !strings.HasPrefix(err.Error(), "BUSYGROUP") {
		t.Fatal(err)
	}
	if _, err := client.XReadGroup(context.Background(), &redis.XReadGroupArgs{Group: group, Consumer: "fixture-worker", Streams: []string{stream, ">"}, Count: count, Block: -1}).Result(); err != nil {
		t.Fatal(err)
	}
}
func assertStreamEntry(t *testing.T, client *redis.Client, stream, id string, want bool) {
	t.Helper()
	entries, err := client.XRangeN(context.Background(), stream, id, id, 1).Result()
	if err != nil || (len(entries) > 0) != want {
		t.Fatalf("entry %s/%s exists=%v want=%v err=%v", stream, id, len(entries) > 0, want, err)
	}
}
func cleanupConfig() streamCleanupConfig {
	c := defaultStreamCleanupConfig()
	c.PendingGrace = 0
	return c
}

func TestStreamCleanupProtectsOutstandingUnreadAndRecentWork(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	var receipts []string
	for i, status := range []string{"completed", "failed", "cancelled", "pending", "running", "pending", "completed"} {
		id := seedJob(t, pool, status, 0, 1)
		if i == 5 {
			if _, err := pool.Exec(ctx, "UPDATE jobs SET next_attempt_at=clock_timestamp()+interval '1 hour',deferred_reason='circuit_open' WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
		}
		message := addCleanupMessage(t, client, "jobs", "1000-"+string(rune('0'+i)), cleanupFields(id))
		receipts = append(receipts, message.ID)
	}
	readCleanupGroup(t, client, "jobs", "workers", 6) // Last old entry remains unread.
	recent := addCleanupMessage(t, client, "jobs", "*", cleanupFields(seedJob(t, pool, "completed", 0, 0)))
	maintainer := &streamMaintainer{db: pool, redis: client, config: cleanupConfig()}
	if err := maintainer.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	for i, id := range receipts {
		assertStreamEntry(t, client, "jobs", id, i >= 3)
	}
	assertStreamEntry(t, client, "jobs", recent.ID, true)
	assertPending(t, client, 3)
	var jobs int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM jobs").Scan(&jobs); err != nil || jobs != 8 {
		t.Fatalf("durable jobs=%d %v", jobs, err)
	}
}

func TestCleanupRespectsOtherGroupsAndGroupReset(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	message := addCleanupMessage(t, client, "jobs", "1000-0", cleanupFields(seedJob(t, pool, "completed", 0, 0)))
	readCleanupGroup(t, client, "jobs", "workers", 1)
	if err := client.XGroupCreate(ctx, "jobs", "observer", "0").Err(); err != nil {
		t.Fatal(err)
	}
	m := &streamMaintainer{db: pool, redis: client, config: cleanupConfig()}
	if err := m.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", message.ID, true) // Other group has not read it.
	readCleanupGroup(t, client, "jobs", "observer", 1)
	if err := m.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", message.ID, true) // Other group still owns it.
	if err := client.XAck(ctx, "jobs", "observer", message.ID).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.XGroupSetID(ctx, "jobs", "workers", "0").Err(); err != nil {
		t.Fatal(err)
	}
	if err := m.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", message.ID, true) // Reset group must see it again.
	if err := client.XGroupSetID(ctx, "jobs", "workers", message.ID).Err(); err != nil {
		t.Fatal(err)
	}
	if err := m.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", message.ID, false)
}

func TestCleanupCursorPassesProtectedEntriesAndDLQRetention(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	pending := seedJob(t, pool, "pending", 0, 1)
	for _, receipt := range []string{"1000-0", "1000-1"} {
		addCleanupMessage(t, client, "jobs", receipt, cleanupFields(pending))
	}
	terminal := seedJob(t, pool, "failed", 0, 0)
	old := addCleanupMessage(t, client, "jobs", "1000-2", cleanupFields(terminal))
	readCleanupGroup(t, client, "jobs", "workers", 3)
	dlq := addCleanupMessage(t, client, "jobs:dlq", "1000-0", cleanupFields(terminal))
	config := cleanupConfig()
	config.Batch = 2
	m := &streamMaintainer{db: pool, redis: client, config: config}
	if err := m.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", old.ID, true)
	assertStreamEntry(t, client, "jobs:dlq", dlq.ID, false)
	if err := m.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", old.ID, false)
	if err := (&streamMaintainer{db: pool, redis: client, config: config}).runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", "1000-0", true)
}

func TestMalformedDeliveryQuarantineIsDurableAndRedacted(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	id := seedJob(t, pool, "pending", 0, 1)
	fields := cleanupFields(id)
	fields["attempt"] = "invalid-secret-value"
	fields["payload"] = "secret-job-payload"
	message := addCleanupMessage(t, client, "jobs", "1000-0", fields)
	readCleanupGroup(t, client, "jobs", "workers", 1)
	runner := &jobRunner{db: pool, redis: client, execute: func(context.Context, Job) error { t.Error("invalid delivery executed"); return nil }}
	if err := runner.processMessage(ctx, message); err != nil {
		t.Fatal(err)
	}
	assertPending(t, client, 0)
	assertStreamEntry(t, client, "jobs", message.ID, true)
	if err := runner.processMessage(ctx, message); err != nil {
		t.Fatal(err)
	}
	var records int
	var record string
	if err := pool.QueryRow(ctx, "SELECT count(*),min(row_to_json(q)::text) FROM stream_quarantine q").Scan(&records, &record); err != nil || records != 1 {
		t.Fatalf("quarantine count=%d %v", records, err)
	}
	if strings.Contains(record, "secret") || !strings.Contains(record, "invalid_attempt") {
		t.Fatalf("unexpected metadata: %s", record)
	}
	if err := (&streamMaintainer{db: pool, redis: client, config: cleanupConfig()}).runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", message.ID, false)
	var unchanged bool
	if err := pool.QueryRow(ctx, "SELECT status='pending' AND retry_count=0 FROM jobs WHERE id=$1", id).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("job mutated: %v %v", unchanged, err)
	}
}

func TestQuarantineFailureAndRestartGapLeaveRecoverableTracking(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	message := addCleanupMessage(t, client, "jobs", "1000-0", map[string]interface{}{"id": "bad"})
	readCleanupGroup(t, client, "jobs", "workers", 1)
	if _, err := pool.Exec(ctx, "ALTER TABLE stream_quarantine ADD CONSTRAINT reject_quarantine CHECK(field_count<0)"); err != nil {
		t.Fatal(err)
	}
	runner := &jobRunner{db: pool, redis: client}
	if err := runner.processMessage(ctx, message); err == nil {
		t.Fatal("quarantine failure ignored")
	}
	assertPending(t, client, 1)
	if _, err := pool.Exec(ctx, "ALTER TABLE stream_quarantine DROP CONSTRAINT reject_quarantine"); err != nil {
		t.Fatal(err)
	}
	closed := redis.NewClient(&redis.Options{Addr: client.Options().Addr})
	_ = closed.Close()
	if err := quarantineDelivery(ctx, pool, closed, "jobs", message, "invalid_job_id", 0); err == nil {
		t.Fatal("ack failure ignored")
	}
	assertPending(t, client, 1)
	// A fresh maintainer represents restart after DB commit but before ack.
	if err := (&streamMaintainer{db: pool, redis: client, config: cleanupConfig()}).runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertPending(t, client, 0)
	var records int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM stream_quarantine").Scan(&records); err != nil || records != 1 {
		t.Fatalf("duplicate evidence: %d %v", records, err)
	}
}

func TestSnapshotGuardsProtectRecreatedStreamsAndMissingBodies(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	message := addCleanupMessage(t, client, "jobs", "1000-0", map[string]interface{}{"id": "bad"})
	readCleanupGroup(t, client, "jobs", "workers", 1)
	fingerprint, err := deliveryFingerprint(message.Values)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Del(ctx, "jobs").Err(); err != nil {
		t.Fatal(err)
	}
	newMessage := addCleanupMessage(t, client, "jobs", message.ID, cleanupFields(seedJob(t, pool, "pending", 0, 0)))
	readCleanupGroup(t, client, "jobs", "workers", 1)
	if n, err := releaseStreamEntry.Run(ctx, client, []string{"jobs"}, message.ID, fingerprint, "delete", 1, 0).Int(); err != nil || n != 0 {
		t.Fatalf("stale snapshot applied: %d %v", n, err)
	}
	assertPending(t, client, 1)
	assertStreamEntry(t, client, "jobs", message.ID, true)
	if err := quarantineDelivery(ctx, pool, client, "jobs", redis.XMessage{ID: newMessage.ID}, "missing_stream_entry", 0); err != nil {
		t.Fatal(err)
	}
	assertPending(t, client, 1) // An old absence observation cannot ACK a new body.
	if err := client.XDel(ctx, "jobs", message.ID).Err(); err != nil {
		t.Fatal(err)
	}
	if err := (&streamMaintainer{db: pool, redis: client, config: cleanupConfig()}).runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertPending(t, client, 0)
}

func TestConcurrentCleanersAndDatabaseFailure(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	message := addCleanupMessage(t, client, "jobs", "1000-0", cleanupFields(seedJob(t, pool, "completed", 0, 0)))
	readCleanupGroup(t, client, "jobs", "workers", 1)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- (&streamMaintainer{db: pool, redis: client, config: cleanupConfig()}).runOnce(ctx)
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	assertStreamEntry(t, client, "jobs", message.ID, false)
	assertPending(t, client, 0)
	kept := addCleanupMessage(t, client, "jobs", "1001-0", cleanupFields(seedJob(t, pool, "completed", 0, 0)))
	readCleanupGroup(t, client, "jobs", "workers", 1)
	pool.Close()
	if err := (&streamMaintainer{db: pool, redis: client, config: cleanupConfig()}).runOnce(ctx); err == nil {
		t.Fatal("database failure ignored")
	}
	assertStreamEntry(t, client, "jobs", kept.ID, true)
	assertPending(t, client, 1)
}

func TestCleanupGraceAndUnknownJobRemainProtected(t *testing.T) {
	pool, client := integrationDB(t), integrationRedis(t)
	ctx := context.Background()
	message := addCleanupMessage(t, client, "jobs", "1000-0", cleanupFields(seedJob(t, pool, "completed", 0, 0)))
	unknown := addCleanupMessage(t, client, "jobs", "1000-1", cleanupFields("00000000-0000-0000-0000-000000000001"))
	readCleanupGroup(t, client, "jobs", "workers", 2)
	m := &streamMaintainer{db: pool, redis: client, config: defaultStreamCleanupConfig()}
	if err := m.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", message.ID, true)
	if err := client.Do(ctx, "XCLAIM", "jobs", "workers", "fixture-worker", 0, message.ID, "IDLE", 120000, "JUSTID").Err(); err != nil {
		t.Fatal(err)
	}
	if err := m.runOnce(ctx); err != nil {
		t.Fatal(err)
	}
	assertStreamEntry(t, client, "jobs", message.ID, false)
	assertStreamEntry(t, client, "jobs", unknown.ID, true)
}

func TestStreamCleanupConfiguration(t *testing.T) {
	for _, key := range []string{"STREAM_CLEANUP_INTERVAL_SECONDS", "STREAM_CLEANUP_BATCH_SIZE", "STREAM_RETENTION_SECONDS", "DLQ_RETENTION_SECONDS", "STREAM_PENDING_GRACE_SECONDS"} {
		t.Run(key, func(t *testing.T) {
			for _, value := range []string{"-1", "0", "invalid", "999999999"} {
				t.Setenv(key, value)
				if _, err := loadStreamCleanupConfig(); err == nil {
					t.Fatalf("accepted %s=%s", key, value)
				}
			}
		})
	}
	if defaultStreamCleanupConfig().Retention != 24*time.Hour {
		t.Fatal("retention default changed")
	}
}
