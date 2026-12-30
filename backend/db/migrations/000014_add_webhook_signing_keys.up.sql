-- Signing secrets are derived by the API/notifier, never stored here.
CREATE TABLE webhook_signing_keys (
 id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
 application_id UUID NOT NULL REFERENCES applications(id),
 root_key_id TEXT NOT NULL CHECK (root_key_id ~ '^[A-Za-z0-9_-]{1,64}$'),
 state TEXT NOT NULL CHECK (state IN ('pending','active','retiring','revoked')),
 created_by_user_id UUID REFERENCES users(id),
 created_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 activated_at TIMESTAMPTZ,
 retire_at TIMESTAMPTZ,
 revoked_at TIMESTAMPTZ,
 CHECK ((state='revoked')=(revoked_at IS NOT NULL)),
 CHECK (state NOT IN ('active','retiring') OR activated_at IS NOT NULL),
 CHECK (state<>'pending' OR (activated_at IS NULL AND retire_at IS NULL)),
 CHECK (state<>'active' OR retire_at IS NULL),
 CHECK (state<>'retiring' OR retire_at IS NOT NULL)
);
CREATE UNIQUE INDEX webhook_signing_one_active ON webhook_signing_keys(application_id) WHERE state='active';
CREATE UNIQUE INDEX webhook_signing_one_pending ON webhook_signing_keys(application_id) WHERE state='pending';
CREATE INDEX webhook_signing_app ON webhook_signing_keys(application_id,created_at DESC,id);
