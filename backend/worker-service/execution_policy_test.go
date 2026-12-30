package main

import (
	"context"
	"encoding/json"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func executorForURL(t *testing.T, origin string) *jobExecutor {
	t.Helper()
	policy, err := executionpolicy.New(false, []executionpolicy.Destination{{Origin: origin, CIDRs: []string{"127.0.0.1/32", "::1/128"}}})
	if err != nil {
		t.Fatal(err)
	}
	e := newJobExecutor(policy)
	t.Cleanup(e.client.CloseIdleConnections)
	return e
}
func TestQueuedShellIsBlockedWithoutRunning(t *testing.T) {
	path := filepath.Join(t.TempDir(), "must-not-exist")
	payload, _ := json.Marshal(map[string]string{"command": "touch " + path})
	err := newJobExecutor(executionpolicy.DenyAll()).execute(context.Background(), Job{Type: "shell", Payload: payload, TimeoutSeconds: 1})
	if executionpolicy.Reason(err) != "shell_jobs_disabled" {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("shell was executed")
	}
}
func TestHTTPRedirectCannotReachAnotherService(t *testing.T) {
	reached := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer source.Close()
	payload, _ := json.Marshal(map[string]string{"url": source.URL})
	err := executorForURL(t, source.URL).execute(context.Background(), Job{Type: "http_call", Payload: payload, TimeoutSeconds: 1})
	if executionpolicy.Reason(err) != "redirect_not_allowed" || reached {
		t.Fatalf("redirect bypass: %v reached=%v", err, reached)
	}
}
func TestPolicyDenialCommitsTerminalOutcomeWithoutRetry(t *testing.T) {
	pool := integrationDB(t)
	id := seedJob(t, pool, "pending", 0, 3)
	runner := &jobRunner{db: pool}
	job, err := runner.claimJob(context.Background(), id, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err = runner.finishJob(context.Background(), *job, executionpolicy.Denied("shell_jobs_disabled")); err != nil {
		t.Fatal(err)
	}
	var status, reason string
	var retries, retryEvents int
	err = pool.QueryRow(context.Background(), "SELECT status,error_message,retry_count,(SELECT count(*) FROM job_outbox WHERE job_id=$1 AND topic='jobs' AND attempt>0) FROM jobs WHERE id=$1", id).Scan(&status, &reason, &retries, &retryEvents)
	if err != nil || status != "failed" || reason != "shell_jobs_disabled" || retries != 0 || retryEvents != 0 {
		t.Fatalf("policy failure was retried: %s %s %d %d %v", status, reason, retries, retryEvents, err)
	}
}
