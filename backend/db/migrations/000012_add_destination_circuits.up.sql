CREATE TABLE destination_circuits (
 traffic TEXT NOT NULL CHECK (traffic IN ('job','callback')),
 origin TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT 'closed' CHECK (state IN ('closed','open','half_open')),
 generation BIGINT NOT NULL DEFAULT 0,
 failures INTEGER NOT NULL DEFAULT 0 CHECK (failures>=0),
 window_started_at TIMESTAMPTZ,
 open_until TIMESTAMPTZ,
 probe_token UUID,
 probe_until TIMESTAMPTZ,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(traffic,origin),
 CHECK ((state='half_open')=(probe_token IS NOT NULL AND probe_until IS NOT NULL)),
 CHECK ((probe_token IS NULL)=(probe_until IS NULL)),
 CHECK ((state='closed')=(open_until IS NULL))
);
ALTER TABLE jobs ADD COLUMN deferred_reason TEXT, ADD COLUMN circuit_wait_started_at TIMESTAMPTZ;
ALTER TABLE webhook_deliveries ADD COLUMN deferred_reason TEXT, ADD COLUMN circuit_wait_started_at TIMESTAMPTZ;
