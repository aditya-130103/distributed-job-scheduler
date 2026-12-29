CREATE TABLE teams (
 id UUID PRIMARY KEY DEFAULT gen_random_uuid(), name TEXT NOT NULL, slug TEXT NOT NULL UNIQUE,
 enabled BOOLEAN NOT NULL DEFAULT true, created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE users (
 id UUID PRIMARY KEY DEFAULT gen_random_uuid(), oidc_issuer TEXT NOT NULL, oidc_subject TEXT NOT NULL,
 name TEXT NOT NULL DEFAULT '', email TEXT NOT NULL DEFAULT '', enabled BOOLEAN NOT NULL DEFAULT true,
 UNIQUE(oidc_issuer,oidc_subject)
);
CREATE TABLE team_memberships (
 team_id UUID NOT NULL REFERENCES teams(id), user_id UUID NOT NULL REFERENCES users(id),
 role TEXT NOT NULL DEFAULT 'viewer' CHECK(role IN ('viewer','operator')), PRIMARY KEY(team_id,user_id)
);
CREATE INDEX memberships_user_idx ON team_memberships(user_id,team_id);
CREATE TABLE applications (
 id UUID PRIMARY KEY DEFAULT gen_random_uuid(), team_id UUID NOT NULL REFERENCES teams(id),
 name TEXT NOT NULL, slug TEXT NOT NULL, enabled BOOLEAN NOT NULL DEFAULT true,
 UNIQUE(team_id,slug), UNIQUE(id,team_id)
);
CREATE TABLE api_keys (
 id UUID PRIMARY KEY DEFAULT gen_random_uuid(), application_id UUID NOT NULL REFERENCES applications(id),
 secret_hash BYTEA NOT NULL CHECK(octet_length(secret_hash)=32),
 expires_at TIMESTAMPTZ NOT NULL, revoked_at TIMESTAMPTZ, created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE TABLE user_sessions (
 token_hash BYTEA PRIMARY KEY CHECK(octet_length(token_hash)=32), user_id UUID NOT NULL REFERENCES users(id),
 csrf_token TEXT NOT NULL, expires_at TIMESTAMPTZ NOT NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX sessions_expiry_idx ON user_sessions(expires_at);
CREATE TABLE oidc_login_transactions (
 state_hash BYTEA PRIMARY KEY, browser_hash BYTEA NOT NULL, nonce TEXT NOT NULL, verifier TEXT NOT NULL,
 expires_at TIMESTAMPTZ NOT NULL
);
CREATE INDEX login_expiry_idx ON oidc_login_transactions(expires_at);
ALTER TABLE jobs ADD COLUMN team_id UUID REFERENCES teams(id),
 ADD COLUMN application_id UUID,
 ADD COLUMN created_by_user_id UUID REFERENCES users(id),
 ADD COLUMN created_by_key_id UUID REFERENCES api_keys(id),
 ADD CONSTRAINT jobs_application_team_fk FOREIGN KEY(application_id,team_id) REFERENCES applications(id,team_id),
 ADD CONSTRAINT jobs_owner_pair CHECK((team_id IS NULL)=(application_id IS NULL)),
 ADD CONSTRAINT jobs_actor CHECK(created_by_user_id IS NULL OR created_by_key_id IS NULL);
CREATE INDEX jobs_team_created_idx ON jobs(team_id,created_at DESC,id DESC);
CREATE INDEX jobs_app_created_idx ON jobs(team_id,application_id,created_at DESC,id DESC);
CREATE FUNCTION keep_job_owner() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.application_id IS NOT NULL AND (NEW.team_id IS DISTINCT FROM OLD.team_id OR NEW.application_id IS DISTINCT FROM OLD.application_id) THEN
  RAISE EXCEPTION 'job ownership is immutable';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER jobs_keep_owner BEFORE UPDATE ON jobs FOR EACH ROW EXECUTE FUNCTION keep_job_owner();
CREATE FUNCTION keep_application_team() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.team_id IS DISTINCT FROM OLD.team_id THEN RAISE EXCEPTION 'application team is immutable'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER applications_keep_team BEFORE UPDATE ON applications FOR EACH ROW EXECUTE FUNCTION keep_application_team();
