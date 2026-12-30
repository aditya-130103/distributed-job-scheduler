package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	redis "github.com/redis/go-redis/v9"
)

func integrationDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	address := os.Getenv("TEST_DATABASE_URL")
	if address == "" {
		t.Skip("set TEST_DATABASE_URL to run PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	admin, err := pgxpool.New(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	schema := "scheduler_test_" + hex.EncodeToString(suffix[:])
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		defer admin.Close()
		cleanCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.Exec(cleanCtx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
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
	migrations, err := filepath.Glob("../db/migrations/*.up.sql")
	if err != nil || len(migrations) == 0 {
		t.Fatalf("find migrations: %v", err)
	}
	for _, path := range migrations {
		migration, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, string(migration)); err != nil {
			t.Fatalf("apply %s: %v", path, err)
		}
	}
	// Test-only ownership defaults keep existing recovery fixtures concise.
	// Production migrations never create a fallback team or application.
	if _, err := pool.Exec(ctx, `
 INSERT INTO teams(id,name,slug) VALUES('10000000-0000-0000-0000-000000000001','Fixture','fixture');
 INSERT INTO applications(id,team_id,name,slug) VALUES('20000000-0000-0000-0000-000000000001','10000000-0000-0000-0000-000000000001','Fixture','fixture');
 INSERT INTO webhook_signing_keys(id,application_id,root_key_id,state,activated_at) VALUES('30000000-0000-0000-0000-000000000001','20000000-0000-0000-0000-000000000001','test','active',now());
 ALTER TABLE jobs ALTER COLUMN team_id SET DEFAULT '10000000-0000-0000-0000-000000000001';
 ALTER TABLE jobs ALTER COLUMN application_id SET DEFAULT '20000000-0000-0000-0000-000000000001';`); err != nil {
		t.Fatal(err)
	}
	return pool
}

// Use a disposable Redis instance: the fixed application stream names are
// cleared between sequential tests. Do not point TEST_REDIS_ADDR at live data.
func integrationRedis(t *testing.T) *redis.Client {
	t.Helper()
	address := os.Getenv("TEST_REDIS_ADDR")
	if address == "" {
		t.Skip("set TEST_REDIS_ADDR to a disposable Redis instance")
	}
	client := redis.NewClient(&redis.Options{Addr: address, MaxRetries: -1, ContextTimeoutEnabled: true, DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := client.Del(ctx, "jobs", "jobs:dlq").Err(); err != nil {
			t.Error(err)
		}
		_ = client.Close()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	if err := client.Del(ctx, "jobs", "jobs:dlq").Err(); err != nil {
		t.Fatal(err)
	}
	return client
}
