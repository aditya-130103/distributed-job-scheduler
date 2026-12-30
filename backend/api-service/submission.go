package main

import (
	"bytes"
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// A successful return means both the job and its publication obligation are
// committed. Redis availability is deliberately outside this transaction.
func persistJob(ctx context.Context, job Job, identity submissionIdentity) (Job, bool, error) {
	tx, err := db.Begin(ctx)
	if err != nil {
		return Job{}, false, err
	}
	defer tx.Rollback(ctx)
	// Check current submission authority for both creation and replay. Shared
	// locks allow concurrent submissions but serialize application disabling.
	var applicationID string
	err = tx.QueryRow(ctx, `SELECT a.id::text FROM applications a JOIN teams t ON t.id=a.team_id
        WHERE a.id=$1 AND a.team_id=$2 AND a.enabled AND t.enabled
        AND ($3::text='' OR EXISTS(SELECT 1 FROM team_memberships m JOIN users u ON u.id=m.user_id
          WHERE m.team_id=a.team_id AND m.user_id=NULLIF($3,'')::uuid AND m.role IN ('operator','owner') AND u.enabled))
        AND ($4::text='' OR EXISTS(SELECT 1 FROM api_keys k WHERE k.id=NULLIF($4,'')::uuid AND k.application_id=a.id
          AND k.revoked_at IS NULL AND k.expires_at>now()))
        FOR SHARE OF a,t`, job.ApplicationID, job.TeamID, job.CreatedByUserID, job.CreatedByKeyID).Scan(&applicationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, fail(403, "submission scope unavailable")
	}
	if err != nil {
		return Job{}, false, err
	}
	if identity.keyHash != nil {
		previous, found, err := replaySubmission(ctx, tx, job, identity)
		if err != nil || found {
			return previous, found, err
		}
	}
	// Replaying already accepted work creates nothing. Current execution policy
	// applies to new submissions and is independently enforced at execution.
	if err := executionPolicy.ValidateJob(job.Type, job.Payload, job.CallbackURL); err != nil {
		return Job{}, false, err
	}
	if err := requireCallbackSigning(ctx, tx, applicationID, job.CallbackURL); err != nil {
		return Job{}, false, err
	}
	tag, err := tx.Exec(ctx, `INSERT INTO jobs
        (id, type, status, payload, max_retries, retry_count, timeout_seconds, callback_url, created_at, updated_at,team_id,application_id,created_by_user_id,created_by_key_id,submission_key_hash,submission_request_hash)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULLIF($13,'')::uuid,NULLIF($14,'')::uuid,$15,$16)
        ON CONFLICT (application_id,submission_key_hash) WHERE submission_key_hash IS NOT NULL DO NOTHING`,
		job.ID, job.Type, job.Status, job.Payload, job.MaxRetries, job.RetryCount,
		job.TimeoutSeconds, job.CallbackURL, job.CreatedAt, job.UpdatedAt, job.TeamID, job.ApplicationID, job.CreatedByUserID, job.CreatedByKeyID, identity.keyHash, identity.requestHash)
	if err != nil {
		return Job{}, false, err
	}
	if tag.RowsAffected() != 1 {
		// A concurrent winner is visible to this new READ COMMITTED statement.
		previous, found, err := replaySubmission(ctx, tx, job, identity)
		if err == nil && !found {
			err = fail(503, "submission state changed; retry with the same Idempotency-Key")
		}
		return previous, found, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO job_outbox (job_id, attempt, topic) VALUES ($1,$2,'jobs')`, job.ID, job.RetryCount)
	if err != nil {
		return Job{}, false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return Job{}, false, err
	}
	return job, false, nil
}

func replaySubmission(ctx context.Context, tx pgx.Tx, proposed Job, identity submissionIdentity) (Job, bool, error) {
	var id string
	var fingerprint []byte
	err := tx.QueryRow(ctx, `SELECT id::text,submission_request_hash FROM jobs
   WHERE application_id=$1 AND team_id=$2 AND submission_key_hash=$3`,
		proposed.ApplicationID, proposed.TeamID, identity.keyHash).Scan(&id, &fingerprint)
	if errors.Is(err, pgx.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, err
	}
	if !bytes.Equal(fingerprint, identity.requestHash) {
		return Job{}, false, fail(409, "idempotency_key_conflict")
	}
	job, err := scanJob(tx.QueryRow(ctx, "SELECT "+jobColumns+" FROM jobs j JOIN applications a ON a.id=j.application_id WHERE j.id=$1 AND j.application_id=$2 AND j.team_id=$3", id, proposed.ApplicationID, proposed.TeamID))
	return job, err == nil, err
}
