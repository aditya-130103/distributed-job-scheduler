package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
)

type managedPerson struct{ id, token, csrf string }

func TestPlatformManagement(t *testing.T) {
	pool := useTestDB(t)
	auth := &authServer{pool: pool, config: authConfig{PublicURL: "http://localhost:3000"}, oidc: &oidcLogin{}}
	mux := newAPIMux(auth)
	person := func(name string, admin bool) managedPerson {
		t.Helper()
		p := managedPerson{uuid.NewString(), newSecret(), newSecret()}
		execAccess(t, pool, "INSERT INTO users(id,oidc_issuer,oidc_subject,name,email,email_verified,platform_admin) VALUES($1,'https://issuer.test',$5,$2,$3,true,$4)", p.id, name, name+"@example.test", admin, p.id)
		execAccess(t, pool, "INSERT INTO user_sessions(token_hash,user_id,csrf_token,expires_at) VALUES($1,$2,$3,now()+interval '1 day')", hashSecret(p.token), p.id, p.csrf)
		return p
	}
	admin, owner, second, viewer := person("admin", true), person("owner", false), person("second", false), person("viewer", false)
	rawCall := func(p managedPerson, method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.AddCookie(&http.Cookie{Name: auth.config.cookieName(), Value: p.token})
		req.Header.Set("Origin", auth.config.PublicURL)
		req.Header.Set("X-CSRF-Token", p.csrf)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		return w
	}
	call := func(p managedPerson, method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := rawCall(p, method, path, body)
		if w.Code != want {
			t.Fatalf("%s %s want %d got %d %s", method, path, want, w.Code, w.Body)
		}
		return w
	}
	body := fmt.Sprintf(`{"name":"Payments","slug":"payments","owner_user_id":%q}`, owner.id)
	call(owner, "POST", "/platform/teams", body, 403)
	response := call(admin, "POST", "/platform/teams", body, 201)
	var created struct{ ID string }
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	team := created.ID
	base := "/teams/" + team
	call(admin, "POST", "/platform/teams", body, 409)
	call(admin, "GET", "/jobs?team_id="+team, "", 404) // Platform administration is not a data-access bypass.
	call(owner, "GET", "/jobs?team_id="+team, "", 200)
	call(owner, "GET", base+"/members", "", 200)
	call(viewer, "GET", base+"/members", "", 404)
	call(owner, "GET", "/directory?team_id="+team+"&email=viewer@example.test", "", 200)
	call(viewer, "GET", "/directory?team_id="+team+"&email=owner@example.test", "", 404)
	execAccess(t, pool, "UPDATE users SET email_verified=false WHERE id=$1", viewer.id)
	unverified := call(admin, "GET", "/directory?email=viewer@example.test", "", 200)
	if strings.TrimSpace(unverified.Body.String()) != "[]" {
		t.Fatal("unverified directory identity returned")
	}
	execAccess(t, pool, "UPDATE users SET email_verified=true WHERE id=$1", viewer.id)
	member := func(p managedPerson, role string) string { return fmt.Sprintf(`{"user_id":%q,"role":%q}`, p.id, role) }
	call(owner, "PUT", base+"/members", member(viewer, "viewer"), 204)
	call(viewer, "POST", base+"/applications", `{"name":"Bad","slug":"bad"}`, 403)
	call(owner, "PUT", base+"/members", member(owner, "viewer"), 409)
	call(owner, "DELETE", base+"/members/"+owner.id, "", 409)
	response = call(owner, "POST", base+"/applications", `{"name":"Billing","slug":"billing"}`, 201)
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	app := created.ID
	keyPath := base + "/applications/" + app + "/keys"
	response = call(owner, "POST", keyPath, `{"name":"Production client","days":30}`, 201)
	var key struct {
		ID     string
		APIKey string `json:"api_key"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &key); err != nil {
		t.Fatal(err)
	}
	listed := call(owner, "GET", keyPath, "", 200)
	secret := strings.Split(key.APIKey, ".")[1]
	if strings.Contains(listed.Body.String(), secret) || strings.Contains(listed.Body.String(), "secret_hash") {
		t.Fatal("key material leaked in listing")
	}
	keyRequest := func(method, path, body string, want int) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key.APIKey)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("key %s %s want %d got %d %s", method, path, want, w.Code, w.Body)
		}
	}
	keyRequest("POST", keyPath, `{"name":"Escalation","days":30}`, 403)
	keyRequest("GET", "/platform/teams", "", 403)
	keyRequest("POST", "/jobs", `{"type":"noop"}`, 201)
	call(owner, "POST", "/jobs?team_id="+team, fmt.Sprintf(`{"type":"noop","application_id":%q}`, app), 201)
	foreignTeam := "10000000-0000-0000-0000-000000000001"
	foreignApp := "20000000-0000-0000-0000-000000000001"
	call(owner, "POST", "/teams/"+foreignTeam+"/applications", `{"name":"Other","slug":"other"}`, 404)
	call(owner, "GET", base+"/applications/"+foreignApp+"/keys", "", 404)
	call(owner, "PATCH", base+"/applications/"+foreignApp, `{"enabled":false}`, 404)
	call(owner, "DELETE", base+"/applications/"+foreignApp+"/keys/"+key.ID, "", 404)
	// Revocation and disabled application state act on the next authentication.
	call(owner, "PATCH", base+"/applications/"+app, `{"enabled":false}`, 204)
	keyRequest("GET", "/jobs", "", 401)
	call(owner, "POST", keyPath, `{"name":"Disabled app key","days":30}`, 404)
	call(owner, "PATCH", base+"/applications/"+app, `{"enabled":true}`, 204)
	call(owner, "DELETE", keyPath+"/"+key.ID, "", 204)
	keyRequest("GET", "/jobs", "", 401)
	call(owner, "DELETE", base+"/members/"+viewer.id, "", 204)
	call(viewer, "GET", base+"/audit", "", 404)
	call(admin, "GET", base+"/audit", "", 404)
	// Display labels also work for removed members and revoked keys.
	history := call(owner, "GET", base+"/audit", "", 200)
	for _, action := range []string{"team.created", "application.created", "member.changed", "key.created", "key.revoked"} {
		if !strings.Contains(history.Body.String(), action) {
			t.Fatalf("missing audit %s", action)
		}
	}
	if strings.Contains(history.Body.String(), secret) {
		t.Fatal("audit leaked key secret")
	}
	var events []struct {
		Action          string
		ActorEmail      string `json:"actor_email"`
		MemberName      string `json:"member_name"`
		ApplicationName string `json:"application_name"`
		KeyName         string `json:"key_name"`
	}
	if err := json.Unmarshal(history.Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, event := range events {
		seen[event.Action] = true
		switch event.Action {
		case "team.created":
			if event.MemberName != "owner" || event.ActorEmail != "admin@example.test" {
				t.Fatalf("team owner label: %+v", event)
			}
		case "member.changed", "member.removed":
			if event.MemberName != "viewer" {
				t.Fatalf("historical member label: %+v", event)
			}
		case "application.created", "application.state_changed":
			if event.ApplicationName != "Billing" {
				t.Fatalf("application label: %+v", event)
			}
		case "key.created", "key.revoked":
			if event.ApplicationName != "Billing" || event.KeyName != "Production client" {
				t.Fatalf("key label: %+v", event)
			}
		}
	}
	if !seen["member.removed"] || !seen["key.revoked"] {
		t.Fatal("missing historical access changes")
	}
	// Even an inconsistent legacy record cannot resolve another team's key.
	foreignKey, _ := accessKey(t, pool, foreignApp)
	execAccess(t, pool, "UPDATE api_keys SET name='Foreign secret client' WHERE id=$1", foreignKey)
	execAccess(t, pool, "INSERT INTO access_audit(team_id,actor_user_id,action,resource_id) VALUES($1,$2,'key.revoked',$3)", team, owner.id, foreignKey)
	history = call(owner, "GET", base+"/audit", "", 200)
	if strings.Contains(history.Body.String(), "Foreign secret client") {
		t.Fatal("cross-team key label leaked")
	}
	// A management mutation rolls back if its audit record cannot be committed.
	execAccess(t, pool, "ALTER TABLE access_audit ADD CONSTRAINT reject_test_audit CHECK(action<>'application.created') NOT VALID")
	call(owner, "POST", base+"/applications", `{"name":"Must rollback","slug":"rollback"}`, 503)
	var exists bool
	if err := pool.QueryRow(context.Background(), "SELECT EXISTS(SELECT 1 FROM applications WHERE team_id=$1 AND slug='rollback')", team).Scan(&exists); err != nil || exists {
		t.Fatalf("non-atomic audit %v %v", exists, err)
	}
	execAccess(t, pool, "ALTER TABLE access_audit DROP CONSTRAINT reject_test_audit")
	// Concurrent self-demotions leave one owner, even when both started as owners.
	call(owner, "PUT", base+"/members", member(second, "owner"), 204)
	var wg sync.WaitGroup
	codes := make(chan int, 2)
	start := make(chan struct{})
	for _, p := range []managedPerson{owner, second} {
		wg.Add(1)
		go func(p managedPerson) {
			defer wg.Done()
			<-start
			codes <- rawCall(p, "PUT", base+"/members", member(p, "viewer")).Code
		}(p)
	}
	close(start)
	wg.Wait()
	close(codes)
	counts := map[int]int{}
	for code := range codes {
		counts[code]++
	}
	if counts[204] != 1 || counts[409] != 1 {
		t.Fatalf("owner race: %v", counts)
	}
	var owners int
	if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM team_memberships WHERE team_id=$1 AND role='owner'", team).Scan(&owners); err != nil || owners != 1 {
		t.Fatalf("lost last owner: %d %v", owners, err)
	}
	call(admin, "POST", "/platform/teams/"+team+"/first-owner", member(admin, "owner"), 400) // unknown role field must not be accepted
	call(admin, "POST", "/platform/teams/"+team+"/first-owner", fmt.Sprintf(`{"user_id":%q}`, admin.id), 409)
	call(admin, "POST", "/platform/teams/"+foreignTeam+"/first-owner", fmt.Sprintf(`{"user_id":%q}`, admin.id), 204)
	execAccess(t, pool, "UPDATE users SET platform_admin=false WHERE id=$1", admin.id)
	call(admin, "GET", "/platform/teams", "", 403)
}
