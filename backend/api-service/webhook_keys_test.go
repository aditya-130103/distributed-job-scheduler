package main

import (
	"context"
	"encoding/json"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"github.com/google/uuid"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestWebhookKeyOwnershipRotationAndAudit(t *testing.T) {
	pool := useTestDB(t)
	const team = "10000000-0000-0000-0000-000000000001"
	const app = "20000000-0000-0000-0000-000000000001"
	const old = "30000000-0000-0000-0000-000000000001"
	auth := &authServer{pool: pool, config: authConfig{PublicURL: "http://localhost:3000"}, oidc: &oidcLogin{}}
	mux := newAPIMux(auth)
	person := func(role string) managedPerson {
		p := managedPerson{uuid.NewString(), newSecret(), newSecret()}
		execAccess(t, pool, "INSERT INTO users(id,oidc_issuer,oidc_subject,name,email,email_verified) VALUES($1,'https://issuer.test',$2,'Tester','tester@example.test',true)", p.id, p.id)
		execAccess(t, pool, "INSERT INTO user_sessions(token_hash,user_id,csrf_token,expires_at) VALUES($1,$2,$3,now()+interval '1 day')", hashSecret(p.token), p.id, p.csrf)
		if role != "" {
			execAccess(t, pool, "INSERT INTO team_memberships(team_id,user_id,role) VALUES($1,$2,$3)", team, p.id, role)
		}
		return p
	}
	owner, viewer, outsider := person("owner"), person("viewer"), person("")
	path := "/teams/" + team + "/applications/" + app + "/webhook-keys"
	raw := func(p managedPerson, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: auth.config.cookieName(), Value: p.token})
		r.Header.Set("Origin", auth.config.PublicURL)
		r.Header.Set("X-CSRF-Token", p.csrf)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	call := func(p managedPerson, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := raw(p, method, path, body)
		if w.Code != want {
			t.Fatalf("%s %s: expected %d got %d %s", method, path, want, w.Code, w.Body)
		}
		return w
	}
	call(viewer, "POST", path, "", 403)
	call(outsider, "GET", path, "", 404)
	invalid := owner
	invalid.csrf = "wrong"
	call(invalid, "POST", path, "", 403)
	_, machine := accessKey(t, pool, app)
	r := httptest.NewRequest("POST", path, nil)
	r.Header.Set("Authorization", "Bearer "+machine)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("machine key managed signing keys")
	}
	foreign := uuid.NewString()
	execAccess(t, pool, "INSERT INTO teams(id,name,slug) VALUES($1,'Other','other')", foreign)
	foreignApp := uuid.NewString()
	execAccess(t, pool, "INSERT INTO applications(id,team_id,name,slug) VALUES($1,$2,'Other','other')", foreignApp, foreign)
	call(owner, "GET", "/teams/"+team+"/applications/"+foreignApp+"/webhook-keys", "", 404)
	// Team lock plus partial uniqueness admits only one pending key.
	responses := make(chan *httptest.ResponseRecorder, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); responses <- raw(owner, "POST", path, "") }()
	}
	wg.Wait()
	close(responses)
	var staged struct{ ID, Secret string }
	created := 0
	for result := range responses {
		if result.Code == 201 {
			created++
			if err := json.Unmarshal(result.Body.Bytes(), &staged); err != nil {
				t.Fatal(err)
			}
			if result.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("secret response cacheable")
			}
		} else if result.Code != 409 {
			t.Fatalf("stage returned %d", result.Code)
		}
	}
	if created != 1 || staged.ID == "" {
		t.Fatal("concurrent staging broke uniqueness")
	}
	secret, err := webhooks.DecodeSecret(staged.Secret)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := signingRoots.Derive("test", app, staged.ID)
	if err != nil || string(secret) != string(derived) {
		t.Fatal("wrong application secret")
	}
	listed := call(owner, "GET", path, "", 200)
	if strings.Contains(listed.Body.String(), "whsec_") || strings.Contains(listed.Body.String(), "root_key_id") {
		t.Fatal("key material in metadata")
	}
	activate := path + "/" + staged.ID + "/activate"
	call(owner, "POST", activate, `{"overlap_minutes":2}`, 400)
	// Audit failure must roll back both key state changes.
	execAccess(t, pool, "ALTER TABLE access_audit ADD CONSTRAINT signing_audit_failure CHECK(action<>'webhook_key.activated') NOT VALID")
	call(owner, "POST", activate, `{}`, 503)
	var state string
	if err = pool.QueryRow(context.Background(), "SELECT state FROM webhook_signing_keys WHERE id=$1", old).Scan(&state); err != nil || state != "active" {
		t.Fatal("partial rotation committed")
	}
	execAccess(t, pool, "ALTER TABLE access_audit DROP CONSTRAINT signing_audit_failure")
	call(owner, "POST", activate, `{"overlap_minutes":60}`, 204)
	call(owner, "POST", activate, `{"overlap_minutes":5}`, 204)
	var retire time.Time
	if err = pool.QueryRow(context.Background(), "SELECT state,retire_at FROM webhook_signing_keys WHERE id=$1", old).Scan(&state, &retire); err != nil || state != "retiring" || time.Until(retire) < 59*time.Minute {
		t.Fatal("rotation overlap missing or changed on repeated activation")
	}
	history := call(owner, "GET", "/teams/"+team+"/audit", "", 200)
	if !strings.Contains(history.Body.String(), "webhook_key.activated") || !strings.Contains(history.Body.String(), `"application_name":"Fixture"`) || strings.Contains(history.Body.String(), staged.Secret) {
		t.Fatal("audit missing application context or leaked key")
	}
	call(owner, "DELETE", path+"/"+staged.ID, "", 204)
	call(owner, "DELETE", path+"/"+staged.ID, "", 204)
	call(owner, "POST", activate, `{}`, 409)
	if err = requireCallbackSigning(context.Background(), pool, app, "https://receiver.test/callback"); err == nil {
		t.Fatal("revoked signing key admitted new callback")
	}
}
func TestCallbackAdmissionPreservesSubmissionReplay(t *testing.T) {
	pool := useTestDB(t)
	previous := executionPolicy
	t.Cleanup(func() { executionPolicy = previous })
	var err error
	executionPolicy, err = executionpolicy.New(false, []executionpolicy.Destination{{Origin: "https://receiver.example"}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"type":"noop","callback_url":"https://receiver.example/callback"}`
	original := submittedJob(t, submitWithKey("callback:one", body), 201)
	execAccess(t, pool, "UPDATE webhook_signing_keys SET state='revoked',revoked_at=now()")
	if submittedJob(t, submitWithKey("callback:one", body), 200).ID != original.ID {
		t.Fatal("existing submission not replayed")
	}
	if response := submitWithKey("callback:two", body); response.Code != 409 {
		t.Fatalf("missing key: %d", response.Code)
	}
	r := fixtureRequest(httptest.NewRequest("PUT", "/jobs/"+original.ID, strings.NewReader(`{"callback_url":"https://receiver.example/other"}`)))
	r.SetPathValue("id", original.ID)
	w := httptest.NewRecorder()
	updateJobHandler(w, r)
	if w.Code != 409 {
		t.Fatalf("missing key edit: %d", w.Code)
	}
	r = fixtureRequest(httptest.NewRequest("PUT", "/jobs/"+original.ID, strings.NewReader(`{"callback_url":""}`)))
	r.SetPathValue("id", original.ID)
	w = httptest.NewRecorder()
	updateJobHandler(w, r)
	if w.Code != 200 {
		t.Fatalf("callback removal: %d", w.Code)
	}
	execAccess(t, pool, "UPDATE webhook_signing_keys SET state='active',revoked_at=NULL")
	signingRoots = nil
	if response := submitWithKey("callback:three", body); response.Code != 503 {
		t.Fatalf("missing root: %d", response.Code)
	}
	submittedJob(t, submitWithKey("without-callback", `{"type":"noop"}`), 201)
}
