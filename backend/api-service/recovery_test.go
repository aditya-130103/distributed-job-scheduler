package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	redis "github.com/redis/go-redis/v9"
)

func recoveryFixture(t *testing.T, count int) (*outboxDispatcher, []Job) {
	t.Helper()
	d := &outboxDispatcher{db: useTestDB(t), redis: integrationRedis(t)}
	jobs := make([]Job, count)
	for i := range jobs {
		code, job := submitTestJob(t)
		if code != 201 {
			t.Fatal(code)
		}
		jobs[i] = job
	}
	for remaining := count; remaining > 0; {
		n, err := d.dispatchOnce(context.Background())
		if err != nil || n == 0 {
			t.Fatalf("publish: %d %v", n, err)
		}
		remaining -= n
	}
	makeInspectionsDue(t, d)
	return d, jobs
}

func makeInspectionsDue(t *testing.T, d *outboxDispatcher) {
	t.Helper()
	_, err := d.db.Exec(context.Background(), `UPDATE job_outbox SET
		published_at=now()-interval '2 minutes', next_check_at=now()-interval '1 minute'
		WHERE published_at IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
}

func oneInspection(t *testing.T, d *outboxDispatcher) deliveryInspection {
	t.Helper()
	events, err := d.claimInspections(context.Background())
	if err != nil || len(events) != 1 {
		t.Fatalf("inspect claim: %v %v", events, err)
	}
	return events[0]
}

func receiptFor(t *testing.T, d *outboxDispatcher, job Job) string {
	t.Helper()
	var receipt string
	if err := d.db.QueryRow(context.Background(), "SELECT redis_message_id FROM job_outbox WHERE job_id=$1", job.ID).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func requireRepaired(t *testing.T, d *outboxDispatcher, want int) {
	t.Helper()
	n, err := d.reconcileOnce(context.Background())
	if err != nil || n != want {
		t.Fatalf("repairs=%d want=%d err=%v", n, want, err)
	}
}

func TestRecoveryLostDeliveryPreservesAttemptAndIdentity(t *testing.T) {
	for _, loss := range []string{"entry", "stream"} {
		t.Run(loss, func(t *testing.T) {
			d, jobs := recoveryFixture(t, 1)
			ctx := context.Background()
			old := receiptFor(t, d, jobs[0])
			messages, err := d.redis.XRange(ctx, "jobs", old, old).Result()
			if err != nil || len(messages) != 1 {
				t.Fatalf("receipt missing: %v %v", messages, err)
			}
			if err := ensureWorkerGroup(ctx, d.redis); err != nil {
				t.Fatal(err)
			}
			if loss == "entry" {
				err = d.redis.XDel(ctx, "jobs", old).Err()
			} else {
				err = d.redis.Del(ctx, "jobs").Err()
			}
			if err != nil {
				t.Fatal(err)
			}
			requireRepaired(t, d, 1)
			if n, err := d.dispatchOnce(ctx); err != nil || n != 1 {
				t.Fatalf("redelivery: %d %v", n, err)
			}
			latest := receiptFor(t, d, jobs[0])
			if latest == old {
				t.Fatal("new publication did not record its receipt")
			}
			var attempt, publications int
			var eventID, status string
			if err := d.db.QueryRow(ctx, `SELECT j.retry_count,j.status,o.id::text,o.publish_attempts
				FROM jobs j JOIN job_outbox o ON j.id=o.job_id WHERE j.id=$1`, jobs[0].ID).Scan(&attempt, &status, &eventID, &publications); err != nil {
				t.Fatal(err)
			}
			if attempt != 0 || status != "pending" || publications != 2 || eventID != messages[0].Values["event_id"] {
				t.Fatalf("identity changed: %d %s %s %d", attempt, status, eventID, publications)
			}
			streams, err := d.redis.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "workers", Consumer: "recovered", Streams: []string{"jobs", ">"}, Count: 10, Block: -1}).Result()
			if err != nil || len(streams) != 1 || len(streams[0].Messages) != 1 || streams[0].Messages[0].Values["event_id"] != eventID {
				t.Fatalf("not deliverable: %v %v", streams, err)
			}
		})
	}
}

func TestRecoveryHealthyBacklogIsFairAndDoesNotReplay(t *testing.T) {
	d, jobs := recoveryFixture(t, 9)
	d.recovery.Batch = 2
	ctx := context.Background()
	// Put the missing event behind eight healthy entries in inspection order.
	if _, err := d.db.Exec(ctx, "UPDATE job_outbox SET next_check_at=now()-interval '1 second' WHERE job_id=$1", jobs[8].ID); err != nil {
		t.Fatal(err)
	}
	if err := d.redis.XDel(ctx, "jobs", receiptFor(t, d, jobs[8])).Err(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 4; i++ {
		requireRepaired(t, d, 0)
	}
	requireRepaired(t, d, 1)
	var published, reserved int
	if err := d.db.QueryRow(ctx, `SELECT count(*) FILTER (WHERE published_at IS NOT NULL), count(*) FILTER (WHERE inspection_token IS NOT NULL) FROM job_outbox`).Scan(&published, &reserved); err != nil {
		t.Fatal(err)
	}
	if published != 8 || reserved != 0 {
		t.Fatalf("healthy backlog changed: %d published, %d reserved", published, reserved)
	}
	if n, err := d.redis.XLen(ctx, "jobs").Result(); err != nil || n != 8 {
		t.Fatalf("unexpected messages: %d %v", n, err)
	}
}

func TestRecoveryDistinguishesAssignedAbandonedAndUntracked(t *testing.T) {
	for _, state := range []string{"assigned", "abandoned", "untracked"} {
		t.Run(state, func(t *testing.T) {
			d, jobs := recoveryFixture(t, 1)
			ctx := context.Background()
			if err := ensureWorkerGroup(ctx, d.redis); err != nil {
				t.Fatal(err)
			}
			if err := d.redis.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "workers", Consumer: "lost-worker", Streams: []string{"jobs", ">"}, Count: 1, Block: -1}).Err(); err != nil {
				t.Fatal(err)
			}
			id := receiptFor(t, d, jobs[0])
			if state == "abandoned" {
				if err := d.redis.Do(ctx, "XCLAIM", "jobs", "workers", "lost-worker", 0, id, "IDLE", 120000).Err(); err != nil {
					t.Fatal(err)
				}
			}
			if state == "untracked" {
				if err := d.redis.XAck(ctx, "jobs", "workers", id).Err(); err != nil {
					t.Fatal(err)
				}
			}
			e := oneInspection(t, d)
			observations, err := d.inspectDeliveries(ctx, []deliveryInspection{e})
			if err != nil || observations[0].Reason != state {
				t.Fatalf("observed %v %v", observations, err)
			}
			if err := d.finishInspection(ctx, e); err != nil {
				t.Fatal(err)
			}
			makeInspectionsDue(t, d)
			want := 1
			if state == "assigned" {
				want = 0
			}
			requireRepaired(t, d, want)
			pending, err := d.redis.XPending(ctx, "jobs", "workers").Result()
			if err != nil {
				t.Fatal(err)
			}
			wantPEL := int64(0)
			if state == "assigned" {
				wantPEL = 1
			}
			if pending.Count != wantPEL {
				t.Fatalf("PEL retained: %d", pending.Count)
			}
		})
	}
}

func TestRecoveryUnavailableRedisIsUnknown(t *testing.T) {
	d, _ := recoveryFixture(t, 1)
	closed := redis.NewClient(&redis.Options{Addr: d.redis.Options().Addr})
	_ = closed.Close()
	d.redis = closed
	if n, err := d.reconcileOnce(context.Background()); n != 0 || err == nil {
		t.Fatalf("unknown became missing: %d %v", n, err)
	}
	var published, released, scheduled bool
	if err := d.db.QueryRow(context.Background(), `SELECT published_at IS NOT NULL, inspection_token IS NULL, next_check_at>now() FROM job_outbox`).Scan(&published, &released, &scheduled); err != nil {
		t.Fatal(err)
	}
	if !published || !released || !scheduled {
		t.Fatalf("unknown changed publication: %v %v %v", published, released, scheduled)
	}
}

func TestRecoveryExcludesIneligibleJobs(t *testing.T) {
	d, jobs := recoveryFixture(t, 6)
	ctx := context.Background()
	for i, status := range []string{"running", "completed", "cancelled", "failed"} {
		if _, err := d.db.Exec(ctx, "UPDATE jobs SET status=$1 WHERE id=$2", status, jobs[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.db.Exec(ctx, "UPDATE jobs SET retry_count=1 WHERE id=$1", jobs[4].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.db.Exec(ctx, "UPDATE jobs SET execution_token=gen_random_uuid() WHERE id=$1", jobs[5].ID); err != nil {
		t.Fatal(err)
	}
	if events, err := d.claimInspections(ctx); err != nil || len(events) != 0 {
		t.Fatalf("ineligible candidates: %v %v", events, err)
	}
}

func TestRecoveryFencesRacesAfterInspection(t *testing.T) {
	for _, mutation := range []string{
		"UPDATE jobs SET status='running',execution_token=gen_random_uuid()",
		"UPDATE jobs SET status='cancelled'",
		"UPDATE jobs SET retry_count=1",
		"UPDATE job_outbox SET publish_attempts=publish_attempts+1",
		"UPDATE job_outbox SET redis_message_id='1-0'",
		"UPDATE job_outbox SET published_at=now()",
		"UPDATE job_outbox SET inspection_token=gen_random_uuid()",
		"UPDATE job_outbox SET claim_token=gen_random_uuid(),claim_until=now()+interval '1 minute'",
	} {
		t.Run(strings.TrimPrefix(mutation, "UPDATE "), func(t *testing.T) {
			d, _ := recoveryFixture(t, 1)
			ctx := context.Background()
			e := oneInspection(t, d)
			if _, err := d.db.Exec(ctx, mutation); err != nil {
				t.Fatal(err)
			}
			if changed, err := d.rearmDelivery(ctx, e); err != nil || changed {
				t.Fatalf("stale repair succeeded: %v %v", changed, err)
			}
			var published bool
			if err := d.db.QueryRow(ctx, "SELECT published_at IS NOT NULL FROM job_outbox").Scan(&published); err != nil || !published {
				t.Fatalf("publication changed: %v %v", published, err)
			}
		})
	}
}

func TestRecoveryConcurrentReservationsAndExpiredInspector(t *testing.T) {
	d, _ := recoveryFixture(t, 8)
	d.recovery.Batch = 4
	ctx := context.Background()
	var groups [2][]deliveryInspection
	var errs [2]error
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range groups {
		wg.Add(1)
		go func(i int) { defer wg.Done(); <-start; groups[i], errs[i] = d.claimInspections(ctx) }(i)
	}
	close(start)
	wg.Wait()
	seen := map[string]bool{}
	for i, events := range groups {
		if errs[i] != nil || len(events) != 4 {
			t.Fatalf("reservation %d: %v %v", i, events, errs[i])
		}
		for _, e := range events {
			if seen[e.EventID] {
				t.Fatal("overlapping reservations")
			}
			seen[e.EventID] = true
		}
	}
	old := groups[0][0]
	if _, err := d.db.Exec(ctx, "UPDATE job_outbox SET next_check_at=now()-interval '1 second' WHERE id=$1", old.EventID); err != nil {
		t.Fatal(err)
	}
	replacement := oneInspection(t, d)
	if replacement.Token == old.Token {
		t.Fatal("expired inspection retained token")
	}
	if err := d.finishInspection(ctx, old); err != nil {
		t.Fatal(err)
	}
	if changed, err := d.rearmDelivery(ctx, old); err != nil || changed {
		t.Fatalf("stale owner repaired: %v %v", changed, err)
	}
	if changed, err := d.rearmDelivery(ctx, replacement); err != nil || !changed {
		t.Fatalf("replacement lost ownership: %v %v", changed, err)
	}
}

func TestRecoveryLegacyReceiptBootstrapsOnce(t *testing.T) {
	d, _ := recoveryFixture(t, 1)
	ctx := context.Background()
	if _, err := d.db.Exec(ctx, "UPDATE job_outbox SET redis_message_id=NULL"); err != nil {
		t.Fatal(err)
	}
	e := oneInspection(t, d)
	observations, err := d.inspectDeliveries(ctx, []deliveryInspection{e})
	if err != nil || observations[0].Reason != "legacy_receipt" {
		t.Fatalf("legacy mistaken for loss: %v %v", observations, err)
	}
	if changed, err := d.rearmDelivery(ctx, e); err != nil || !changed {
		t.Fatalf("bootstrap: %v %v", changed, err)
	}
	if _, err := d.dispatchOnce(ctx); err != nil {
		t.Fatal(err)
	}
	makeInspectionsDue(t, d)
	requireRepaired(t, d, 0)
	if length, err := d.redis.XLen(ctx, "jobs").Result(); err != nil || length != 2 {
		t.Fatalf("legacy replay not bounded: %d %v", length, err)
	}
}

func TestRecoveryRejectsReusedRedisIdentity(t *testing.T) {
	d, jobs := recoveryFixture(t, 1)
	ctx := context.Background()
	id := receiptFor(t, d, jobs[0])
	if err := d.redis.Del(ctx, "jobs").Err(); err != nil {
		t.Fatal(err)
	}
	if err := d.redis.XAdd(ctx, &redis.XAddArgs{Stream: "jobs", ID: id, Values: map[string]any{"id": "different-job", "attempt": 0, "event_id": "different-event", "schema_version": 1}}).Err(); err != nil {
		t.Fatal(err)
	}
	e := oneInspection(t, d)
	observations, err := d.inspectDeliveries(ctx, []deliveryInspection{e})
	if err != nil || observations[0].Reason != "identity_mismatch" {
		t.Fatalf("reused ID trusted: %v %v", observations, err)
	}
	if changed, err := d.rearmDelivery(ctx, e); err != nil || !changed {
		t.Fatalf("repair: %v %v", changed, err)
	}
}

func TestRecoveryGroupLossRetainsUnreadWork(t *testing.T) {
	d, jobs := recoveryFixture(t, 1)
	ctx := context.Background()
	if err := ensureWorkerGroup(ctx, d.redis); err != nil {
		t.Fatal(err)
	}
	if err := d.redis.XGroupDestroy(ctx, "jobs", "workers").Err(); err != nil {
		t.Fatal(err)
	}
	requireRepaired(t, d, 0)
	streams, err := d.redis.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "workers", Consumer: "restored", Streams: []string{"jobs", ">"}, Count: 1, Block: -1}).Result()
	if err != nil || len(streams) != 1 || streams[0].Messages[0].Values["id"] != jobs[0].ID {
		t.Fatalf("restoration skipped history: %v %v", streams, err)
	}
}

func TestAbandonedCleanupRejectsNewAssignmentAndWrongIdentity(t *testing.T) {
	d, jobs := recoveryFixture(t, 1)
	ctx := context.Background()
	if err := ensureWorkerGroup(ctx, d.redis); err != nil {
		t.Fatal(err)
	}
	if err := d.redis.XReadGroup(ctx, &redis.XReadGroupArgs{Group: "workers", Consumer: "recent", Streams: []string{"jobs", ">"}, Count: 1, Block: -1}).Err(); err != nil {
		t.Fatal(err)
	}
	e := oneInspection(t, d)
	for _, tc := range []struct {
		event string
		idle  int64
	}{{e.EventID, 60000}, {"wrong-event", 0}} {
		n, err := acknowledgeAbandoned.Run(ctx, d.redis, []string{"jobs"}, receiptFor(t, d, jobs[0]), tc.event, e.JobID, e.Attempt, tc.idle).Int()
		if err != nil || n != 0 {
			t.Fatalf("unsafe cleanup: %d %v", n, err)
		}
	}
	pending, err := d.redis.XPending(ctx, "jobs", "workers").Result()
	if err != nil || pending.Count != 1 {
		t.Fatalf("cleanup removed live assignment: %v %v", pending, err)
	}
}

func TestRecoveryConfigAndStreamIDOrdering(t *testing.T) {
	for _, key := range []string{"RECONCILE_AFTER_SECONDS", "RECONCILE_INTERVAL_SECONDS", "RECONCILE_BATCH_SIZE"} {
		t.Setenv(key, "")
	}
	c, err := loadRecoveryConfig()
	if err != nil || c.Grace != time.Minute || c.Interval != 10*time.Second || c.Batch != 64 {
		t.Fatalf("defaults: %v %v", c, err)
	}
	for _, key := range []string{"RECONCILE_AFTER_SECONDS", "RECONCILE_INTERVAL_SECONDS", "RECONCILE_BATCH_SIZE"} {
		for _, value := range []string{"-1", "0", "oops", "99999999999999999"} {
			t.Run(key+value, func(t *testing.T) {
				t.Setenv(key, value)
				if _, err := loadRecoveryConfig(); err == nil {
					t.Fatal("invalid setting accepted")
				}
			})
		}
	}
	for _, tc := range []struct {
		a, b string
		want int
	}{{"9-0", "10-0", -1}, {"100-10", "100-2", 1}, {"100-2", "100-2", 0}} {
		t.Run(fmt.Sprint(tc), func(t *testing.T) {
			got, err := compareStreamIDs(tc.a, tc.b)
			if err != nil || got != tc.want {
				t.Fatalf("compare=%d err=%v", got, err)
			}
		})
	}
	for _, id := range []string{"oops", "-1-0", "1", "1-x"} {
		if _, err := compareStreamIDs(id, "0-0"); err == nil {
			t.Fatalf("invalid ID accepted: %s", id)
		}
	}
}
