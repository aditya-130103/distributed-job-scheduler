CREATE TABLE callback_inbox (
 application_id UUID NOT NULL,
 event_id UUID NOT NULL,
 body_hash BYTEA NOT NULL CHECK(octet_length(body_hash)=32),
 received_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(application_id,event_id)
);
CREATE TABLE callback_results (
 application_id UUID NOT NULL,
 event_id UUID NOT NULL,
 job_id UUID NOT NULL,
 status TEXT NOT NULL CHECK(status IN ('completed','failed')),
 PRIMARY KEY(application_id,event_id),
 FOREIGN KEY(application_id,event_id) REFERENCES callback_inbox(application_id,event_id)
);
