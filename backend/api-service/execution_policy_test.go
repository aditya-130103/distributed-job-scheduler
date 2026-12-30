package main

import (
	"context"
	"encoding/json"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExecutionPolicyAdmissionAndEdits(t *testing.T) {
	pool := useTestDB(t)
	before := executionPolicy
	executionPolicy = executionpolicy.DenyAll()
	t.Cleanup(func() { executionPolicy = before })
	_, key := accessKey(t, pool, "20000000-0000-0000-0000-000000000001")
	mux := newAPIMux(&authServer{pool: pool, config: authConfig{PublicURL: "http://localhost:3000"}, oidc: &oidcLogin{}})
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: want %d got %d %s", method, path, want, w.Code, w.Body)
		}
		return w
	}
	for _, body := range []string{`{"type":"shell","payload":{"command":"echo hello"}}`, `{"type":"http_call","payload":{"url":"https://receiver.example/run?token=private"}}`, `{"type":"noop","callback_url":"https://receiver.example/callback?token=private"}`} {
		w := call("POST", "/jobs", body, 403)
		if strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "receiver.example") {
			t.Fatal("destination leaked")
		}
	}
	call("POST", "/jobs", `{"type":"http_call","payload":{"url":"file:///tmp/private"}}`, 400)
	var jobs, events int
	if err := pool.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM jobs),(SELECT count(*) FROM job_outbox)").Scan(&jobs, &events); err != nil || jobs != 0 || events != 0 {
		t.Fatalf("denied submission persisted %d/%d: %v", jobs, events, err)
	}
	var err error
	executionPolicy, err = executionpolicy.New(false, []executionpolicy.Destination{{Origin: "https://receiver.example"}})
	if err != nil {
		t.Fatal(err)
	}
	response := call("POST", "/jobs", `{"type":"http_call","payload":{"url":"https://receiver.example/run"},"callback_url":"https://receiver.example/callback"}`, 201)
	var job Job
	if err = json.Unmarshal(response.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	call("PUT", "/jobs/"+job.ID, `{"payload":{"url":"https://unapproved.example/run"}}`, 403)
	call("PUT", "/jobs/"+job.ID, `{"callback_url":"http://169.254.169.254/"}`, 403)
	var payload, callback string
	if err = pool.QueryRow(context.Background(), "SELECT payload::text,callback_url FROM jobs WHERE id=$1", job.ID).Scan(&payload, &callback); err != nil || strings.Contains(payload, "unapproved") || callback != "https://receiver.example/callback" {
		t.Fatalf("denied edit persisted: %v", err)
	}
	call("PUT", "/jobs/"+job.ID, `{"callback_url":""}`, 200)
	// Existing jobs are rechecked when edited after an operator changes the policy.
	executionPolicy = executionpolicy.DenyAll()
	call("PUT", "/jobs/"+job.ID, `{"max_retries":1}`, 403)
	call("POST", "/jobs", `{"type":"noop"}`, 201)
}
