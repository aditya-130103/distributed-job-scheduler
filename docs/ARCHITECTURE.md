# Architecture and job delivery

Reviewed against the implementation on 2026-12-29. Sections marked **current** describe the code; sections marked **proposed** describe changes that have not been implemented.

## Current: how a worker gets its job

The worker waits for messages in Redis Streams. It does not query PostgreSQL for unfinished jobs, and Redis is not used as a read-through cache for the jobs table.

```mermaid
flowchart LR
    Client --> API
    API -->|1. INSERT job| PG[PostgreSQL jobs table]
    API -->|2. XADD job snapshot| Redis[Redis jobs stream]
    Redis -->|3. XREADGROUP| Worker
    Worker -->|4. Execute| Task[HTTP request or shell command or noop]
    Worker -->|5. UPDATE outcome| PG
    Worker -->|6. XACK| Redis
```

The two API writes are separate operations, not one transaction across PostgreSQL and Redis. Execution can start as soon as the stream entry is available, even before the API response reaches the caller.

1. [createJobHandler](../backend/api-service/handlers.go) inserts the full job into PostgreSQL with status `pending`.
2. It calls `XADD` on the `jobs` stream with a snapshot containing ID, type, payload, retry fields, timeout, callback URL, and timestamps. It returns `201 Created` even if XADD fails; that failure is only logged.
3. [worker startup](../backend/worker-service/main.go) creates the `workers` consumer group at stream position `0` if it does not exist. Each worker uses its hostname as the consumer name.
4. [consumeJobs](../backend/worker-service/consumer.go) calls `XREADGROUP` with group `workers`, stream `jobs`, ID `>`, count `1`, and block `0`.
5. `parseJobFromMessage` builds the job directly from the stream fields. The worker does not fetch or claim the current PostgreSQL row before execution.
6. `go jobExecuter(...)` executes the snapshot asynchronously. [The executor](../backend/worker-service/executor.go) updates PostgreSQL after execution, republishes retry/DLQ messages where applicable, and attempts XACK. Several database/publication failures are only logged, so acknowledgement can still occur after a failed state update.

### What the Redis read options mean

| Option | Meaning in this implementation |
|---|---|
| `GROUP workers <consumer>` | Workers share a consumer group; Redis assigns newly delivered entries among readers |
| `STREAMS jobs >` | Read entries not previously delivered to any consumer in that group; this is not a query for unfinished PostgreSQL jobs |
| `COUNT 1` | Return at most one entry per read; this does not limit concurrent execution to one job |
| `BLOCK 0` | Wait indefinitely when no new entry is available, until data arrives or the connection ends |
| `XACK` | Remove the entry from the group's pending-entry list; it does not delete the stream entry |

The consume loop immediately reads again after launching an execution goroutine. There is currently no worker-slot limit, so it does not wait until the worker is free. A bounded execution pool and capacity-aware fetching are planned.

Consumer groups track pending deliveries, but they do not automatically finish or reassign abandoned work in this code. The worker only reads `>`; there is no pending-entry reclaim loop. Redis's initial assignment of an entry also does not prevent two different stream entries for the same job from executing concurrently.

### PostgreSQL and Redis have different responsibilities

| | PostgreSQL | Redis Streams |
|---|---|---|
| Current data | Job payload, current status, retry count, error, timestamps | Job snapshots, delivery IDs, consumer-group pending entries, failure events |
| Current purpose | Persistence and API/dashboard queries | Delivery of work to workers and failure events to the notifier |
| Worker reads before executing? | No | Yes |
| Completion behavior | Worker updates the row; there is no full attempt-history table | XACK clears pending tracking; retention/trimming controls entry lifetime |
| Redis outage recovery today | Jobs may still exist, but no process scans them to rebuild delivery | Failed publications and abandoned pending entries are not automatically recovered |

A PostgreSQL job with status `pending`, a Redis pending entry, and a proposed pending outbox event are different things. They mean, respectively: the stored job state; a delivered-but-unacknowledged message; and an event still awaiting confirmed publication.

## Current: why the first change is necessary

For example, job J is inserted successfully, but Redis is unavailable during XADD. The API returns 201. J remains in PostgreSQL, while the worker waits on Redis and never sees J. Keeping a database row is not enough to make it execute: a component must dispatch or claim it.

Related current limitations:

- The executor never writes `running` before work starts. A job can still appear pending while executing.
- The cancel endpoint changes PostgreSQL, but the worker can still execute an already-enqueued snapshot. There is no atomic cancel-versus-claim decision.
- Retry publication and DLQ publication have the same independent-write problem as submission.
- Approximate MAXLEN trimming is not coordinated with consumer progress; stream retention is not a recovery guarantee.
- No automatic reconstruction exists if Redis loses entries already reported as published.

## Proposed: transactional outbox plus authoritative worker claims

The proposed first milestone keeps Redis delivery and makes PostgreSQL authoritative for execution eligibility. The outbox is a PostgreSQL table recording events that must be published. It is not another queue product or a requirement to introduce a separate service.

```mermaid
flowchart LR
    Client --> API
    API -->|One transaction| DB[PostgreSQL: job and outbox event]
    DB -->|After commit| Accepted[201 Created]
    DB -->|Read due outbox events| Dispatcher
    Dispatcher -->|Publish with retries| Redis[Redis jobs stream]
    Redis -->|Read job and attempt identifiers| Worker
    Worker -->|Atomically claim eligible attempt| DB
    Worker -->|Execute after successful claim| Task
    Worker -->|Persist outcome and follow-up events| DB
    Worker -->|Acknowledge after durable transition| Redis
```

### Proposed publication steps

1. Insert the job and its outbox event in one PostgreSQL transaction. Return 201 only after commit. Neither record should remain if the transaction rolls back.
2. Run a bounded dispatcher in the API process initially. Multiple replicas must claim disjoint outbox batches using short database transactions and expiring ownership. Do not hold long database transactions while waiting on Redis.
3. Publish a stable event ID, job ID, and attempt/generation identifier. Record confirmed publication only after Redis accepts it. Failed publication remains retryable with backoff; expired dispatcher claims can be picked up after restart.
4. Allow the API to start and accept work when PostgreSQL is healthy but Redis is unavailable. The dispatcher reports degradation and backlog rather than making Redis a hard requirement for submission.

Proposed outbox fields: event ID, job ID, event type, attempt/generation, payload/schema version where needed, created/due timestamps, publication timestamp, publish-attempt count, last error, and expiring claim ownership. Final SQL belongs with the implementation migration.

### Proposed worker steps

1. Receive the message from Redis; use its job/attempt identifiers to find the current database state.
2. Atomically transition the eligible attempt from pending to running and return its payload. Only the worker whose conditional claim succeeds may execute. Stale attempts and terminal/cancelled jobs must not execute.
3. Make cancellation and editing obey the same state-transition rules. A separate read followed by an unconditional update is not sufficient.
4. Persist outcome changes and any retry/DLQ publication event in a transaction, then acknowledge the original delivery. A failed durable transition must not be treated as completed work.

A plain conditional pending-to-running claim is not the complete recovery design. Worker leases, heartbeats, fenced completion, and pending-entry reclamation follow in the next milestone. A worker that dies after claiming would otherwise leave a running job stranded.

### Duplicates and the scope of the guarantee

A dispatcher can publish successfully and crash before marking the outbox event published. Retrying that event can produce another Redis entry. Stable event/attempt identity and atomic database claims are therefore part of the outbox change, not optional cleanup. Different retry attempts need different identities so a legitimate retry is not discarded.

This is at-least-once publication, not exactly-once external side effects. An HTTP receiver may need an idempotency key when its action can succeed before the worker records completion.

The outbox repairs failed or unconfirmed publication. Recovering work after Redis loses already-confirmed entries additionally requires a durable-state reconciliation policy. Likewise, PostgreSQL durability depends on persistent storage and tested backup/restore. Neither is solved by adding an outbox table alone.

### Acceptance scenarios for this milestone

- Accept a job while Redis is unavailable; publish it when Redis recovers, including after dispatcher restart.
- Fail the creation transaction and verify that neither a job nor an outbox event survives.
- Crash after XADD but before publication confirmation and verify duplicate delivery cannot claim the same attempt concurrently.
- Race cancellation against a claim and observe one valid state transition.
- Deliver stale events for completed/cancelled jobs and old retry attempts; none should start an invalid execution.
- Fail retry publication or outcome persistence; preserve recoverable state and do not acknowledge unfinished durable work.

These are planned integration checks, not tests that currently exist or have passed.

## Alternative: workers could poll PostgreSQL directly

Yes: a worker with a free execution slot could find an eligible queued row in PostgreSQL and claim it. That is a valid database-backed queue architecture, but it is not implemented here. A broad query for jobs that are not done is unsafe because it includes work another worker already owns, cancelled work, or retries that are not due yet.

A correct database-polling worker uses a short transaction: select eligible due rows with `FOR UPDATE SKIP LOCKED`, update them to running with ownership/attempt information, then commit before executing. Merely selecting a locked row and releasing the lock without recording ownership is insufficient. Crash recovery still needs leases and idempotent external effects.

| Choice | Benefit | Responsibility |
|---|---|---|
| PostgreSQL queue only | Fewer components and no job-to-Redis publication gap | Indexed due-work queries, polling/wakeup policy, safe claims, and lease recovery |
| PostgreSQL + outbox + Redis | Reuses this repository's stream delivery and KEDA integration; separates durable state from delivery | Outbox publication, duplicate handling, consumer recovery, and Redis-loss reconciliation |

Neither option is automatically faster or more production-ready; measure the workload. The documented proposal retains Redis to improve the existing architecture. It does not add a second independent PostgreSQL job-polling loop alongside Redis workers. Only the dispatcher polls outbox events; Redis workers then access PostgreSQL to claim a specific delivered job.

## Other current service behavior

- API routes: `POST /jobs`, `GET /jobs`, `GET /jobs/{id}`, `PUT /jobs/{id}`, and `POST /jobs/{id}/cancel`. There is no DELETE or manual-retry endpoint.
- `noop` completes immediately. `http_call` performs GET using the payload URL; HTTP error status alone is not currently treated as execution failure. `shell` runs `sh -c` in the worker environment. Execution is not sandboxed by application code and the stored timeout is not enforced.
- Validation checks supported type and nonnegative retry/timeout values; zero is replaced by the default. Per-type validation, upper bounds, and destination restrictions are future requirements.
- The notifier consumes `jobs:dlq` and sends failure callbacks only. It makes up to three attempts with squared-attempt delays, not exponential backoff, then acknowledges even if delivery failed. Completed jobs have no callback; clients can query their status.
- The dashboard polls HTTP endpoints periodically. SSE, manual replay, and attempt history remain future work.
- KEDA configuration targets pending Redis entries. A separate CPU HPA manifest also exists; do not install competing autoscalers for the same Deployment. Neither scaling mechanism supplies execution ownership or crash recovery.
- There is no scheduler-service today. Delayed/cron scheduling can follow reliable job execution.

See [requirements and scope](REQUIREMENTS.md) and [the implementation backlog](../TODO.md).
