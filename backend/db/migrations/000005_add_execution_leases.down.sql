DROP INDEX jobs_expired_execution_idx;
ALTER TABLE jobs
    DROP CONSTRAINT jobs_execution_lease_shape,
    DROP COLUMN execution_deadline,
    DROP COLUMN lease_expires_at,
    DROP COLUMN worker_id;
