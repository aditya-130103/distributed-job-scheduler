package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/aditya-130103/distributed-job-scheduler/backend/circuitbreaker"
	"github.com/aditya-130103/distributed-job-scheduler/backend/executionpolicy"
	"github.com/aditya-130103/distributed-job-scheduler/backend/webhooks"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type notifierConfig struct {
	Concurrency   int
	Poll, Timeout time.Duration
}

func loadNotifierConfig() (notifierConfig, error) {
	c := notifierConfig{Concurrency: 8, Poll: time.Second, Timeout: 10 * time.Second}
	for _, setting := range []struct {
		name string
		max  int
		set  func(int)
	}{
		{"NOTIFIER_CONCURRENCY", 64, func(n int) { c.Concurrency = n }},
		{"NOTIFIER_POLL_INTERVAL_SECONDS", 60, func(n int) { c.Poll = time.Duration(n) * time.Second }},
		{"WEBHOOK_TIMEOUT_SECONDS", 60, func(n int) { c.Timeout = time.Duration(n) * time.Second }},
	} {
		if raw := os.Getenv(setting.name); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > setting.max {
				return c, fmt.Errorf("%s must be between 1 and %d", setting.name, setting.max)
			}
			setting.set(n)
		}
	}
	return c, nil
}

type notification struct {
	ApplicationID, SigningKeyID  string
	signingSecret                []byte
	Circuit                      circuitbreaker.Permit
	ID, JobID, URL, Token        string
	Payload                      []byte
	Attempt, MaxAttempts, Replay int
	SendUntil                    time.Time
}

type notifier struct {
	roots  *webhooks.RootRing
	policy *executionpolicy.Policy
	db     *pgxpool.Pool
	client *http.Client
	config notifierConfig
}

func retryDelay(attempt int) time.Duration {
	capDelay := 5 * time.Second
	for i := 1; i < attempt && capDelay < 5*time.Minute; i++ {
		capDelay *= 2
	}
	if capDelay > 5*time.Minute {
		capDelay = 5 * time.Minute
	}
	return capDelay/2 + time.Duration(rand.Int64N(int64(capDelay/2)+1))
}

// One row per free slot. next_attempt_at also indexes expired claims.
func (n *notifier) claim(ctx context.Context) (*notification, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, err := n.db.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(ctx)
	var d notification
	var status string
	var first *time.Time
	var now time.Time
	err = tx.QueryRow(ctx, `SELECT id::text,job_id::text,callback_url,
		payload || jsonb_build_object('event_id',id::text),attempt_count,max_attempts,replay_count,status,circuit_wait_started_at,clock_timestamp()
		FROM webhook_deliveries
		WHERE status IN ('pending','in_flight') AND next_attempt_at<=statement_timestamp()
		  AND (status='pending' OR claim_until<=statement_timestamp())
		ORDER BY next_attempt_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`).
		Scan(&d.ID, &d.JobID, &d.URL, &d.Payload, &d.Attempt, &d.MaxAttempts, &d.Replay, &status, &first, &now)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if status == "in_flight" {
		_, err = tx.Exec(ctx, `UPDATE webhook_attempts SET status='unknown',error='claim_expired',finished_at=clock_timestamp()
			WHERE delivery_id=$1 AND replay_count=$2 AND attempt=$3 AND status='in_flight'`, d.ID, d.Replay, d.Attempt)
		if err != nil {
			return nil, false, err
		}
		recoveredStatus := "pending"
		if d.Attempt >= d.MaxAttempts {
			recoveredStatus = "exhausted"
		}
		_, err = tx.Exec(ctx, `UPDATE webhook_deliveries SET status=$2,claim_token=NULL,claim_until=NULL,
			last_error='claim_expired',last_http_status=NULL,updated_at=clock_timestamp(),
			next_attempt_at=LEAST(clock_timestamp()+($3 * interval '1 millisecond'),circuit_wait_started_at+interval '1 hour') WHERE id=$1`,
			d.ID, recoveredStatus, retryDelay(d.Attempt).Milliseconds())
		if err != nil {
			return nil, false, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		slog.Warn("callback.claim_recovered", "event_id", d.ID, "job_id", d.JobID, "callback_attempt", d.Attempt, "status", recoveredStatus)
		if recoveredStatus == "exhausted" {
			webhooksFailedTotal.Inc()
		}
		return nil, true, nil
	}
	if d.Attempt >= d.MaxAttempts {
		return nil, false, fmt.Errorf("pending notification has exhausted budget")
	}
	if circuitbreaker.Expired(first, now) {
		_, err = tx.Exec(ctx, `UPDATE webhook_deliveries SET status='exhausted',deferred_reason=NULL,last_error='circuit_wait_expired',updated_at=clock_timestamp() WHERE id=$1`, d.ID)
		if err != nil {
			return nil, false, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		circuitEvents.WithLabelValues("expired").Inc()
		webhooksFailedTotal.Inc()
		slog.Warn("callback.circuit_wait_expired", "event_id", d.ID, "job_id", d.JobID)
		return nil, true, nil
	}
	d.SendUntil = time.Now().Add(n.config.Timeout)
	// Resolve immutable job ownership and the current key before spending an attempt.
	var root string
	err = tx.QueryRow(ctx, `SELECT j.application_id::text,COALESCE(k.id::text,''),COALESCE(k.root_key_id,'')
 FROM jobs j LEFT JOIN webhook_signing_keys k ON k.application_id=j.application_id AND k.state='active'
 WHERE j.id=$1`, d.JobID).Scan(&d.ApplicationID, &d.SigningKeyID, &root)
	if err != nil {
		return nil, false, err
	}
	d.signingSecret, err = n.roots.Derive(root, d.ApplicationID, d.SigningKeyID)
	if err != nil {
		_, err = tx.Exec(ctx, `UPDATE webhook_deliveries SET deferred_reason='signing_key_unavailable',
   next_attempt_at=LEAST(clock_timestamp()+interval '30 seconds',circuit_wait_started_at+interval '1 hour'),
   updated_at=clock_timestamp() WHERE id=$1`, d.ID)
		if err != nil {
			return nil, false, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		slog.Warn("callback.signing_deferred", "event_id", d.ID, "application_id", d.ApplicationID, "reason", "signing_key_unavailable")
		return nil, true, nil
	}
	origin := ""
	if n.policy == nil || n.policy.ValidateURL(d.URL) == nil {
		origin = circuitbreaker.Origin(d.URL)
	}
	decision, err := circuitbreaker.Gate(ctx, tx, "callback", origin, n.config.Timeout+15*time.Second)
	if err != nil {
		return nil, false, err
	}
	if !decision.Allowed {
		if first == nil {
			first = &now
		}
		due := circuitbreaker.Delay(decision, first, now)
		_, err = tx.Exec(ctx, `UPDATE webhook_deliveries SET next_attempt_at=$2,deferred_reason=$3,
   circuit_wait_started_at=COALESCE(circuit_wait_started_at,clock_timestamp()),updated_at=clock_timestamp() WHERE id=$1`, d.ID, due, circuitbreaker.Reason(decision))
		if err != nil {
			return nil, false, err
		}
		if err = tx.Commit(ctx); err != nil {
			return nil, false, err
		}
		circuitEvents.WithLabelValues("deferred").Inc()
		slog.Info("callback.circuit_deferred", "event_id", d.ID, "job_id", d.JobID, "origin", origin, "circuit_state", decision.State, "next_attempt_at", due)
		return nil, true, nil
	}
	d.Circuit = decision.Permit
	// The local send deadline includes commit time and is shorter than the
	// database lease. Do not begin HTTP after this deadline.
	err = tx.QueryRow(ctx, `UPDATE webhook_deliveries SET status='in_flight',attempt_count=attempt_count+1,deferred_reason=NULL,
		claim_token=gen_random_uuid(),claim_until=clock_timestamp()+($2 * interval '1 millisecond'),
		next_attempt_at=clock_timestamp()+($2 * interval '1 millisecond'),updated_at=clock_timestamp()
		WHERE id=$1 RETURNING claim_token::text,attempt_count`, d.ID, (n.config.Timeout+15*time.Second).Milliseconds()).Scan(&d.Token, &d.Attempt)
	if err != nil {
		return nil, false, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO webhook_attempts (delivery_id,replay_count,attempt,status) VALUES ($1,$2,$3,'in_flight')`, d.ID, d.Replay, d.Attempt)
	if err != nil {
		return nil, false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	if origin != "" {
		circuitEvents.WithLabelValues("admitted").Inc()
	}
	return &d, true, nil
}

func (n *notifier) finish(ctx context.Context, d notification, result webhookResult) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	status, attemptStatus := "delivered", "delivered"
	delay := time.Duration(0)
	if result.Error != "" {
		status, attemptStatus = "exhausted", "exhausted"
		if result.Retry && d.Attempt < d.MaxAttempts {
			status, attemptStatus = "pending", "retry"
			delay = retryDelay(d.Attempt)
			if result.RetryAfter > delay {
				delay = result.RetryAfter
			}
		}
	}
	tx, err := n.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Lock, then check expiry with database time; a paused writer cannot
	// finalize after recovery or replay changed ownership.
	var id string
	if err = tx.QueryRow(ctx, "SELECT id::text FROM webhook_deliveries WHERE id=$1 FOR UPDATE", d.ID).Scan(&id); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status=$3,claim_token=NULL,claim_until=NULL,
		last_error=NULLIF($4,''),last_http_status=NULLIF($5,0),updated_at=clock_timestamp(),
		delivered_at=CASE WHEN $3='delivered' THEN clock_timestamp() ELSE NULL END,
		next_attempt_at=LEAST(clock_timestamp()+($6 * interval '1 millisecond'),circuit_wait_started_at+interval '1 hour')
		WHERE id=$1 AND claim_token=$2 AND status='in_flight' AND claim_until>clock_timestamp()`,
		d.ID, d.Token, status, result.Error, result.Status, delay.Milliseconds())
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("notification ownership lost")
	}
	tag, err = tx.Exec(ctx, `UPDATE webhook_attempts SET status=$4,http_status=NULLIF($5,0),error=NULLIF($6,''),finished_at=clock_timestamp()
		WHERE delivery_id=$1 AND replay_count=$2 AND attempt=$3 AND status='in_flight'`,
		d.ID, d.Replay, d.Attempt, attemptStatus, result.Status, result.Error)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("notification attempt missing")
	}
	observation, err := circuitbreaker.Observe(ctx, tx, d.Circuit, circuitbreaker.HTTPResult(result.Status, result.Error))
	if err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return err
	}
	circuitbreaker.Log(d.Circuit, observation)
	if observation != "" {
		circuitEvents.WithLabelValues(observation).Inc()
	}
	if status == "delivered" {
		webhooksSentTotal.Inc()
	}
	if status == "exhausted" {
		webhooksFailedTotal.Inc()
	}
	slog.Info("callback.outcome_committed", "event_id", d.ID, "job_id", d.JobID, "callback_attempt", d.Attempt,
		"replay_count", d.Replay, "status", status, "http_status", result.Status, "reason", result.Error, "retry_delay_ms", delay.Milliseconds())
	return nil
}

func (n *notifier) processOne(ctx context.Context) (bool, error) {
	return n.processOneWithContexts(ctx, ctx)
}

func (n *notifier) processOneWithContexts(fetchCtx, workCtx context.Context) (bool, error) {
	busySlots.Add(1)
	defer busySlots.Add(-1)
	d, worked, err := n.claim(fetchCtx)
	if err != nil || d == nil {
		return worked, err
	}
	slog.Info("callback.started", "event_id", d.ID, "application_id", d.ApplicationID, "signing_key_id", d.SigningKeyID, "job_id", d.JobID, "callback_attempt", d.Attempt, "replay_count", d.Replay)
	sendCtx, cancel := context.WithDeadline(workCtx, d.SendUntil)
	result := sendWebhook(sendCtx, n.client, *d)
	cancel()
	// Finish even on shutdown; a failed persistence attempt leaves the lease
	// recoverable and the external effect potentially repeated.
	return true, n.finish(context.Background(), *d, result)
}

func (n *notifier) run(ctx context.Context) {
	n.runWithDrain(ctx, ctx)
}

// Cancel admission independently so committed claims can drain before work cancellation.
func (n *notifier) runWithDrain(fetchCtx, workCtx context.Context) {
	totalSlots.Store(int32(n.config.Concurrency))
	var slots sync.WaitGroup
	for i := 0; i < n.config.Concurrency; i++ {
		slots.Add(1)
		go func() {
			defer slots.Done()
			for fetchCtx.Err() == nil {
				worked, err := n.processOneWithContexts(fetchCtx, workCtx)
				if err != nil {
					slog.Error("callback.processing_failed", "error", logError(err))
				}
				if worked && err == nil {
					continue
				}
				timer := time.NewTimer(n.config.Poll + time.Duration(rand.Int64N(int64(n.config.Poll/5)+1)))
				select {
				case <-fetchCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}()
	}
	slots.Wait()
}
