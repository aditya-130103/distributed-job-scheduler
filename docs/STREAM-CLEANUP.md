# Redis stream cleanup and delivery quarantine

Redis Streams are our delivery transport. XACK removes pending-delivery tracking but leaves the stream entry. Redis LRU eviction removes whole keys and cannot distinguish completed work from outstanding work. Use explicit noeviction configuration and lifecycle-aware cleanup. PostgreSQL remains authoritative.

## Decisions

| Concern | Decision | Reason |
|---|---|---|
| Where maintenance runs | One bounded background loop per worker process | Reuses worker database/Redis connections and delivery parsing; no new service |
| Retention | Jobs stream: one day; diagnostic DLQ stream: seven days, measured from Redis entry ID | Keep a short delivery trail; durable jobs, outbox, attempts and callbacks remain stored |
| Normal deletion | Entry is old enough, its job is terminal, and every consumer group has advanced past it | Age alone must not discard unread or outstanding work |
| Pending tracking | Clear stale `workers` tracking only for terminal jobs or durably quarantined messages | Active/nonterminal jobs remain protected; other groups' pending entries block deletion |
| Invalid delivery | Commit sanitized quarantine metadata before acknowledging | Preserve evidence even when parsing prevents execution |
| Missing message body | Persist a tombstone observation, then atomically confirm absence and idle pending tracking before XACK | Accepted jobs still recover through their retained outbox; this removes only unusable tracking |
| Restarts / replicas | Idempotent quarantine insert; Redis Lua rechecks exact contents and group state before mutation | Crashes and overlapping cleaners must be safe |

No MAXLEN trimming, key expiry, XDEL-on-every-ack, or database history deletion is introduced. A pending or running job's valid stream entries remain, even when older than retention. Unknown job IDs remain for operator investigation. `jobs:dlq` is diagnostic history; callbacks use PostgreSQL and do not consume that stream. With no DLQ consumer groups, old entries can be removed after terminal-state verification.

```mermaid
flowchart TD
    A[Read bounded stream or pending batch] --> B{Message valid?}
    B -- No / body missing --> C[Commit sanitized quarantine record]
    C --> D[Atomically recheck contents or absence and pending state]
    D --> E[Acknowledge only our workers group]
    B -- Yes --> F{Old entry and terminal job?}
    F -- No --> G[Keep entry]
    F -- Yes --> H{All groups have read it; no other group's pending delivery?}
    H -- No --> G
    H -- Yes --> I[Recheck fingerprint, age and group state in Redis Lua]
    I --> J[Clear stale workers tracking and delete this entry]
    C -. Database failure .-> G
```

## Quarantine contract

`stream_quarantine` is an operator diagnostic table keyed by stream, message ID and content fingerprint. Store a bounded reason, valid UUID identifiers if available, a valid attempt number, field count and first-observed time. Do not store raw payloads, URLs, arbitrary field values or parser error text. The SHA-1 fingerprint is an equality guard compatible with Redis Lua, not an authentication mechanism. Redis access remains trusted infrastructure access.

Malformed data includes missing/invalid job UUIDs, unsupported schema versions and invalid attempt numbers. Database errors, unknown job records, not-yet-due work, and claim conflicts are not malformed data. Quarantine never marks a job failed or changes its retry count. If a valid durable job still needs delivery, existing reconciliation can publish it again. Unsupported-version messages require deployment/producer investigation; there is no automatic quarantine replay API.

A crash after the quarantine commit but before XACK leaves a repeatable insert and pending message. A periodic pending-list pass handles entries abandoned by a previous worker. A stream recreated with reused IDs must match the complete fingerprint before any acknowledgement or deletion. Missing-body cleanup rechecks absence atomically.

Duplicate field names cannot be represented faithfully by the Redis client's decoded map; the Lua guard leaves such entries untouched for operator inspection.

## Bounded work and settings

| Environment variable | Default | Allowed range |
|---|---:|---:|
| STREAM_CLEANUP_INTERVAL_SECONDS | 1 | 1–300 |
| STREAM_CLEANUP_BATCH_SIZE | 128 | 1–512 |
| STREAM_RETENTION_SECONDS | 86400 | 60–2592000 |
| DLQ_RETENTION_SECONDS | 604800 | 60–7776000 |
| STREAM_PENDING_GRACE_SECONDS | 60 | 5–86400 |

Each pass visits one bounded pending-list batch and one bounded old-entry batch per stream, with database terminal-state lookup batched by job UUID. Independent cursors advance past protected entries and wrap; a restart rescans from the beginning. Each pass has a deadline. Replicas may duplicate inspection work; idempotent database inserts and atomic Redis guards make mutations safe. More than 16 consumer groups causes deletion to pause rather than running an unbounded Lua loop.

`stream_maintenance_events_total{stream,outcome}` distinguishes quarantine, acknowledgement, deletion, skipped candidates and errors. Logs include stream/message IDs and bounded reasons; IDs are not metric labels. A dependency error authorizes no deletion or uncommitted acknowledgement.

## Rollout and operations

Apply migration 000013 before starting updated workers; workers check for the quarantine table at startup. The migration is additive and does not delete existing messages. Deploy workers with retention settings consistent across replicas. Existing recovery, API and notifier behavior is preserved. Roll back worker binaries without dropping the diagnostic table.

Operators inspect quarantine through trusted database access, for example:

```sql
SELECT stream, message_id, reason, job_id, attempt, first_seen_at
FROM stream_quarantine ORDER BY first_seen_at DESC LIMIT 100;
```

No new dashboard page or public logs/quarantine API is added. PostgreSQL quarantine/history retention remains follow-up work. Protected backlog can still fill Redis: set an appropriate memory limit with headroom, monitor memory/backlog and investigate blocked groups. Cleanup is not a capacity guarantee; initial scan settings need load measurement.

## Validation

Exercise old completed entries, recent entries, unread groups, active jobs, scheduled waits, other consumers, diagnostic DLQ entries, malformed messages, missing bodies, database failures, duplicate cleaners and stream/group recreation. Verify quarantine commits precede acknowledgements and durable job/outbox/callback records remain unchanged. Use disposable stores for destructive experiments.

Validation passed: six-module integration tests with race detection and vet, migration rollback/reapply checks, and a disposable two-worker container experiment. The runtime experiment preserved a future-due job and durable rows while cleaning terminal/quarantined entries, then continued maintenance after one worker was killed and restarted. Fixtures used old Redis IDs and adjusted pending idle time to exercise age boundaries without waiting days; this is correctness evidence, not sustained-load capacity.
