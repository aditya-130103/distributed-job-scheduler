-- Refuse loss of explicitly granted owners during a downgrade.
DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM team_memberships WHERE role='owner') THEN
  RAISE EXCEPTION 'resolve owner roles explicitly before downgrading platform management';
 END IF;
END $$;
DROP TABLE access_audit;
ALTER TABLE api_keys DROP COLUMN name, DROP COLUMN created_by_user_id;
ALTER TABLE team_memberships DROP CONSTRAINT team_memberships_role_check,
 ADD CONSTRAINT team_memberships_role_check CHECK(role IN ('viewer','operator'));
ALTER TABLE users DROP COLUMN platform_admin, DROP COLUMN email_verified;
