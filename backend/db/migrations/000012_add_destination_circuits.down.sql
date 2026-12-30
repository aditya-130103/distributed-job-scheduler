-- Stop updated executors before removing coordination.
ALTER TABLE webhook_deliveries DROP COLUMN deferred_reason, DROP COLUMN circuit_wait_started_at;
ALTER TABLE jobs DROP COLUMN deferred_reason, DROP COLUMN circuit_wait_started_at;
DROP TABLE destination_circuits;
