package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

var errExecutionLeaseLost = errors.New("execution lease lost")

type leaseConfig struct{ Duration time.Duration }

func loadLeaseConfig() (leaseConfig, error) {
	c := leaseConfig{Duration: 30 * time.Second}
	if value := os.Getenv("WORKER_LEASE_SECONDS"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 6 || n > 300 {
			return c, fmt.Errorf("WORKER_LEASE_SECONDS must be between 6 and 300")
		}
		c.Duration = time.Duration(n) * time.Second
	}
	return c, nil
}

func (runner *jobRunner) leaseDuration() time.Duration {
	if runner.lease.Duration > 0 {
		return runner.lease.Duration
	}
	return 30 * time.Second
}

func (runner *jobRunner) leaseMargin(remaining time.Duration) time.Duration {
	return min(runner.leaseDuration(), remaining) / 10
}

// Lock first, then evaluate expiry using the current database clock. An UPDATE
// whose predicate was evaluated before waiting on a row lock is insufficient.
func (runner *jobRunner) renewLease(ctx context.Context, job Job) (time.Duration, error) {
	tx, err := runner.db.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	var id string
	if err := tx.QueryRow(ctx, "SELECT id::text FROM jobs WHERE id=$1 FOR UPDATE", job.ID).Scan(&id); err != nil {
		return 0, err
	}
	var remaining float64
	err = tx.QueryRow(ctx, `UPDATE jobs
		SET lease_expires_at=LEAST(clock_timestamp()+($4 * interval '1 millisecond'),execution_deadline+interval '5 seconds')
		WHERE id=$1 AND status='running' AND retry_count=$2 AND execution_token=$3
		  AND lease_expires_at>clock_timestamp()
		  AND execution_deadline+interval '5 seconds'>clock_timestamp()
		RETURNING EXTRACT(EPOCH FROM (lease_expires_at-clock_timestamp()))::double precision`,
		job.ID, job.RetryCount, job.ExecutionToken, runner.leaseDuration().Milliseconds()).Scan(&remaining)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, errExecutionLeaseLost
	}
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return time.Duration(remaining * float64(time.Second)), nil
}

// The local deadline starts at the database request's start, not its response.
// This conservatively subtracts pool/lock/network time without synchronizing
// worker clocks with PostgreSQL. Cancellation cannot undo external side effects.
func (runner *jobRunner) guardLease(parent context.Context, job Job) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		until := job.LeaseUntil
		interval := runner.leaseDuration() / 3
		renew := time.NewTimer(interval)
		expires := time.NewTimer(max(time.Until(until), 0))
		defer renew.Stop()
		defer expires.Stop()
		logger := slog.With("job_id", job.ID, "attempt", job.RetryCount, "execution_token", job.ExecutionToken, "worker_id", job.WorkerID)
		lost := func(reason string) {
			executionLeaseLosses.Inc()
			logger.Warn("execution.lease_lost", "reason", reason)
			cancel(errExecutionLeaseLost)
		}
		for {
			select {
			case <-stop:
				return
			case <-ctx.Done():
				return
			case <-expires.C:
				lost("renewal_not_confirmed_before_deadline")
				return
			case <-renew.C:
				started := time.Now()
				if !started.Before(until) {
					lost("local_lease_expired")
					return
				}
				renewCtx, finish := context.WithDeadline(ctx, minTime(until, started.Add(2*time.Second)))
				remaining, err := runner.renewLease(renewCtx, job)
				finish()
				if errors.Is(err, errExecutionLeaseLost) || errors.Is(err, pgx.ErrNoRows) {
					lost("ownership_rejected")
					return
				}
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					executionLeaseRenewalFailures.Inc()
					logger.Warn("execution.lease_renewal_failed", "error", logError(err))
					renew.Reset(min(time.Second, interval/3))
					continue
				}
				executionLeaseRenewals.Inc()
				until = started.Add(remaining - runner.leaseMargin(remaining))
				if !time.Now().Before(until) {
					lost("renewal_arrived_too_late")
					return
				}
				expires.Reset(time.Until(until))
				renew.Reset(interval)
				logger.Debug("execution.lease_renewed", "remaining_ms", time.Until(until).Milliseconds())
			}
		}
	}()
	var once sync.Once
	return ctx, func() { once.Do(func() { close(stop); cancel(context.Canceled); <-done }) }
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
