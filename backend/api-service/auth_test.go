package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func execAccess(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}
func accessKey(t *testing.T, pool *pgxpool.Pool, app string) (string, string) {
	t.Helper()
	id, secret := uuid.NewString(), newSecret()
	execAccess(t, pool, "INSERT INTO api_keys(id,application_id,secret_hash,expires_at) VALUES($1,$2,$3,now()+interval '1 day')", id, app, hashSecret(secret))
	return id, "sj_" + id + "." + secret
}
func TestApplicationAndTeamAccess(t *testing.T) {
	pool := useTestDB(t)
	teamA := "10000000-0000-0000-0000-000000000001"
	appA := "20000000-0000-0000-0000-000000000001"
	teamB, appB, appSibling := uuid.NewString(), uuid.NewString(), uuid.NewString()
	execAccess(t, pool, "INSERT INTO teams(id,name,slug) VALUES($1,'B','b')", teamB)
	execAccess(t, pool, "INSERT INTO applications(id,team_id,name,slug) VALUES($1,$2,'B','b'),($3,$4,'Sibling','sibling')", appB, teamB, appSibling, teamA)
	keyID, keyA := accessKey(t, pool, appA)
	_, keyB := accessKey(t, pool, appB)
	_, siblingKey := accessKey(t, pool, appSibling)
	auth := &authServer{pool: pool, config: authConfig{PublicURL: "http://localhost:3000"}, oidc: &oidcLogin{}}
	mux := newAPIMux(auth)
	call := func(method, path, body, key, cookie, csrf, origin string, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: auth.config.cookieName(), Value: cookie})
		}
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: want %d got %d %s", method, path, want, w.Code, w.Body)
		}
		return w
	}
	for _, path := range []string{"/jobs", "/jobs/summary", "/me", "/teams", "/jobs/" + uuid.NewString() + "/notification"} {
		call("GET", path, "", "", "", "", "", 401)
	}
	call("GET", "/metrics", "", "", "", "", "", 404)
	call("GET", "/jobs", "", "bad", "", "", "", 401)
	call("GET", "/jobs", "", "sj_"+keyID+"."+newSecret(), "", "", "", 401)
	body := call("POST", "/jobs", `{"type":"noop"}`, keyA, "", "", "", 201)
	var job Job
	if err := json.Unmarshal(body.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	if job.TeamID != teamA || job.ApplicationID != appA {
		t.Fatal("server lost key ownership")
	}
	call("POST", "/jobs", `{"type":"noop","team_id":"`+teamB+`"}`, keyA, "", "", "", 400)
	call("POST", "/jobs", `{"type":"noop","application_id":"`+appB+`"}`, keyA, "", "", "", 404)
	call("GET", "/jobs?application_id="+appSibling, "", keyA, "", "", "", 404)
	execAccess(t, pool, "INSERT INTO webhook_deliveries(job_id,callback_url,payload,status) VALUES($1,'https://example.test/callback','{}','exhausted')", job.ID)
	call("GET", "/jobs/"+job.ID+"/notification", "", keyA, "", "", "", 200)
	for _, other := range []string{keyB, siblingKey} {
		for _, item := range []struct{ method, suffix, body string }{{"GET", "", ""}, {"PUT", "", `{}`}, {"POST", "/cancel", ""}, {"GET", "/notification", ""}, {"POST", "/notification/replay", ""}} {
			call(item.method, "/jobs/"+job.ID+item.suffix, item.body, other, "", "", "", 404)
		}
		listed := call("GET", "/jobs", "", other, "", "", "", 200)
		if strings.Contains(listed.Body.String(), job.ID) {
			t.Fatal("cross application list leak")
		}
		summary := call("GET", "/jobs/summary", "", other, "", "", "", 200)
		if !strings.Contains(summary.Body.String(), `"total":0`) {
			t.Fatal("summary leak")
		}
	}
	call("POST", "/jobs/"+job.ID+"/notification/replay", "", keyA, "", "", "", 202)
	call("POST", "/jobs/"+job.ID+"/notification/replay", "", keyB, "", "", "", 404)
	call("POST", "/jobs/"+job.ID+"/notification/replay", "", keyA, "", "", "", 409)
	// Terminal conflict paths must not reveal a foreign job either.
	execAccess(t, pool, "UPDATE jobs SET status='completed' WHERE id=$1", job.ID)
	call("POST", "/jobs/"+job.ID+"/cancel", "", keyB, "", "", "", 404)
	call("POST", "/jobs/"+job.ID+"/cancel", "", keyA, "", "", "", 409)
	// Pagination remains scoped and counts do not depend on the page.
	call("POST", "/jobs", `{"type":"noop"}`, keyA, "", "", "", 201)
	first := call("GET", "/jobs?limit=1", "", keyA, "", "", "", 200)
	var page struct {
		Jobs []Job  `json:"jobs"`
		Next string `json:"next_cursor"`
	}
	if err := json.Unmarshal(first.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Jobs) != 1 || page.Next == "" {
		t.Fatal("missing cursor")
	}
	second := call("GET", "/jobs?limit=1&cursor="+page.Next, "", keyA, "", "", "", 200)
	if strings.Contains(second.Body.String(), page.Jobs[0].ID) {
		t.Fatal("page repeated")
	}
	call("GET", "/jobs?cursor="+page.Next, "", keyB, "", "", "", 400)
	call("GET", "/jobs?limit=201", "", keyA, "", "", "", 400)
	call("POST", "/jobs", `{"type":"noop"}`, siblingKey, "", "", "", 201)
	// Same person has different capabilities in two teams.
	user, session, csrf := uuid.NewString(), newSecret(), newSecret()
	execAccess(t, pool, "INSERT INTO users(id,oidc_issuer,oidc_subject) VALUES($1,'https://issuer','user')", user)
	execAccess(t, pool, "INSERT INTO team_memberships(team_id,user_id,role) VALUES($1,$3,'viewer'),($2,$3,'operator')", teamA, teamB, user)
	execAccess(t, pool, "INSERT INTO user_sessions(token_hash,user_id,csrf_token,expires_at) VALUES($1,$2,$3,now()+interval '1 hour')", hashSecret(session), user, csrf)
	origin := "http://localhost:3000"
	aQuery := "?team_id=" + teamA
	bQuery := "?team_id=" + teamB
	call("GET", "/teams", "", "", session, "", "", 200)
	humanList := call("GET", "/jobs"+aQuery, "", "", session, "", "", 200)
	if !strings.Contains(humanList.Body.String(), appA) || !strings.Contains(humanList.Body.String(), appSibling) {
		t.Fatal("team member cannot see all team applications")
	}
	call("GET", "/jobs", "", "", session, "", "", 400)
	call("GET", "/jobs"+aQuery+"&application_id="+appB, "", "", session, "", "", 404)
	for _, item := range []struct{ method, path, body string }{{"POST", "/jobs", `{"type":"noop","application_id":"` + appA + `"}`}, {"PUT", "/jobs/" + job.ID, `{}`}, {"POST", "/jobs/" + job.ID + "/cancel", ""}, {"POST", "/jobs/" + job.ID + "/notification/replay", ""}} {
		call(item.method, item.path+aQuery, item.body, "", session, csrf, origin, 403)
	}
	createB := fmt.Sprintf(`{"type":"noop","application_id":%q}`, appB)
	call("POST", "/jobs"+bQuery, createB, "", session, "", origin, 403)
	call("POST", "/jobs"+bQuery, createB, "", session, csrf, "https://evil.example", 403)
	call("POST", "/jobs"+bQuery, createB, "", session, csrf, origin, 201)
	call("GET", "/jobs"+aQuery, "", keyA, session, "", "", 401)
	execAccess(t, pool, "DELETE FROM team_memberships WHERE team_id=$1 AND user_id=$2", teamA, user)
	call("GET", "/jobs"+aQuery, "", "", session, "", "", 404)
	execAccess(t, pool, "UPDATE users SET enabled=false WHERE id=$1", user)
	call("GET", "/me", "", "", session, "", "", 401)
	execAccess(t, pool, "UPDATE users SET enabled=true WHERE id=$1", user)
	call("POST", "/auth/logout", "", "", session, csrf, origin, 204)
	call("GET", "/me", "", "", session, "", "", 401)
	_, rotatedKey := accessKey(t, pool, appA)
	call("GET", "/jobs/"+job.ID, "", rotatedKey, "", "", "", 200)
	execAccess(t, pool, "UPDATE api_keys SET expires_at=now()-interval '1 second' WHERE id=$1", keyID)
	call("GET", "/jobs", "", keyA, "", "", "", 401)
	execAccess(t, pool, "UPDATE api_keys SET expires_at=now()+interval '1 day',revoked_at=now() WHERE id=$1", keyID)
	call("GET", "/jobs", "", keyA, "", "", "", 401)
	call("GET", "/jobs/"+job.ID, "", rotatedKey, "", "", "", 200)
	execAccess(t, pool, "UPDATE applications SET enabled=false WHERE id=$1", appSibling)
	call("GET", "/jobs", "", siblingKey, "", "", "", 401)
	execAccess(t, pool, "UPDATE teams SET enabled=false WHERE id=$1", teamB)
	call("GET", "/jobs", "", keyB, "", "", "", 401)
	execAccess(t, pool, "UPDATE teams SET enabled=true WHERE id=$1", teamB)
	pool.Close()
	call("GET", "/jobs", "", keyB, "", "", "", 503)
}
