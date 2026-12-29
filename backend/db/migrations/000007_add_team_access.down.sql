DROP TRIGGER jobs_keep_owner ON jobs;
DROP FUNCTION keep_job_owner();
DROP TRIGGER applications_keep_team ON applications;
DROP FUNCTION keep_application_team();
ALTER TABLE jobs DROP COLUMN created_by_key_id, DROP COLUMN created_by_user_id, DROP COLUMN application_id, DROP COLUMN team_id;
DROP TABLE oidc_login_transactions, user_sessions, api_keys, team_memberships, applications, users, teams;
