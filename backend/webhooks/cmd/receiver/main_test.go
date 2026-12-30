package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"github.com/jackc/pgx/v5/pgxpool"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

const fixtureApp = "20000000-0000-0000-0000-000000000001"
const fixtureKey = "30000000-0000-0000-0000-000000000001"
const fixtureEvent = "40000000-0000-0000-0000-000000000001"
const fixtureJob = "50000000-0000-0000-0000-000000000001"

func receiverDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	address := os.Getenv("TEST_DATABASE_URL")
	if address == "" {
		t.Skip("set TEST_DATABASE_URL for durable receiver integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	var suffix [8]byte
	if _, err = rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "receiver_test_" + hex.EncodeToString(suffix[:])
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer admin.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	cfg, err := pgxpool.ParseConfig(address)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	sql, err := os.ReadFile("schema.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	return pool
}
func TestReceiverDurableInboxConcurrencyRotationAndRollback(t *testing.T) {
	pool := receiverDB(t)
	keyFile := filepath.Join(t.TempDir(), "keys.json")
	secret := bytes.Repeat([]byte{9}, 32)
	save := func(keys map[string]webhooks.ReceiverKey) {
		t.Helper()
		raw, err := json.Marshal(keys)
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(keyFile, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	save(map[string]webhooks.ReceiverKey{fixtureKey: {Secret: webhooks.EncodeSecret(secret)}})
	s := &receiver{pool: pool, app: fixtureApp, keyFile: keyFile}
	body := []byte(`{"event_id":"` + fixtureEvent + `","job_id":"` + fixtureJob + `","status":"completed"}`)
	call := func(target *receiver, body []byte, event, key string, secret []byte) int {
		r := httptest.NewRequest("POST", "/callbacks", bytes.NewReader(body))
		if err := webhooks.Sign(r.Header, body, secret, fixtureApp, key, event, time.Now()); err != nil {
			t.Error(err)
			return 0
		}
		w := httptest.NewRecorder()
		target.ServeHTTP(w, r)
		return w.Code
	}
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if status := call(s, body, fixtureEvent, fixtureKey, secret); status != 204 {
				t.Errorf("duplicate returned %d", status)
			}
		}()
	}
	wg.Wait()
	counts := func(inbox, results int) {
		t.Helper()
		var a, b int
		if err := pool.QueryRow(context.Background(), "SELECT (SELECT count(*) FROM callback_inbox),(SELECT count(*) FROM callback_results)").Scan(&a, &b); err != nil || a != inbox || b != results {
			t.Fatalf("inbox/results %d/%d: %v", a, b, err)
		}
	}
	counts(1, 1)
	// Reconnect to the same schema: deduplication is not held in process memory.
	reconnected, err := pgxpool.NewWithConfig(context.Background(), pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	defer reconnected.Close()
	restarted := &receiver{pool: reconnected, app: fixtureApp, keyFile: keyFile}
	if got := call(restarted, body, fixtureEvent, fixtureKey, secret); got != 204 {
		t.Fatalf("restart duplicate %d", got)
	}
	newKey := "30000000-0000-0000-0000-000000000002"
	newSecret := bytes.Repeat([]byte{8}, 32)
	save(map[string]webhooks.ReceiverKey{fixtureKey: {Secret: webhooks.EncodeSecret(secret), NotAfter: time.Now().Add(time.Hour)}, newKey: {Secret: webhooks.EncodeSecret(newSecret)}})
	if got := call(restarted, body, fixtureEvent, newKey, newSecret); got != 204 {
		t.Fatalf("rotation duplicate %d", got)
	}
	save(map[string]webhooks.ReceiverKey{newKey: {Secret: webhooks.EncodeSecret(newSecret)}})
	if got := call(restarted, body, fixtureEvent, fixtureKey, secret); got != 401 {
		t.Fatalf("revoked key %d", got)
	}
	changed := bytes.Replace(body, []byte("completed"), []byte("failed"), 1)
	if got := call(restarted, changed, fixtureEvent, newKey, newSecret); got != 409 {
		t.Fatalf("event content conflict %d", got)
	}
	counts(1, 1)
	if _, err = pool.Exec(context.Background(), "ALTER TABLE callback_results ADD CONSTRAINT reject_failed CHECK(status='completed')"); err != nil {
		t.Fatal(err)
	}
	second := "40000000-0000-0000-0000-000000000002"
	failed := bytes.Replace(changed, []byte(fixtureEvent), []byte(second), 1)
	if got := call(restarted, failed, second, newKey, newSecret); got != 503 {
		t.Fatalf("transaction failure %d", got)
	}
	counts(1, 1)
	if _, err = pool.Exec(context.Background(), "ALTER TABLE callback_results DROP CONSTRAINT reject_failed"); err != nil {
		t.Fatal(err)
	}
	if got := call(restarted, failed, second, newKey, newSecret); got != 204 {
		t.Fatalf("retry after rollback %d", got)
	}
	counts(2, 2)
	if err = os.WriteFile(keyFile, []byte("broken"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := call(restarted, body, fixtureEvent, newKey, newSecret); got != 503 {
		t.Fatalf("bad receiver configuration %d", got)
	}
}
