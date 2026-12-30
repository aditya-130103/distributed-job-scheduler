package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/database/postgres"
)

func TestOutboxMigration(t *testing.T) {
	rawURL := os.Getenv("TEST_DATABASE_URL")
	if rawURL == "" {
		t.Skip("TEST_DATABASE_URL is required for PostgreSQL integration tests")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := sql.Open("postgres", rawURL)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	schema := "migration_test_" + hex.EncodeToString(suffix[:])
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	conn, err := sql.Open("postgres", parsed.String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	driver, err := postgres.WithInstance(conn, &postgres.Config{SchemaName: schema})
	if err != nil {
		t.Fatal(err)
	}
	migration, err := migrate.NewWithDatabaseInstance("file://migrations", "postgres", driver)
	if err != nil {
		t.Fatal(err)
	}
	defer migration.Close()
	for i := 0; i < 2; i++ {
		if err := migration.Migrate(6); err != nil && err != migrate.ErrNoChange {
			t.Fatalf("migration run %d: %v", i+1, err)
		}
	}
	var jobID string
	if err := conn.QueryRowContext(ctx, "INSERT INTO jobs (type) VALUES ('noop') RETURNING id").Scan(&jobID); err != nil {
		t.Fatal(err)
	}
	insert := "INSERT INTO job_outbox (job_id, attempt, topic) VALUES ($1, 0, 'jobs')"
	if _, err := conn.ExecContext(ctx, insert, jobID); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, insert, jobID); err == nil {
		t.Fatal("duplicate attempt publication must violate uniqueness")
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO job_outbox (job_id, attempt, topic) VALUES ($1, 1, 'jobs')", jobID); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		"INSERT INTO job_outbox (job_id, attempt, topic) VALUES ($1, -1, 'jobs')",
		"INSERT INTO job_outbox (job_id, attempt, topic) VALUES ($1, 2, 'unknown')",
		"UPDATE job_outbox SET claim_token=gen_random_uuid() WHERE job_id=$1",
	} {
		if _, err := conn.ExecContext(ctx, statement, jobID); err == nil {
			t.Errorf("constraint should reject %s", statement)
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var rolledBackID string
	if err := tx.QueryRowContext(ctx, "INSERT INTO jobs (type) VALUES ('noop') RETURNING id").Scan(&rolledBackID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, insert, rolledBackID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"jobs", "job_outbox"} {
		column := "id"
		if table == "job_outbox" {
			column = "job_id"
		}
		var count int
		if err := conn.QueryRowContext(ctx, fmt.Sprintf("SELECT count(*) FROM %s WHERE %s=$1", table, column), rolledBackID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Errorf("rollback left %d rows in %s", count, table)
		}
	}
	// Lease metadata is additive. Existing rows are not assigned guessed expiry.
	var unleased bool
	if err := conn.QueryRowContext(ctx, "SELECT lease_expires_at IS NULL AND worker_id IS NULL AND execution_deadline IS NULL FROM jobs WHERE id=$1", jobID).Scan(&unleased); err != nil || !unleased {
		t.Fatalf("legacy lease: %v %v", unleased, err)
	}
	if _, err := conn.ExecContext(ctx, "UPDATE jobs SET lease_expires_at=now() WHERE id=$1", jobID); err == nil {
		t.Fatal("partial lease metadata accepted")
	}
	if _, err := conn.ExecContext(ctx, `UPDATE jobs SET status='running',execution_token=gen_random_uuid(),worker_id='migration-worker',
		lease_expires_at=now()+interval '30 seconds',execution_deadline=now()+interval '1 minute' WHERE id=$1`, jobID); err != nil {
		t.Fatal(err)
	}
	if err := migration.Migrate(4); err != nil {
		t.Fatalf("execution lease rollback: %v", err)
	}
	var leaseColumns int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema=$1 AND table_name='jobs'
		AND column_name IN ('worker_id','lease_expires_at','execution_deadline')`, schema).Scan(&leaseColumns); err != nil || leaseColumns != 0 {
		t.Fatalf("lease columns survived rollback: %d %v", leaseColumns, err)
	}
	if err := migration.Migrate(6); err != nil && err != migrate.ErrNoChange {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT status='running' AND lease_expires_at IS NULL FROM jobs WHERE id=$1", jobID).Scan(&unleased); err != nil || !unleased {
		t.Fatalf("legacy running row replayed: %v %v", unleased, err)
	}
	if err := migration.Migrate(3); err != nil {
		t.Fatalf("delivery inspection rollback: %v", err)
	}
	var receiptColumns int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.columns
		WHERE table_schema=$1 AND table_name='job_outbox' AND column_name IN ('redis_message_id','next_check_at','inspection_token')`, schema).Scan(&receiptColumns); err != nil || receiptColumns != 0 {
		t.Fatalf("inspection columns survived rollback: %d %v", receiptColumns, err)
	}
	if err := migration.Migrate(6); err != nil && err != migrate.ErrNoChange {
		t.Fatalf("reapply delivery inspection: %v", err)
	}
	var legacy, due bool
	if err := conn.QueryRowContext(ctx, `SELECT redis_message_id IS NULL, next_check_at<=now()
		FROM job_outbox WHERE job_id=$1 AND attempt=0`, jobID).Scan(&legacy, &due); err != nil || !legacy || !due {
		t.Fatalf("legacy publication migration: %v %v %v", legacy, due, err)
	}
	if err := migration.Migrate(2); err != nil {
		t.Fatalf("outbox rollback: %v", err)
	}
	if err := migration.Migrate(6); err != nil && err != migrate.ErrNoChange {
		t.Fatalf("reapply outbox: %v", err)
	}

	// Stage the legacy ownership cutover before enabling the new API.
	if err := migration.Migrate(7); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "ALTER TABLE jobs ALTER COLUMN application_id SET NOT NULL"); err == nil {
		t.Fatal("unmapped legacy job accepted")
	}
	var team, app string
	if err := conn.QueryRowContext(ctx, "INSERT INTO teams(name,slug) VALUES('Team','team') RETURNING id").Scan(&team); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRowContext(ctx, "INSERT INTO applications(team_id,name,slug) VALUES($1,'App','app') RETURNING id", team).Scan(&app); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "UPDATE jobs SET team_id=$1,application_id=$2", team, app); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := applyMigrations(migration); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		"INSERT INTO jobs(type) VALUES('noop')",
		"UPDATE jobs SET application_id=gen_random_uuid()",
		"UPDATE jobs SET team_id=gen_random_uuid()",
		"UPDATE applications SET team_id=gen_random_uuid()",
	} {
		if _, err := conn.ExecContext(ctx, statement); err == nil {
			t.Errorf("ownership constraint accepted %s", statement)
		}
	}
	// Signing migration adds metadata only; it must not seed keys for applications.
	var signingCount int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM webhook_signing_keys").Scan(&signingCount); err != nil || signingCount != 0 {
		t.Fatalf("unexpected signing keys: %d %v", signingCount, err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO webhook_signing_keys(application_id,root_key_id,state) VALUES($1,'test','pending')", app); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO webhook_signing_keys(application_id,root_key_id,state) VALUES($1,'test','pending')", app); err == nil {
		t.Fatal("duplicate pending signing key accepted")
	}
	if err := migration.Migrate(13); err != nil {
		t.Fatal(err)
	}
	var signingAbsent bool
	if err := conn.QueryRowContext(ctx, "SELECT to_regclass('webhook_signing_keys') IS NULL").Scan(&signingAbsent); err != nil || !signingAbsent {
		t.Fatalf("signing rollback: %v %v", signingAbsent, err)
	}
	if err := applyMigrations(migration); err != nil {
		t.Fatal(err)
	}
	// Quarantine is additive; rollback/reapply must leave durable jobs intact.
	if _, err := conn.ExecContext(ctx, `INSERT INTO stream_quarantine(stream,message_id,fingerprint,reason,field_count)
 VALUES('jobs','1000-0',repeat('0',40),'invalid_job_id',1)`); err != nil {
		t.Fatal(err)
	}
	if err := migration.Migrate(12); err != nil {
		t.Fatal(err)
	}
	var absent bool
	if err := conn.QueryRowContext(ctx, "SELECT to_regclass('stream_quarantine') IS NULL").Scan(&absent); err != nil || !absent {
		t.Fatalf("quarantine rollback: %v %v", absent, err)
	}
	if err := applyMigrations(migration); err != nil {
		t.Fatal(err)
	}
	var preserved bool
	if err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM jobs WHERE id=$1)", jobID).Scan(&preserved); err != nil || !preserved {
		t.Fatalf("job lost during quarantine migration: %v %v", preserved, err)
	}
}
