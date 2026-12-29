-- Execution ownership is separate from delivery: Redis may deliver an event twice.
ALTER TABLE jobs ADD COLUMN execution_token UUID;

CREATE TABLE job_outbox (
    id               UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    job_id           UUID NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
    attempt          INTEGER NOT NULL CHECK (attempt >= 0),
    topic            TEXT NOT NULL CHECK (topic IN ('jobs', 'jobs:dlq')),
    payload          JSONB NOT NULL DEFAULT '{}',
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    available_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at     TIMESTAMPTZ,
    publish_attempts INTEGER NOT NULL DEFAULT 0 CHECK (publish_attempts >= 0),
    last_error       TEXT,
    claim_token      UUID,
    claim_until      TIMESTAMPTZ,
    UNIQUE (job_id, attempt, topic),
    CHECK ((claim_token IS NULL) = (claim_until IS NULL))
);

CREATE INDEX job_outbox_dispatch_idx
    ON job_outbox (available_at, created_at, id)
    WHERE published_at IS NULL;
