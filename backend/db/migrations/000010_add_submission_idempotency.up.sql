ALTER TABLE jobs
 ADD COLUMN submission_key_hash BYTEA,
 ADD COLUMN submission_request_hash BYTEA,
 ADD CONSTRAINT jobs_submission_identity CHECK (
   (submission_key_hash IS NULL AND submission_request_hash IS NULL) OR
   (submission_key_hash IS NOT NULL AND submission_request_hash IS NOT NULL
    AND octet_length(submission_key_hash)=32 AND octet_length(submission_request_hash)=32)
 );

CREATE UNIQUE INDEX jobs_application_submission_key_idx
 ON jobs(application_id, submission_key_hash) WHERE submission_key_hash IS NOT NULL;

CREATE FUNCTION keep_job_submission_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.submission_key_hash IS DISTINCT FROM OLD.submission_key_hash
    OR NEW.submission_request_hash IS DISTINCT FROM OLD.submission_request_hash THEN
  RAISE EXCEPTION 'job submission identity is immutable';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER jobs_keep_submission_identity BEFORE UPDATE ON jobs
 FOR EACH ROW EXECUTE FUNCTION keep_job_submission_identity();
