ALTER TABLE users ADD COLUMN platform_admin BOOLEAN NOT NULL DEFAULT false,
 ADD COLUMN email_verified BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE team_memberships DROP CONSTRAINT team_memberships_role_check,
 ADD CONSTRAINT team_memberships_role_check CHECK(role IN ('viewer','operator','owner'));
ALTER TABLE api_keys ADD COLUMN name TEXT NOT NULL DEFAULT 'Application key',
 ADD COLUMN created_by_user_id UUID REFERENCES users(id);
CREATE TABLE access_audit (
 id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
 team_id UUID NOT NULL REFERENCES teams(id),
 actor_user_id UUID NOT NULL REFERENCES users(id),
 action TEXT NOT NULL,
 resource_id UUID NOT NULL,
 details JSONB NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(details)='object'),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp()
);
CREATE INDEX access_audit_team_created_idx ON access_audit(team_id,created_at DESC,id DESC);
-- Existing identities are not promoted and existing teams gain no guessed owner.
