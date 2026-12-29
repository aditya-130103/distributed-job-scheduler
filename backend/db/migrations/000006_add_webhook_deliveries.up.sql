-- A separate durable outbox for terminal notifications, not execution retries.
CREATE TABLE webhook_deliveries (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    job_id UUID NOT NULL UNIQUE REFERENCES jobs(id),
    callback_url TEXT NOT NULL CHECK (callback_url <> ''),
    payload JSONB NOT NULL CHECK (jsonb_typeof(payload) = 'object'),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','in_flight','delivered','exhausted')),
    attempt_count INTEGER NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    max_attempts INTEGER NOT NULL DEFAULT 8 CHECK (max_attempts BETWEEN 1 AND 100),
    replay_count INTEGER NOT NULL DEFAULT 0 CHECK (replay_count >= 0),
    next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    claim_token UUID,
    claim_until TIMESTAMPTZ,
    last_error TEXT,
    last_http_status INTEGER,
    delivered_at TIMESTAMPTZ,
    last_replayed_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK (attempt_count <= max_attempts),
    CHECK ((status='in_flight' AND claim_token IS NOT NULL AND claim_until IS NOT NULL)
        OR (status<>'in_flight' AND claim_token IS NULL AND claim_until IS NULL)),
    CHECK ((status='delivered') = (delivered_at IS NOT NULL))
);
CREATE INDEX webhook_deliveries_due_idx ON webhook_deliveries (next_attempt_at,id)
    WHERE status IN ('pending','in_flight');

CREATE TABLE webhook_attempts (
    delivery_id UUID NOT NULL REFERENCES webhook_deliveries(id),
    replay_count INTEGER NOT NULL CHECK (replay_count >= 0),
    attempt INTEGER NOT NULL CHECK (attempt > 0),
    status TEXT NOT NULL CHECK (status IN ('in_flight','delivered','retry','exhausted','unknown')),
    http_status INTEGER,
    error TEXT,
    started_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    finished_at TIMESTAMPTZ,
    PRIMARY KEY (delivery_id,replay_count,attempt)
);
