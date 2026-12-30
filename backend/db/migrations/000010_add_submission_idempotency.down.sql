-- Stop updated APIs first. Removing these hashes loses deduplication history.
DROP TRIGGER jobs_keep_submission_identity ON jobs;
DROP FUNCTION keep_job_submission_identity();
DROP INDEX jobs_application_submission_key_idx;
ALTER TABLE jobs DROP CONSTRAINT jobs_submission_identity,
 DROP COLUMN submission_key_hash, DROP COLUMN submission_request_hash;
