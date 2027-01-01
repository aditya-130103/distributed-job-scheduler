# Architecture and job delivery

The current schema is migration 000014. It includes transactional dispatch, Redis
delivery recovery, execution leases, durable notifications, scoped team access,
submission idempotency, delayed retries, destination circuits, stream quarantine
and callback signing.

Authentication now precedes job access: OIDC sessions authorize current human memberships; application keys authorize one application. Ownership is validated inside data operations. See [design](TEAM-ACCESS-DESIGN.md) and [setup/migration](TEAM-ACCESS.md).

## How to revise this design

Read this document for what the system currently does and why. Then read the [Redis recovery design](REDIS-RECOVERY-DESIGN.md) for delivery inspection, repair, and alternatives. [Durable dispatch](DURABLE-DISPATCH.md) contains test and rollout instructions; [requirements](REQUIREMENTS.md) separates delivered features from future work.

| Topic | Status | Evidence or next step |
|---|---|---|
| PostgreSQL as job authority, Redis Streams for delivery | Chosen architecture | Keep this path; compare alternatives through measurements rather than changing direction without evidence |
| Transactional submission, outbox dispatch, atomic worker claims | Implemented | PostgreSQL/Redis integration tests and CI |
| Worker capacity limits, deadlines, shutdown draining | Implemented | Bounded slots/drain plus lease-based crash recovery tests |
| Structured lifecycle logging | Implemented for API, worker, and notifier | Correlated stdout events, request IDs, and support triage guide |
| Delivery-aware Redis reconciliation and consumer-group restoration | Implemented, migration 000004 | Real PostgreSQL/Redis tests, race/vet checks, and process-level Redis-loss experiment |
| Worker leases/heartbeats and recovery of running work | Implemented for leased executions, migration 000005 | Integration/race tests and actual worker crash/pause during Redis outage; receiver deduplication remains necessary |
| Durable completion/failure callbacks | Implemented, migration 000006 | Atomic notification creation, PostgreSQL claims/retries, inspect/replay API; [design and tests](WEBHOOK-DELIVERY.md) |
| Stream cleanup and malformed-delivery quarantine | Implemented, migration 000013 | Bounded maintenance and two-worker runtime validation |
| Isolated Kubernetes deployment and KEDA scaling | Implemented and locally validated | Calico denial probes, migration-first rollout and fixed/KEDA load experiments |
| Hosted capacity and sustained SLOs | Not established | Validate the provider, run longer soak tests and tune against agreed objectives |

For behavioral or architectural changes, discuss the problem, options, proposed choice, tradeoffs, and validation first. A design question is not an instruction to edit runtime code. Keep documentation current when the design is agreed, and implement when implementation is requested. Record proposals as proposals rather than presenting them as working guarantees.

## Why PostgreSQL plus Redis Streams

The objective is to accept background work durably, control execution capacity, and make failures explainable. PostgreSQL owns job state. Redis Streams coordinates delivery to workers that wait for messages. Redis is used as a queue here, not merely as a cache of job records.

| Consideration | PostgreSQL-only job queue | PostgreSQL plus Redis Streams, our chosen path |
|---|---|---|
| Accept a job | Insert a pending job | Insert the job and its outbox event atomically |
| Find work | Workers poll and atomically claim eligible rows, possibly in batches | Dispatchers poll the outbox; workers block on Redis reads |
| Durable claims and outcomes | PostgreSQL | Still PostgreSQL: Redis does not remove these queries |
| Database cost | Polling, claims, and outcome writes | Claims and outcomes plus outbox inserts, claims, and confirmation writes |
| Many idle workers | Polling needs backoff/jitter to control query load | Blocking delivery moves waiting and consumer-group coordination to Redis |
| Burst traffic | Pending database rows buffer work | Outbox rows and Redis messages buffer work |
| Failure handling | Worker recovery remains necessary | Worker recovery plus cross-system publication and Redis-data-loss recovery |
| Operations | One stateful service to provision and tune | Two stateful services and their persistence, recovery, and retention policies |

We chose Redis Streams to separate delivery coordination from durable execution state and to build on the existing architecture. The tradeoff is extra writes, network hops, and recovery logic. This is not a claim that Redis makes every workload faster. A PostgreSQL-only queue with batching and SKIP LOCKED remains a valid benchmark alternative; short jobs may make the additional Redis/outbox work especially noticeable.

Batching helps either design. The useful comparison uses the same durability settings, job mix, worker resources, and latency objectives. Neither queue can compensate for insufficient execution capacity.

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
    DB -->|Reserve current pending attempts| Recovery[Recovery loop inside API]
    Recovery -->|Inspect receipt and group| Redis
    Recovery -->|Recheck and rearm lost delivery| DB
    DB -->|Claim due terminal notifications| Notifier
    Notifier -->|HTTP POST with stable event ID| Receiver
    Notifier -->|Persist result or retry time| DB
```

## Submission and publication

[The submission transaction](../backend/api-service/submission.go) inserts both the job and a `job_outbox` row. If either insert fails, both roll back. The API returns 201 after commit and does not contact Redis on the submission path. PostgreSQL must be available; Redis may be unavailable, including during API startup.

### Why a second table is necessary for this architecture

Two independent writes leave a failure window: INSERT job can commit, then Redis XADD can fail. A successful API response would leave a durable job with no delivery. The outbox records the obligation to publish inside the same transaction as job creation. The API does not write its own local file; PostgreSQL handles persistence on its configured storage.

```mermaid
sequenceDiagram
    participant C as Client
    participant A as API handler
    participant P as PostgreSQL
    participant D as Dispatcher goroutine
    participant R as Redis Streams
    C->>A: POST /jobs
    A->>P: BEGIN
    A->>P: INSERT jobs: J1, pending
    A->>P: INSERT job_outbox: E1, J1, attempt 0
    alt Both inserts succeed
        A->>P: COMMIT
        P-->>A: Committed
        A-->>C: 201 accepted
        D->>P: Claim eligible outbox events
        P-->>D: Claimed records, short transaction ends
        D->>R: XADD E1 / J1 / attempt 0
        R-->>D: Message ID
        D->>P: Record publication with matching claim token
    else Insert fails
        A->>P: ROLLBACK
        A-->>C: Error, no new committed job or event
    end
```

The sequence shows one possible ordering after commit. Dispatch may happen before or after the client receives 201; the HTTP handler does not wait for Redis. Writes within the open transaction are visible to that transaction, but not as committed rows to the dispatcher. In submission.go, deferred Rollback cleans up error paths; after a successful Commit it has nothing left to undo.

| Point in the successful flow | jobs row | job_outbox row |
|---|---|---|
| First INSERT, transaction open | Pending, uncommitted | Not inserted yet |
| Second INSERT, transaction open | Pending, uncommitted | Unpublished, uncommitted |
| COMMIT | Pending, committed | Unpublished, committed |
| Dispatcher claims | Pending | Claim token/expiry recorded; still unpublished |
| Redis accepts XADD | Pending until claimed by a worker | Still unpublished until SQL confirmation |
| Dispatcher confirms publication | May be pending, running, or already finished | published_at set; claim cleared |
| Worker claims and executes | Running, then a committed outcome | Publication status does not represent execution success |

### How the dispatcher chooses events

[The dispatcher](../backend/api-service/outbox.go) runs inside each API process:

1. Claim up to 16 due, unpublished events with `FOR UPDATE SKIP LOCKED`. A short database statement records a unique claim token, a 60-second claim expiry, and the publication-attempt count.
2. Publish outside that database transaction, using a two-second Redis budget per event.
3. Mark the event published only after Redis confirms XADD; store its receipt and schedule delivery inspection. Failed publications use jittered exponential backoff, capped at 60 seconds.
4. Fence confirmation/rescheduling by claim token. An old dispatcher cannot change a replacement owner's claim.
5. Poll once per second when idle or degraded; continue immediately after a successful full batch.

A dispatcher that stops before confirmation can leave events claimed for up to 60 seconds. Another dispatcher retries after expiry. A slow dispatcher can overlap with a replacement after expiry; duplicate publication is allowed and workers must handle it. The outbox uniqueness constraint is on `(job_id, attempt, topic)`.

The message envelope contains `event_id`, `id` (job ID), `attempt`, and `schema_version=1`. Failure events retain callback/error fields for history; the notifier sends from webhook_deliveries. Job execution data is loaded from PostgreSQL rather than copied from Redis.

The selection portion of the atomic claim statement is:

```sql
SELECT id FROM job_outbox
WHERE published_at IS NULL
  AND available_at <= now()
  AND (claim_until IS NULL OR claim_until <= now())
ORDER BY available_at, created_at, id
LIMIT 16 FOR UPDATE SKIP LOCKED;
```

The actual code embeds that selection in a CTE and updates the selected rows in the same statement. This is not a separate unlocked SELECT followed later by an UPDATE.

| Mechanism | Reason |
|---|---|
| published_at IS NULL | Only unconfirmed publications enter normal dispatch |
| available_at <= now() | Respect publication backoff |
| Missing or expired claim | Avoid taking a currently reserved event |
| Ordered candidate selection | Prefer earlier eligible events; concurrency and skipped locks mean this is not strict global FIFO |
| FOR UPDATE SKIP LOCKED | Concurrent dispatchers select different unlocked rows |
| claim_token | Fence confirmation/rescheduling from an old owner |
| claim_until | Allow an interrupted dispatcher claim to be retried |
| Short transaction before Redis I/O | Avoid holding database row locks during a slow network call |

### Why a batch of 16

Sixteen is an initial tuning choice, not a correctness rule or measured optimum. Batching reduces claim-query round trips; bounding a batch limits how much work one dispatcher reserves. Publication within a batch is sequential. The dispatcher publishes messages; workers execute jobs independently in bounded slots.

The current budgets also expose a tuning concern: 16 events × (2 seconds for Redis + 2 seconds for confirmation) = 64 seconds, before claim/query overhead, while the claim lasts 60 seconds. Slow operations can therefore allow later claims in the batch to expire. Token checks protect database ownership, but duplicate publication is still possible. Batch size, I/O budgets, and claim duration must be tuned together. A smaller batch or ownership renewal are options to evaluate; neither change is implemented by documenting it.

### Why duplicate handling remains necessary

```mermaid
flowchart LR
    A[Redis accepts event] --> B[Dispatcher dies before SQL confirmation]
    B --> C[Claim eventually expires]
    C --> D[Event is published again]
    D --> E[Worker checks the durable attempt before execution]
```

UNIQUE(job_id, attempt, topic) prevents duplicate outbox obligations for the same logical event. It does not make PostgreSQL and Redis one atomic system or prevent repeated XADD calls. The chosen guarantee is retryable, at-least-once publication with guarded execution ownership.

## Worker ownership and outcome

[Worker delivery handling](../backend/worker-service/consumer.go) parses the job/attempt identifier and calls [claimJob](../backend/worker-service/jobs.go). A conditional update changes `pending` to `running` only when `retry_count` matches the delivered attempt. It also generates an execution token and returns the current payload and settings. Only the successful claimant executes.

`retry_count` is the attempt generation: initial execution is 0; each scheduled retry increments it. Old-generation, already-running, cancelled, and terminal deliveries are acknowledged without execution. Database errors and not-yet-due work remain pending. Malformed or missing deliveries follow the durable quarantine/cleanup protocol in [stream cleanup](STREAM-CLEANUP.md); quarantine never changes job state or consumes a retry.

Claims also persist worker identity, lease expiry, and execution deadline. [Heartbeats](../backend/worker-service/leases.go) renew current unexpired ownership and cancel local work on loss/uncertainty. Completion locks the job and checks the same job ID, attempt, running status, execution token, and unexpired lease:

| Outcome | Atomic PostgreSQL transaction |
|---|---|
| Success | Mark completed, clear ownership/error, and insert a webhook delivery if configured |
| Retryable failure with retries left | Increment retry_count, return to pending, and insert the next jobs outbox event |
| Exhausted failure | Mark failed, insert a jobs:dlq outbox event, and insert a webhook delivery if configured |

The worker acknowledges the original Redis delivery only after this transaction commits. A failed transaction leaves ownership/status and the delivery visible for recovery. A duplicate terminal delivery can be acknowledged without rerunning the external action. Legitimate retries use a new attempt identity.

PUT edits are restricted to payload/settings before the first execution. Status and retry_count cannot be changed through PUT. Cancellation is a conditional pending-to-cancelled update, so cancellation and claiming have one winner. Conflicting mutations return 409.

The [execution reaper](../backend/api-service/execution_recovery.go) runs independently of pending-delivery inspection. It locks expired running leases in bounded batches and atomically commits the next pending attempt plus an outbox event, or exhausted failure plus a DLQ event and configured webhook delivery. It uses no Redis calls, so retries remain durable during Redis outages. This consumes an execution retry; restoring a lost pending delivery does not. See [the full protocol and failure diagram](WORKER-RECOVERY-DESIGN.md).

## Capacity, deadlines, and shutdown

- `WORKER_CONCURRENCY` defaults to 8 and accepts 1–128. Each slot executes one job before fetching again; there is no unbounded goroutine per message.
- Reads use `COUNT 1` and a one-second blocking timeout. The timeout permits shutdown checks; it is not a job deadline.
- Job deadlines are enforced for HTTP requests and the direct shell subprocess. The default is 30 seconds; accepted timeout settings are capped at 3600 seconds. Shell execution remains trusted-only, with no application sandbox or complete descendant-process isolation.
- HTTP jobs use GET, require a final 2xx status, and discard at most 1 MiB of response data instead of logging the response body.
- SIGTERM stops new reads and gives active work 20 seconds to drain while heartbeats continue, then cancels and allows a short final wait. Uncommitted leased executions become recoverable after expiry.
- The API drains HTTP requests, cancels its dispatcher, delivery inspector, and execution reaper, and waits for all three before closing clients. `HTTP_ADDR` overrides its default `:3001` listener.

## PostgreSQL state versus Redis tracking

| Term | Meaning |
|---|---|
| PostgreSQL pending job | Eligible durable state, subject to the delivered attempt matching |
| Unpublished outbox event | Durable obligation to publish, possibly delayed or temporarily claimed |
| Redis pending entry | A delivery assigned to a consumer but not acknowledged |
| `XREADGROUP ... >` | Read entries not previously delivered to the group; it does not recover abandoned pending entries |
| `XACK` | Remove pending-entry tracking, without deleting the stream entry |

| Identifier or counter | Meaning |
|---|---|
| Job ID | The logical job across all attempts |
| retry_count / attempt | Zero-based execution generation; increments when an execution failure schedules a new attempt |
| Outbox event ID | A particular publication obligation; stays stable if that event is republished |
| Redis message ID | A stream entry returned by XADD; duplicates can have different message IDs |
| publish_attempts | Publication attempts, independent of the execution retry budget |
| claim_token | Dispatcher publication ownership |
| execution_token | Fences worker renewal and outcome writes for one claimed execution |
| worker_id / lease_expires_at / execution_deadline | Process identity, renewable ownership expiry, and task deadline limiting renewal |
| redis_message_id | Latest confirmed Redis receipt stored on the outbox event |
| inspection_token / next_check_at | Fenced recovery reservation and fair next-check schedule |

Resending a missing message for the same pending attempt is delivery recovery, not an execution retry. The recovery loop keeps retry_count and event identity unchanged. It checks delivery evidence and rechecks durable state before rearming the outbox; age alone does not prove loss.

The publisher does not trim streams to an arbitrary MAXLEN. Workers perform bounded lifecycle-aware cleanup: an entry must be old enough, terminal in PostgreSQL and safe for every consumer group before Redis deletes it. Malformed deliveries are recorded in `stream_quarantine` before acknowledgement. Published outbox rows and PostgreSQL attempt/quarantine history are retained; their archive/retention policy remains open. See [stream cleanup](STREAM-CLEANUP.md).

## Submission retries

The [submission-idempotency contract](SUBMISSION-IDEMPOTENCY.md) distinguishes a repeated POST from a new intended job. Clients reuse an application-scoped key; PostgreSQL uniqueness protects all API replicas. Key/request hashes commit with the job and its initial outbox event, and a matching replay returns current job state without another event. This protects creation; worker execution and external HTTP effects retain their existing at-least-once boundaries.

## Guarantees and remaining gaps

The outbox fixes the old split-write failure: a job could previously commit in PostgreSQL, fail Redis publication, return 201, and never reach a worker. Publication now remains durably retryable while the database is intact.

This provides at-least-once publication and conditional execution ownership, not exactly-once external effects. An HTTP receiver may need an idempotency key if its action succeeds before the worker records completion.

The following remain outside the current guarantees:

- Legacy running rows without lease metadata require manual investigation. New execution attempts and recovery outcomes are persisted by the [retry/history design](JOB-RETRIES.md).
- Redis reconciliation covers current pending executions, not historical terminal/DLQ records. New notifications have independent PostgreSQL recovery; historical callbacks without delivery records are not automatically imported.
- A database crash without durable storage/backups: an outbox cannot replace persistent volumes and restore testing.
- [Reliable webhook delivery](WEBHOOK-DELIVERY.md) persists completed/failed notification obligations, attempts, retry times, and fenced claims. [Per-application signing and rotation](CALLBACK-SIGNING.md) are implemented; historical callback import remains separate work. The shared [execution policy](EXECUTION-POLICY.md) enforces operator-approved callback destinations.
- Hosted-provider boundaries, database/storage HA, backup automation, restore objectives, quotas/fairness, cron, priorities and dependencies remain open. The local Calico isolation and KEDA behavior have been validated; that evidence is not a hosted HA claim.

KEDA targets unread consumer-group lag with Redis 7's lagCount metric. Pending entries are bounded by worker slots and would understate waiting work. Local validation reached five workers and returned to one while reconciling every accepted job. Do not run the standalone CPU HPA and KEDA's HPA against the same Deployment simultaneously.

## What happens if Redis restarts

| Situation | Current behavior | Remaining boundary |
|---|---|---|
| Redis temporarily unavailable; data retained | Publication backs off and workers retry reads | Operational alerting and capacity validation |
| Restart retains stream and consumer group | Unread entries stay queued; abandoned pre-claim deliveries are repaired | General PEL/history cleanup remains deferred |
| Message disappears before publication is recorded | Unpublished event remains retryable | Existing dispatcher handles it after backoff/claim expiry |
| Message disappears after published_at is set, job still pending | Reconciler inspects receipt, rechecks attempt, and rearms the same event | Recovery latency depends on grace, backlog, polling, and dependency health |
| Worker has already claimed the job | Surviving worker renews its database lease; expired ownership produces retry/failure through the outbox | External effects require receiver idempotency; legacy unleased rows are excluded |
| Worker consumer group disappears | Workers restore it at 0; retained history can replay | Replay costs reads/claims; notifier now uses PostgreSQL and does not consume Redis |

Compose now uses named volumes; Kubernetes uses single-replica PostgreSQL/Redis StatefulSets with retained PVCs. Redis enables AOF with an every-second fsync policy. Persistence reduces loss risk but does not replace reconciliation, off-host backups, or restore testing. An outbox cannot protect data lost from the authoritative database. These development stores are not HA, and kind local storage remains tied to node/cluster lifetime. See the [storage and cutover guide](PERSISTENCE.md) and [recovery design](REDIS-RECOVERY-DESIGN.md).

## How to validate heavy-load claims

Burst handling and sustained throughput are different. For sustained traffic, successful service capacity must keep pace with the effective arrival rate, including execution retries. As a rough sizing example, 100 execution attempts/second × 2 seconds average execution time requires about 200 concurrent slots just to keep up. This is arithmetic, not a measured capability; it excludes headroom and other bottlenecks.

| Experiment | Measurements | What it establishes |
|---|---|---|
| Increase sustained submission rate | Accepted/completed jobs per second, API p95/p99, database CPU/connections/lock waits | Sustainable capacity and the first bottleneck |
| Mix short and long jobs | Queue waiting time separate from execution time, active slots, retries | Whether scheduling overhead or task execution dominates |
| Short traffic spike | Backlog size, oldest waiting age, drain time after the spike | Whether excess work remains recoverable and drains within the chosen objective |
| Increase worker replicas | Throughput gain, DB pressure, Redis latency, downstream saturation | Whether worker scale-out helps and where it stops helping |
| Failure injection | State of every accepted job, recovery delay, duplicate side effects | Recovery correctness rather than just process restart success |
| Equivalent PostgreSQL-only experiment | Same workload, resource budget, persistence, and retry policy | Whether the extra Redis/outbox complexity gives a measured benefit |

The reproducible local experiments compared one, two and four fixed workers and a
KEDA burst, reconciling 1,360 accepted jobs. They establish behavior for the
documented workload and constrained single-host environment, not a production
capacity ceiling. See [load validation](LOAD-VALIDATION.md). Longer steady-state and
destination-outage tests are still required before setting hosted SLOs.

## Code reading order and interview explanation

| Read | Responsibility | Question to answer |
|---|---|---|
| [handlers.go](../backend/api-service/handlers.go) | Validate input, call persistence, return acceptance | What does 201 actually promise? |
| [submission.go](../backend/api-service/submission.go) | Commit job and outbox together | What happens if either insert fails? |
| [migration 000003](../backend/db/migrations/000003_add_job_outbox.up.sql) | Publication state, uniqueness, execution token | Which invariants are enforced in PostgreSQL? |
| [main.go](../backend/api-service/main.go) and [outbox.go](../backend/api-service/outbox.go) | Start the background dispatcher; claim/publish/confirm | Why can publication replay, and why are locks short? |
| [recovery.go](../backend/api-service/recovery.go) and [migration 000004](../backend/db/migrations/000004_add_delivery_inspection.up.sql) | Inspect known delivery and rearm eligible pending attempts | Why is age insufficient, and what fences a stale repair? |
| [consumer.go](../backend/worker-service/consumer.go) | Bounded reads and acknowledgement | When may Redis delivery be acknowledged? |
| [jobs.go](../backend/worker-service/jobs.go) | Atomic claims and fenced outcome transactions | Why can duplicate deliveries not independently claim the same pending attempt? |
| [leases.go](../backend/worker-service/leases.go) and [execution_recovery.go](../backend/api-service/execution_recovery.go) | Renew ownership; recover expired executions through the outbox | What happens if a worker dies while Redis is also down? |
| [executor.go](../backend/worker-service/executor.go) | Execute with deadlines | Which failures belong to the job rather than publication? |

A defensible description is: "I addressed PostgreSQL–Redis dual-write failure with a transactional outbox and guarded execution claims. Delivery inspection restores lost pending messages while leaving healthy backlog queued. Per-execution database leases recover interrupted workers by committing retries through that same outbox, even during a Redis outage. I tested stale owners, database races, stream/group loss, and real worker crashes. HTTP retries carry a stable idempotency key; the receiver must deduplicate effects."

## Alternative: PostgreSQL-only queue

A worker with a free slot could instead select eligible due jobs in a short `FOR UPDATE SKIP LOCKED` transaction, persist ownership, commit, then execute. This would eliminate Redis publication for job execution, but still require deadlines, leases, and idempotent side effects.

The current design retains Redis. The dispatcher polls unpublished events; the recovery loop inspects published current pending attempts. Workers access PostgreSQL to claim delivered identifiers; no separate database-polling execution path exists. Neither architecture is automatically faster—measure the target workload.

See [requirements](REQUIREMENTS.md), [tests and rollout](DURABLE-DISPATCH.md), and [remaining work](../TODO.md).
