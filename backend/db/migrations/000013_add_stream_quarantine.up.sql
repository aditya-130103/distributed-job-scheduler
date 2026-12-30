CREATE TABLE stream_quarantine (
    stream TEXT NOT NULL CHECK (stream IN ('jobs','jobs:dlq')),
    message_id TEXT NOT NULL CHECK (length(message_id) BETWEEN 3 AND 41),
    fingerprint TEXT NOT NULL CHECK (length(fingerprint)=40),
    reason TEXT NOT NULL CHECK (reason IN ('missing_job_id','invalid_job_id','unsupported_schema','invalid_attempt','missing_stream_entry')),
    job_id UUID,
    event_id UUID,
    attempt INTEGER CHECK (attempt >= 0),
    field_count INTEGER NOT NULL CHECK (field_count >= 0),
    first_seen_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (stream,message_id,fingerprint)
);
CREATE INDEX stream_quarantine_time_idx ON stream_quarantine(first_seen_at);
