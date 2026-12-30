-- Stop all updated APIs/workers first; this drops recorded execution history.
DROP FUNCTION job_retry_delay_ms(INTEGER,BIGINT);
DROP TABLE job_attempts;
ALTER TABLE jobs DROP CONSTRAINT jobs_retry_time, DROP COLUMN next_attempt_at;
