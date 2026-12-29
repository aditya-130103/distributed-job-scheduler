package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestTerminalOutcomesCreateNotificationAtomically(t *testing.T) {
	for _, tc := range []struct {
		name       string
		execErr    error
		max        int
		callback   bool
		wantStatus string
		wantEvents int
	}{
		{"success", nil, 3, true, "completed", 1},
		{"final_failure", errors.New("failed"), 0, true, "failed", 1},
		{"retry", errors.New("retry"), 1, true, "pending", 0},
		{"no_callback", nil, 3, false, "completed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := integrationDB(t)
			ctx := context.Background()
			id := seedJob(t, pool, "pending", 0, tc.max)
			if !tc.callback {
				if _, err := pool.Exec(ctx, "UPDATE jobs SET callback_url=NULL WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
			}
			runner := &jobRunner{db: pool}
			job, err := runner.claimJob(ctx, id, 0)
			if err != nil || job == nil {
				t.Fatalf("claim: %v", err)
			}
			if err = runner.finishJob(ctx, *job, tc.execErr); err != nil {
				t.Fatal(err)
			}
			var status string
			var count int
			if err = pool.QueryRow(ctx, "SELECT status,(SELECT count(*) FROM webhook_deliveries WHERE job_id=$1) FROM jobs WHERE id=$1", id).Scan(&status, &count); err != nil || status != tc.wantStatus || count != tc.wantEvents {
				t.Fatalf("state=%s notifications=%d err=%v", status, count, err)
			}
			if count == 1 {
				var raw []byte
				var url string
				if err = pool.QueryRow(ctx, "SELECT payload,callback_url FROM webhook_deliveries WHERE job_id=$1", id).Scan(&raw, &url); err != nil {
					t.Fatal(err)
				}
				var p map[string]string
				if err = json.Unmarshal(raw, &p); err != nil || p["status"] != tc.wantStatus || p["job_id"] != id || p["occurred_at"] == "" || url != "https://example.com/callback" {
					t.Fatalf("snapshot: %s %s %v", raw, url, err)
				}
				if tc.wantStatus == "failed" && p["failed_at"] == "" {
					t.Fatal("missing legacy failed_at")
				}
			}
			if err = runner.finishJob(ctx, *job, tc.execErr); err == nil {
				t.Fatal("duplicate outcome committed")
			}
		})
	}
	for _, execErr := range []error{nil, errors.New("final failure")} {
		pool := integrationDB(t)
		ctx := context.Background()
		id := seedJob(t, pool, "pending", 0, 0)
		runner := &jobRunner{db: pool}
		job, err := runner.claimJob(ctx, id, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(ctx, "ALTER TABLE webhook_deliveries ADD CONSTRAINT reject_notification CHECK(false)"); err != nil {
			t.Fatal(err)
		}
		if err = runner.finishJob(ctx, *job, execErr); err == nil {
			t.Fatal("missing notification did not roll back outcome")
		}
		var intact bool
		if err = pool.QueryRow(ctx, "SELECT status='running' AND execution_token=$2 AND NOT EXISTS(SELECT 1 FROM job_outbox WHERE job_id=$1) FROM jobs WHERE id=$1", id, job.ExecutionToken).Scan(&intact); err != nil || !intact {
			t.Fatalf("partial commit: %v %v", intact, err)
		}
	}
}
