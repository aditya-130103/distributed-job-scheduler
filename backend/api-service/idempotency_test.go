package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/google/uuid"
)

func submitWithKey(key, body string) *httptest.ResponseRecorder {
	r := fixtureRequest(httptest.NewRequest("POST", "/jobs", strings.NewReader(body)))
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	createJobHandler(w, r)
	return w
}
func submittedJob(t *testing.T, w *httptest.ResponseRecorder, code int) Job {
	t.Helper()
	if w.Code != code {
		t.Fatalf("want %d got %d: %s", code, w.Code, w.Body)
	}
	var job Job
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil || job.ID == "" {
		t.Fatalf("invalid job response: %v", err)
	}
	return job
}

func TestSubmissionReplaysOriginalIdentityAndCurrentState(t *testing.T) {
	pool := useTestDB(t)
	body := `{"type":"noop","payload":{"b":[1,2],"a":9007199254740993}}`
	first := submitWithKey("order:123", body)
	job := submittedJob(t, first, 201)
	if first.Header().Get("Idempotency-Replayed") != "false" {
		t.Fatal("missing creation marker")
	}
	// Key order/whitespace/defaults and explicit application selection do not change identity.
	equivalent := `{"application_id":"20000000-0000-0000-0000-000000000001","payload":{"a":9007199254740993,"b":[1,2]},"type":"noop","max_retries":3,"timeout_seconds":30}`
	repeat := submitWithKey("order:123", equivalent)
	if submittedJob(t, repeat, 200).ID != job.ID || repeat.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatal("replay created another job")
	}
	for _, changed := range []string{
		`{"type":"noop","payload":{"a":9007199254740992,"b":[1,2]}}`,
		`{"type":"noop","payload":{"a":9007199254740993,"b":[2,1]}}`,
		`{"type":"noop","payload":{"a":9007199254740993,"b":[1,2]},"max_retries":4}`,
		`{"type":"noop","payload":{"a":9007199254740993,"b":[1,2]},"timeout_seconds":31}`,
		`{"type":"noop","payload":{"a":9007199254740993,"b":[1,2]},"callback_url":"https://unapproved.test"}`,
	} {
		result := submitWithKey("order:123", changed)
		if result.Code != 409 || !strings.Contains(result.Body.String(), "idempotency_key_conflict") {
			t.Fatalf("changed request: %d %s", result.Code, result.Body)
		}
	}
	// Edits and terminal states must neither rewrite submission identity nor rerun work.
	execAccess(t, pool, "UPDATE jobs SET payload='{}',max_retries=0,status='completed' WHERE id=$1", job.ID)
	current := submittedJob(t, submitWithKey("order:123", body), 200)
	if current.ID != job.ID || current.Status != "completed" || current.MaxRetries != 0 || string(current.Payload) != "{}" {
		t.Fatal("replay did not return current state")
	}
	var jobs, events int
	err := pool.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM jobs),(SELECT count(*) FROM job_outbox)").Scan(&jobs, &events)
	if err != nil || jobs != 1 || events != 1 {
		t.Fatalf("duplicates: %d/%d %v", jobs, events, err)
	}
	// Requests without keys preserve existing independent-submission semantics.
	a := submittedJob(t, submitWithKey("", body), 201)
	b := submittedJob(t, submitWithKey("", body), 201)
	if a.ID == b.ID {
		t.Fatal("unkeyed requests deduplicated")
	}
}

func TestConcurrentSubmissionsCreateOneJobAndOutbox(t *testing.T) {
	pool := useTestDB(t)
	const count = 20
	responses := make(chan *httptest.ResponseRecorder, count)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); <-gate; responses <- submitWithKey("parallel", `{"type":"noop"}`) }()
	}
	close(gate)
	wg.Wait()
	close(responses)
	created, replayed, id := 0, 0, ""
	for w := range responses {
		if w.Code == 201 {
			created++
		} else if w.Code == 200 {
			replayed++
		} else {
			t.Fatalf("unexpected concurrent result: %d %s", w.Code, w.Body)
		}
		job := submittedJob(t, w, w.Code)
		if id != "" && id != job.ID {
			t.Fatal("concurrent requests created different jobs")
		}
		id = job.ID
	}
	if created != 1 || replayed != count-1 {
		t.Fatalf("created=%d replayed=%d", created, replayed)
	}
	var jobs, events int
	if err := pool.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM jobs),(SELECT count(*) FROM job_outbox)").Scan(&jobs, &events); err != nil || jobs != 1 || events != 1 {
		t.Fatalf("records %d/%d: %v", jobs, events, err)
	}
}

func TestConcurrentConflictingSubmissions(t *testing.T) {
	pool := useTestDB(t)
	gate := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, body := range []string{`{"type":"noop","payload":{"value":1}}`, `{"type":"noop","payload":{"value":2}}`} {
		go func(body string) { <-gate; responses <- submitWithKey("conflict", body) }(body)
	}
	close(gate)
	codes := map[int]int{}
	for i := 0; i < 2; i++ {
		w := <-responses
		codes[w.Code]++
	}
	if codes[201] != 1 || codes[409] != 1 {
		t.Fatalf("concurrent conflict: %v", codes)
	}
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM job_outbox").Scan(&count); err != nil || count != 1 {
		t.Fatalf("outbox: %d %v", count, err)
	}
}

func TestSubmissionRollbackDoesNotReserveKey(t *testing.T) {
	pool := useTestDB(t)
	execAccess(t, pool, "ALTER TABLE job_outbox ADD CONSTRAINT reject_idempotency_fixture CHECK(attempt<0)")
	if w := submitWithKey("rollback", `{"type":"noop"}`); w.Code != 500 {
		t.Fatalf("expected persistence failure: %d", w.Code)
	}
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM jobs").Scan(&count); err != nil || count != 0 {
		t.Fatalf("partial job survived: %d %v", count, err)
	}
	execAccess(t, pool, "ALTER TABLE job_outbox DROP CONSTRAINT reject_idempotency_fixture")
	submittedJob(t, submitWithKey("rollback", `{"type":"noop"}`), 201)
	submittedJob(t, submitWithKey("rollback", `{"type":"noop"}`), 200)
}

func TestReplayUsesCurrentAuthorizationAndApplicationScope(t *testing.T) {
	pool := useTestDB(t)
	app := "20000000-0000-0000-0000-000000000001"
	team := "10000000-0000-0000-0000-000000000001"
	sibling := uuid.NewString()
	execAccess(t, pool, "INSERT INTO applications(id,team_id,name,slug) VALUES($1,$2,'Sibling','sibling')", sibling, team)
	keyID, key := accessKey(t, pool, app)
	_, rotated := accessKey(t, pool, app)
	_, other := accessKey(t, pool, sibling)
	auth := &authServer{pool: pool, config: authConfig{PublicURL: "http://localhost:3000"}, oidc: &oidcLogin{}}
	mux := newAPIMux(auth)
	call := func(key, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/jobs", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Idempotency-Key", "same-key")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	first := submittedJob(t, call(key, `{"type":"noop"}`), 201)
	if submittedJob(t, call(rotated, `{"type":"noop"}`), 200).ID != first.ID {
		t.Fatal("rotation reset identity")
	}
	second := submittedJob(t, call(other, `{"type":"noop"}`), 201)
	if second.ID == first.ID || second.ApplicationID != sibling {
		t.Fatal("cross-application replay")
	}
	if w := call(other, `{"type":"noop","application_id":"`+app+`"}`); w.Code != 404 {
		t.Fatal("foreign application accepted")
	}
	execAccess(t, pool, "UPDATE api_keys SET revoked_at=now() WHERE id=$1", keyID)
	if w := call(key, `{"type":"noop"}`); w.Code != 401 {
		t.Fatal("revoked key replayed")
	}
	execAccess(t, pool, "UPDATE applications SET enabled=false WHERE id=$1", app)
	if w := call(rotated, `{"type":"noop"}`); w.Code != 401 {
		t.Fatal("disabled application replayed")
	}
	execAccess(t, pool, "UPDATE applications SET enabled=true WHERE id=$1", app)
	user, session, csrf := uuid.NewString(), newSecret(), newSecret()
	execAccess(t, pool, "INSERT INTO users(id,oidc_issuer,oidc_subject) VALUES($1,'https://issuer','idempotency-user')", user)
	execAccess(t, pool, "INSERT INTO team_memberships(team_id,user_id,role) VALUES($1,$2,'operator')", team, user)
	execAccess(t, pool, "INSERT INTO user_sessions(token_hash,user_id,csrf_token,expires_at) VALUES($1,$2,$3,now()+interval '1 hour')", hashSecret(session), user, csrf)
	human := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/jobs?team_id="+team, strings.NewReader(`{"type":"noop","application_id":"`+app+`"}`))
		r.Header.Set("Idempotency-Key", "same-key")
		r.Header.Set("Origin", "http://localhost:3000")
		r.Header.Set("X-CSRF-Token", csrf)
		r.AddCookie(&http.Cookie{Name: auth.config.cookieName(), Value: session})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if submittedJob(t, human(), 200).ID != first.ID {
		t.Fatal("human replay lost application identity")
	}
	execAccess(t, pool, "UPDATE team_memberships SET role='viewer' WHERE user_id=$1", user)
	if w := human(); w.Code != 403 {
		t.Fatal("viewer replayed submission")
	}
	execAccess(t, pool, "DELETE FROM team_memberships WHERE user_id=$1", user)
	if w := human(); w.Code != 404 {
		t.Fatal("removed member replayed submission")
	}
}

func TestPolicyChangeDoesNotHideAcceptedSubmission(t *testing.T) {
	pool := useTestDB(t)
	previous := executionPolicy
	t.Cleanup(func() { executionPolicy = previous })
	var err error
	executionPolicy, err = executionpolicy.New(false, []executionpolicy.Destination{{Origin: "https://receiver.test"}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"type":"http_call","payload":{"url":"https://receiver.test/run"}}`
	original := submittedJob(t, submitWithKey("policy", body), 201)
	executionPolicy = executionpolicy.DenyAll()
	if submittedJob(t, submitWithKey("policy", body), 200).ID != original.ID {
		t.Fatal("policy change hid original job")
	}
	if w := submitWithKey("new-policy", body); w.Code != 403 {
		t.Fatal("policy bypass created new job")
	}
	var count int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM jobs").Scan(&count); err != nil || count != 1 {
		t.Fatalf("unexpected records: %d %v", count, err)
	}
}

func TestIdentityValidationAndCanonicalization(t *testing.T) {
	base := Job{Type: "noop", Payload: json.RawMessage(`{"b":{"z":1,"a":2},"a":9007199254740993}`), MaxRetries: 3, TimeoutSeconds: 30}
	header := http.Header{"Idempotency-Key": []string{"Valid:key-123"}}
	identity, err := identifySubmission(header, base)
	if err != nil {
		t.Fatal(err)
	}
	same := base
	same.Payload = json.RawMessage(`{ "a": 9007199254740993, "b": {"a":2, "z":1}}`)
	equivalent, err := identifySubmission(header, same)
	if err != nil || !bytes.Equal(identity.requestHash, equivalent.requestHash) {
		t.Fatal("JSON formatting changed fingerprint")
	}
	for _, payload := range []string{`{"a":9007199254740992,"b":{"a":2,"z":1}}`, `{"a":9007199254740993,"b":{"a":2,"z":1.0}}`} {
		changed := base
		changed.Payload = json.RawMessage(payload)
		value, err := identifySubmission(header, changed)
		if err != nil || bytes.Equal(identity.requestHash, value.requestHash) {
			t.Fatal("number precision lost")
		}
	}
	for _, values := range [][]string{{""}, {"one", "two"}, {"with space"}, {" leading"}, {"a,b"}, {"nonascii-é"}, {strings.Repeat("a", 129)}} {
		if _, err := identifySubmission(http.Header{"Idempotency-Key": values}, base); err == nil {
			t.Fatalf("invalid header accepted: %q", values)
		}
	}
	if value, err := identifySubmission(http.Header{}, base); err != nil || value.keyHash != nil {
		t.Fatal("missing key rejected")
	}
}

func TestInvalidSubmissionKeysPersistNothing(t *testing.T) {
	pool := useTestDB(t)
	for _, values := range [][]string{{""}, {"one", "two"}, {"bad key"}, {strings.Repeat("a", 129)}} {
		r := fixtureRequest(httptest.NewRequest("POST", "/jobs", strings.NewReader(`{"type":"noop"}`)))
		r.Header["Idempotency-Key"] = values
		w := httptest.NewRecorder()
		createJobHandler(w, r)
		if w.Code != 400 {
			t.Fatalf("invalid key accepted: %d", w.Code)
		}
	}
	var jobs, events int
	if err := pool.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM jobs),(SELECT count(*) FROM job_outbox)").Scan(&jobs, &events); err != nil || jobs != 0 || events != 0 {
		t.Fatalf("invalid key persisted records: %d/%d %v", jobs, events, err)
	}
}

func TestSubmissionIdentityConstraintsAndMigrationRollback(t *testing.T) {
	pool := useTestDB(t)
	job := submittedJob(t, submitWithKey("immutable", `{"type":"noop"}`), 201)
	for _, query := range []string{
		"UPDATE jobs SET submission_key_hash=NULL,submission_request_hash=NULL WHERE id=$1",
		"UPDATE jobs SET submission_request_hash=decode(repeat('01',32),'hex') WHERE id=$1",
	} {
		if _, err := pool.Exec(context.Background(), query, job.ID); err == nil {
			t.Fatal("submission identity changed")
		}
	}
	for _, query := range []string{
		"INSERT INTO jobs(type,submission_key_hash) VALUES('noop',decode(repeat('01',32),'hex'))",
		"INSERT INTO jobs(type,submission_key_hash,submission_request_hash) VALUES('noop','x','y')",
	} {
		if _, err := pool.Exec(context.Background(), query); err == nil {
			t.Fatal("invalid identity accepted")
		}
	}
	for _, name := range []string{"000010_add_submission_idempotency.down.sql", "000010_add_submission_idempotency.up.sql"} {
		sql, err := os.ReadFile("../db/migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = pool.Exec(context.Background(), string(sql)); err != nil {
			t.Fatalf("apply %s: %v", name, err)
		}
	}
	var legacy bool
	if err := pool.QueryRow(context.Background(), "SELECT submission_key_hash IS NULL AND submission_request_hash IS NULL FROM jobs WHERE id=$1", job.ID).Scan(&legacy); err != nil || !legacy {
		t.Fatalf("migration lost job or guessed identity: %v", err)
	}
}
