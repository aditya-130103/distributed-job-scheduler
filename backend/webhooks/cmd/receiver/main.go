// Receiver is a small consuming application, with an inbox and example business
// write in one PostgreSQL transaction. Use its own database, not scheduler tables.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"github.com/jackc/pgx/v5/pgxpool"
)

type receiver struct {
	pool         *pgxpool.Pool
	app, keyFile string
}

func loadKeys(path string) (map[string]webhooks.ReceiverKey, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 16385))
	if err != nil || len(raw) > 16384 {
		return nil, errors.New("invalid key file")
	}
	var keys map[string]webhooks.ReceiverKey
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&keys) != nil || dec.Decode(new(any)) != io.EOF || len(keys) == 0 || len(keys) > 32 {
		return nil, errors.New("invalid key file")
	}
	for id, key := range keys {
		if !webhooks.CanonicalUUID(id) {
			return nil, errors.New("invalid key ID")
		}
		if _, err := webhooks.DecodeSecret(key.Secret); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

func (s *receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/callbacks" {
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		http.Error(w, "invalid body or body exceeds 1 MiB", 413)
		return
	}
	// Reload a bounded file to support atomic replacement during key rotation.
	keys, err := loadKeys(s.keyFile)
	if err != nil {
		http.Error(w, "receiver key configuration unavailable", 503)
		return
	}
	event, err := webhooks.Verify(r.Header, body, s.app, keys, time.Now())
	if err != nil {
		http.Error(w, "invalid callback signature", 401)
		return
	}
	var payload struct {
		JobID  string `json:"job_id"`
		Status string `json:"status"`
	}
	if json.Unmarshal(body, &payload) != nil || !webhooks.CanonicalUUID(payload.JobID) || (payload.Status != "completed" && payload.Status != "failed") {
		http.Error(w, "unsupported event", 400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	duplicate, err := s.apply(ctx, event, body, payload.JobID, payload.Status)
	if err != nil {
		if errors.Is(err, errConflict) {
			http.Error(w, "event ID already used for different content", 409)
			return
		}
		slog.Error("receiver.commit_failed", "event_id", event.ID)
		http.Error(w, "receiver database unavailable", 503)
		return
	}
	slog.Info("receiver.event_committed", "event_id", event.ID, "application_id", event.ApplicationID, "duplicate", duplicate)
	w.WriteHeader(http.StatusNoContent)
}

var errConflict = errors.New("event content conflict")

func (s *receiver) apply(ctx context.Context, event webhooks.Event, body []byte, job, status string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	digest := sha256.Sum256(body)
	tag, err := tx.Exec(ctx, "INSERT INTO callback_inbox(application_id,event_id,body_hash) VALUES($1,$2,$3) ON CONFLICT DO NOTHING", event.ApplicationID, event.ID, digest[:])
	if err != nil {
		return false, err
	}
	duplicate := tag.RowsAffected() == 0
	if duplicate {
		var original []byte
		if err = tx.QueryRow(ctx, "SELECT body_hash FROM callback_inbox WHERE application_id=$1 AND event_id=$2", event.ApplicationID, event.ID).Scan(&original); err != nil {
			return false, err
		}
		if !bytes.Equal(original, digest[:]) {
			return false, errConflict
		}
	} else {
		// Replace this example write with the consuming application's database work.
		_, err = tx.Exec(ctx, "INSERT INTO callback_results(application_id,event_id,job_id,status) VALUES($1,$2,$3,$4)", event.ApplicationID, event.ID, job, status)
		if err != nil {
			return false, err
		}
	}
	return duplicate, tx.Commit(ctx)
}

func main() {
	app, path := os.Getenv("RECEIVER_APPLICATION_ID"), os.Getenv("RECEIVER_KEYS_FILE")
	if !webhooks.CanonicalUUID(app) {
		slog.Error("set RECEIVER_APPLICATION_ID to the owning application UUID")
		os.Exit(1)
	}
	if _, err := loadKeys(path); err != nil {
		slog.Error("configure RECEIVER_KEYS_FILE with receiver signing keys")
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := pgxpool.ParseConfig(os.Getenv("RECEIVER_DATABASE_URL"))
	if err != nil || os.Getenv("RECEIVER_DATABASE_URL") == "" {
		slog.Error("configure RECEIVER_DATABASE_URL")
		os.Exit(1)
	}
	cfg.MaxConns = 8
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		slog.Error("receiver database initialization failed")
		os.Exit(1)
	}
	defer pool.Close()
	readyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	var ready bool
	err = pool.QueryRow(readyCtx, "SELECT to_regclass('callback_inbox') IS NOT NULL AND to_regclass('callback_results') IS NOT NULL").Scan(&ready)
	cancel()
	if err != nil || !ready {
		slog.Error("apply receiver schema.sql to its database before starting")
		os.Exit(1)
	}
	addr := os.Getenv("RECEIVER_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8090"
	}
	server := &http.Server{Addr: addr, Handler: &receiver{pool: pool, app: app, keyFile: path}, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("receiver listener failed")
			stop()
		}
	}()
	<-ctx.Done()
	drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := server.Shutdown(drain); err != nil {
		_ = server.Close()
	}
	<-done
}
