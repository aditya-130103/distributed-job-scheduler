DROP INDEX jobs_delivery_inspection_idx;
ALTER TABLE job_outbox
    DROP COLUMN inspection_token,
    DROP COLUMN next_check_at,
    DROP COLUMN redis_message_id;
