ALTER TABLE job_outbox
    ADD COLUMN redis_message_id TEXT,
    ADD COLUMN next_check_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN inspection_token UUID;

-- Start recovery from current pending jobs rather than completed event history.
CREATE INDEX jobs_delivery_inspection_idx ON jobs (id, retry_count)
    WHERE status='pending' AND execution_token IS NULL;
