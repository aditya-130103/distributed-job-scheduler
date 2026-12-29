# Architecture and job delivery

Updated 2026-12-29. Transactional publication and execution claims are implemented with migration 000003. Automatic recovery of abandoned worker claims remains future work.

## Current flow

Workers receive work through Redis Streams. The API's background dispatcher polls PostgreSQL's outbox; workers then claim a specific delivered job in PostgreSQL. Workers do not scan the jobs table for unfinished work.

```mermaid
flowchart LR
    Client --> API
    API -->|One transaction| DB[PostgreSQL: job and outbox event]
    DB -->|After commit| Accepted[201 Created]
    DB -->|Claim due events| Dispatcher[Dispatcher inside API process]
    Dispatcher -->|XADD with retries| Redis[Redis jobs stream]
    Redis -->|XREADGROUP| Worker[Bounded worker slots]
    Worker -->|Atomic attempt claim| DB
    Worker -->|Execute after claim| Task
    Worker -->|Commit outcome and retry or failure event| DB
    Worker -->|XACK after durable transition| Redis
```

## Submission and publication

[The submission transaction](../backend/api-service/submission.go) inserts both the job and a `job_outbox` row. If either insert fails, both roll back. The API returns 201 after commit and does not contact Redis on the submission path. PostgreSQL must be available; Redis may be unavailable, including during API startup.

[The dispatcher](../backend/api-service/outbox.go) runs inside each API process:

1. Claim up to 16 due, unpublished events with `FOR UPDATE SKIP LOCKED`. A short database statement records a unique claim token, a 60-second claim expiry, and the publication-attempt count.
2. Publish outside that database transaction, using a two-second Redis budget per event.
3. Mark the event published only after Redis confirms XADD. Failed publications are rescheduled with jittered exponential backoff, capped at 60 seconds.
4. Fence confirmation/rescheduling by claim token. An old dispatcher cannot change a replacement owner's claim.
5. Poll once per second when idle or degraded; continue immediately after a successful full batch.

A dispatcher that stops before confirmation can leave events claimed for up to 60 seconds. Another dispatcher retries after expiry. A slow dispatcher can overlap with a replacement after expiry; duplicate publication is allowed and workers must handle it. The outbox uniqueness constraint is on `(job_id, attempt, topic)`.

The message envelope contains `event_id`, `id` (job ID), `attempt`, and `schema_version=1`. Failure events also contain the notifier's callback/error fields. Job execution data is loaded from PostgreSQL rather than copied from Redis.

## Worker ownership and outcome

[Worker delivery handling](../backend/worker-service/consumer.go) parses the job/attempt identifier and calls [claimJob](../backend/worker-service/jobs.go). A conditional update changes `pending` to `running` only when `retry_count` matches the delivered attempt. It also generates an execution token and returns the current payload and settings. Only the successful claimant executes.

`retry_count` is the attempt generation: initial execution is 0; each scheduled retry increments it. Old-generation, already-running, cancelled, and terminal deliveries are acknowledged without execution. Missing jobs, malformed messages, future attempts, or database errors remain pending and are logged; automated quarantine/reclamation is not implemented yet.

Completion is conditional on the same job ID, attempt, running status, and execution token:

| Outcome | Atomic PostgreSQL transaction |
|---|---|
| Success | Mark completed, clear ownership/error |
| Retryable failure with retries left | Increment retry_count, return to pending, and insert the next jobs outbox event |
| Exhausted failure | Mark failed and insert a jobs:dlq outbox event with callback/error details |

The worker acknowledges the original Redis delivery only after this transaction commits. A failed transaction leaves ownership/status and the delivery visible for recovery. A duplicate terminal delivery can be acknowledged without rerunning the external action. Legitimate retries use a new attempt identity.

PUT edits are restricted to payload/settings before the first execution. Status and retry_count cannot be changed through PUT. Cancellation is a conditional pending-to-cancelled update, so cancellation and claiming have one winner. Conflicting mutations return 409.

## Capacity, deadlines, and shutdown

- `WORKER_CONCURRENCY` defaults to 8 and accepts 1–128. Each slot executes one job before fetching again; there is no unbounded goroutine per message.
- Reads use `COUNT 1` and a one-second blocking timeout. The timeout permits shutdown checks; it is not a job deadline.
- Job deadlines are enforced for HTTP requests and the direct shell subprocess. The default is 30 seconds; accepted timeout settings are capped at 3600 seconds. Shell execution remains trusted-only, with no application sandbox or complete descendant-process isolation.
- HTTP jobs use GET, require a final 2xx status, and discard at most 1 MiB of response data instead of logging the response body.
- SIGTERM stops new reads and gives active work 20 seconds to drain, then cancels and allows a short final wait. Forced termination can leave running claims that need the next recovery milestone.
- The API drains HTTP requests, cancels its dispatcher, and waits before closing clients. `HTTP_ADDR` overrides its default `:3001` listener.

## PostgreSQL state versus Redis tracking

| Term | Meaning |
|---|---|
| PostgreSQL pending job | Eligible durable state, subject to the delivered attempt matching |
| Unpublished outbox event | Durable obligation to publish, possibly delayed or temporarily claimed |
| Redis pending entry | A delivery assigned to a consumer but not acknowledged |
| `XREADGROUP ... >` | Read entries not previously delivered to the group; it does not recover abandoned pending entries |
| `XACK` | Remove pending-entry tracking, without deleting the stream entry |

The new publisher does not trim streams to an arbitrary MAXLEN. Safe retention, outbox cleanup, and durable-state reconciliation still need implementation; retained data grows until an operator applies a considered policy. Published outbox rows are retained for inspection.

## Guarantees and remaining gaps

The outbox fixes the old split-write failure: a job could previously commit in PostgreSQL, fail Redis publication, return 201, and never reach a worker. Publication now remains durably retryable while the database is intact.

This provides at-least-once publication and conditional execution ownership, not exactly-once external effects. An HTTP receiver may need an idempotency key if its action succeeds before the worker records completion.

The following are not solved by this milestone:

- A worker dying after claiming a job, or a failed outcome write leaving it running: needs leases/heartbeats, fenced recovery, and a pending-entry reclaimer. The execution token is a foundation, not a complete lease protocol.
- Redis losing entries already confirmed published: needs reconciliation against durable job state. An ordinary Redis outage with retained state differs from data loss.
- A database crash without durable storage/backups: an outbox cannot replace persistent volumes and restore testing.
- Reliable webhook recovery: the notifier still attempts failure callbacks in memory and acknowledges after its retry loop, including exhausted delivery failure. Success callbacks, signed event IDs, and delivery persistence remain planned.
- Tenant authentication, safe public execution, delayed job retries/cron, and server-side pagination remain planned. Lag-based autoscaling is configured but still needs live validation.

KEDA now targets unread consumer-group lag with Redis 7's lagCount metric. Pending entries are bounded by worker slots and would understate waiting work. Configuration compatibility is checked, but live scale-up/down still needs testing. Do not run the standalone CPU HPA and KEDA's HPA against the same Deployment simultaneously.

## Alternative: PostgreSQL-only queue

A worker with a free slot could instead select eligible due jobs in a short `FOR UPDATE SKIP LOCKED` transaction, persist ownership, commit, then execute. This would eliminate Redis publication for job execution, but still require deadlines, leases, and idempotent side effects.

The current design retains Redis to build on the existing delivery architecture. Only the dispatcher polls outbox events. Redis workers access PostgreSQL to claim delivered identifiers; there is no second independent job-polling path. Neither design is automatically faster—measure the target workload.

See [requirements](REQUIREMENTS.md), [tests and rollout](DURABLE-DISPATCH.md), and [remaining work](../TODO.md).
