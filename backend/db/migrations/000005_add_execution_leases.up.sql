ALTER TABLE jobs
    ADD COLUMN worker_id TEXT,
    ADD COLUMN lease_expires_at TIMESTAMPTZ,
    ADD COLUMN execution_deadline TIMESTAMPTZ,
    ADD CONSTRAINT jobs_execution_lease_shape CHECK (
        (worker_id IS NULL AND lease_expires_at IS NULL AND execution_deadline IS NULL)
        OR (worker_id IS NOT NULL AND lease_expires_at IS NOT NULL
            AND execution_deadline IS NOT NULL AND execution_token IS NOT NULL AND status='running')
    );

-- Legacy running rows remain unleased: age alone cannot authorize replay.
CREATE INDEX jobs_expired_execution_idx ON jobs (lease_expires_at, id)
    WHERE status='running' AND lease_expires_at IS NOT NULL;
