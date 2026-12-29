package main

import "context"

// A successful return means both the job and its publication obligation are
// committed. Redis availability is deliberately outside this transaction.
func persistJob(ctx context.Context, job Job) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `INSERT INTO jobs
        (id, type, status, payload, max_retries, retry_count, timeout_seconds, callback_url, created_at, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		job.ID, job.Type, job.Status, job.Payload, job.MaxRetries, job.RetryCount,
		job.TimeoutSeconds, job.CallbackURL, job.CreatedAt, job.UpdatedAt)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO job_outbox (job_id, attempt, topic) VALUES ($1,$2,'jobs')`, job.ID, job.RetryCount)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
