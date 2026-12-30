package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestRetryDelayBoundsAndLeaseHistory(t *testing.T) {
	pool := integrationDB(t)
	ctx := context.Background()
	for _, tc := range []struct {
		attempt                 int
		after, minimum, maximum int64
	}{{1, 0, 1000, 2000}, {2, 0, 2000, 4000}, {6, 0, 30000, 60000}, {100000, 0, 30000, 60000}, {1, 10000, 10000, 10000}, {1, 999999999, 900000, 900000}} {
		var minimum, maximum int64
		err := pool.QueryRow(ctx, "SELECT min(delay),max(delay) FROM (SELECT job_retry_delay_ms($1,$2) AS delay FROM generate_series(1,100)) s", tc.attempt, tc.after).Scan(&minimum, &maximum)
		if err != nil || minimum < tc.minimum || maximum > tc.maximum {
			t.Fatalf("delay bounds %+v got %d..%d: %v", tc, minimum, maximum, err)
		}
	}
	id := seedExpiredExecution(t, pool, 0, 1)
	if n, err := (&executionReaper{db: pool}).recoverOnce(ctx); err != nil || n != 1 {
		t.Fatalf("recovery: %d %v", n, err)
	}
	var consistent bool
	err := pool.QueryRow(ctx, `SELECT j.status='pending' AND j.retry_count=1 AND j.next_attempt_at>clock_timestamp()
  AND j.next_attempt_at=o.available_at AND j.next_attempt_at=a.next_attempt_at
  AND a.status='retry' AND a.error='execution_lease_expired' AND a.retryable AND a.started_at IS NULL
  FROM jobs j JOIN job_outbox o ON o.job_id=j.id JOIN job_attempts a ON a.job_id=j.id WHERE j.id=$1`, id).Scan(&consistent)
	if err != nil || !consistent {
		t.Fatalf("inconsistent recovery history/schedule: %v %v", consistent, err)
	}
	if n, err := (&executionReaper{db: pool}).recoverOnce(ctx); err != nil || n != 0 {
		t.Fatalf("duplicate recovery: %d %v", n, err)
	}
}

func TestAttemptHistoryIsScopedBoundedAndCancellationClearsRetry(t *testing.T) {
	pool := useTestDB(t)
	app := "20000000-0000-0000-0000-000000000001"
	team := "10000000-0000-0000-0000-000000000001"
	otherApp := uuid.NewString()
	execAccess(t, pool, "INSERT INTO applications(id,team_id,name,slug) VALUES($1,$2,'Other','other')", otherApp, team)
	keyID, key := accessKey(t, pool, app)
	_, otherKey := accessKey(t, pool, otherApp)
	mux := newAPIMux(&authServer{pool: pool, config: authConfig{PublicURL: "http://localhost:3000"}, oidc: &oidcLogin{}})
	call := func(method, path, body, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	job := submittedJob(t, call("POST", "/jobs", `{"type":"noop"}`, key), 201)
	execAccess(t, pool, `INSERT INTO job_attempts(job_id,attempt,execution_token,worker_id,status,started_at,finished_at,error,http_status,retryable)
  SELECT $1,n,gen_random_uuid(),'fixture-worker','failed',clock_timestamp(),clock_timestamp(),'http_status_503',503,true FROM generate_series(0,50) n`, job.ID)
	result := call("GET", "/jobs/"+job.ID+"/attempts", "", key)
	if result.Code != 200 {
		t.Fatalf("history: %d %s", result.Code, result.Body)
	}
	var history struct {
		Attempts []struct {
			Attempt int `json:"attempt"`
		} `json:"attempts"`
		HasMore bool `json:"has_more"`
	}
	if err := json.Unmarshal(result.Body.Bytes(), &history); err != nil || len(history.Attempts) != 50 || history.Attempts[0].Attempt != 50 || !history.HasMore {
		t.Fatalf("unbounded/incorrect history: %+v %v", history, err)
	}
	if strings.Contains(result.Body.String(), "execution_token") {
		t.Fatal("history leaked ownership token")
	}
	if w := call("GET", "/jobs/"+job.ID+"/attempts", "", otherKey); w.Code != 404 {
		t.Fatal("cross-application history visible")
	}
	execAccess(t, pool, "UPDATE jobs SET retry_count=1,next_attempt_at=clock_timestamp()+interval '1 minute',deferred_reason='circuit_open' WHERE id=$1", job.ID)
	if w := call("POST", "/jobs/"+job.ID+"/cancel", "", key); w.Code != 200 {
		t.Fatalf("cancel: %d %s", w.Code, w.Body)
	}
	var cancelled bool
	if err := pool.QueryRow(context.Background(), "SELECT status='cancelled' AND next_attempt_at IS NULL AND deferred_reason IS NULL FROM jobs WHERE id=$1", job.ID).Scan(&cancelled); err != nil || !cancelled {
		t.Fatalf("cancel retained retry: %v %v", cancelled, err)
	}
	execAccess(t, pool, "UPDATE api_keys SET revoked_at=clock_timestamp() WHERE id=$1", keyID)
	if w := call("GET", "/jobs/"+job.ID+"/attempts", "", key); w.Code != 401 {
		t.Fatal("revoked key read history")
	}
}

func TestDeliveryInspectionDoesNotAdvanceWaitingRetry(t *testing.T) {
	pool := useTestDB(t)
	job := submittedJob(t, submitWithKey("waiting-retry", `{"type":"noop"}`), 201)
	execAccess(t, pool, "UPDATE jobs SET retry_count=1,next_attempt_at=clock_timestamp()+interval '1 minute',deferred_reason='circuit_open' WHERE id=$1", job.ID)
	execAccess(t, pool, `INSERT INTO job_outbox(job_id,attempt,topic,available_at,published_at,next_check_at,redis_message_id)
  VALUES($1,1,'jobs',clock_timestamp()+interval '1 minute',clock_timestamp()-interval '2 minutes',clock_timestamp()-interval '1 minute','1-0')`, job.ID)
	inspections, err := (&outboxDispatcher{db: pool, recovery: recoveryConfig{Grace: time.Second}}).claimInspections(context.Background())
	if err != nil || len(inspections) != 0 {
		t.Fatalf("waiting retry inspected: %v %v", inspections, err)
	}
}
