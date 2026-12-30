ALTER TABLE jobs ADD COLUMN next_attempt_at TIMESTAMPTZ,
 ADD CONSTRAINT jobs_retry_time CHECK (next_attempt_at IS NULL OR status='pending');

CREATE TABLE job_attempts (
 job_id UUID NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
 attempt INTEGER NOT NULL CHECK (attempt>=0),
 execution_token UUID NOT NULL,
 worker_id TEXT NOT NULL,
 status TEXT NOT NULL CHECK (status IN ('running','completed','retry','failed')),
 started_at TIMESTAMPTZ,
 finished_at TIMESTAMPTZ,
 error TEXT,
 http_status INTEGER CHECK (http_status BETWEEN 100 AND 599),
 retryable BOOLEAN,
 next_attempt_at TIMESTAMPTZ,
 PRIMARY KEY(job_id,attempt),
 CHECK ((status='running')=(finished_at IS NULL)),
 CHECK ((status='retry')=(next_attempt_at IS NOT NULL))
);

-- One timing algorithm for worker outcomes and expired-lease recovery.
CREATE FUNCTION job_retry_delay_ms(attempt INTEGER, retry_after_ms BIGINT)
 RETURNS BIGINT LANGUAGE sql VOLATILE AS $$
 WITH bounds AS (
  SELECT LEAST(60000::bigint,2000::bigint * (1::bigint << LEAST(GREATEST(attempt-1,0),5))) AS ceiling
 )
 SELECT GREATEST(
  (ceiling/2 + floor(random() * (ceiling-ceiling/2+1)))::bigint,
  LEAST(GREATEST(retry_after_ms,0),900000)
 ) FROM bounds
$$;
