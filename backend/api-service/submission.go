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
	tag, err := tx.Exec(ctx, `INSERT INTO jobs
        (id, type, status, payload, max_retries, retry_count, timeout_seconds, callback_url, created_at, updated_at,team_id,application_id,created_by_user_id,created_by_key_id)
        SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,a.team_id,a.id,NULLIF($13,'')::uuid,NULLIF($14,'')::uuid
        FROM applications a JOIN teams t ON t.id=a.team_id WHERE a.id=$12 AND a.team_id=$11 AND a.enabled AND t.enabled
        AND ($13::text='' OR EXISTS(SELECT 1 FROM team_memberships m JOIN users u ON u.id=m.user_id
          WHERE m.team_id=a.team_id AND m.user_id::text=$13 AND m.role IN ('operator','owner') AND u.enabled))`,
		job.ID, job.Type, job.Status, job.Payload, job.MaxRetries, job.RetryCount,
		job.TimeoutSeconds, job.CallbackURL, job.CreatedAt, job.UpdatedAt, job.TeamID, job.ApplicationID, job.CreatedByUserID, job.CreatedByKeyID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fail(403, "submission scope unavailable")
	}
	_, err = tx.Exec(ctx, `INSERT INTO job_outbox (job_id, attempt, topic) VALUES ($1,$2,'jobs')`, job.ID, job.RetryCount)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
