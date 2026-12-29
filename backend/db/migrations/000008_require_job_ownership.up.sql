-- Existing installations must stop at 000007 and explicitly map legacy jobs.
ALTER TABLE jobs ALTER COLUMN team_id SET NOT NULL, ALTER COLUMN application_id SET NOT NULL;
