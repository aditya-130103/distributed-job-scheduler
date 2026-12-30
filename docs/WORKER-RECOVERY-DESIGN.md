# Worker execution leases and crash recovery

Updated 2026-12-29. **Implemented with migration 000005 and validated against real PostgreSQL/Redis.** The design was published first in f03c737. This extends the existing transactional outbox and [pending-delivery recovery](REDIS-RECOVERY-DESIGN.md).

## Problem and ownership scope

A worker can claim a job in PostgreSQL and crash before saving an outcome. Without an execution lease, it remains running indefinitely; the pending-delivery reconciler correctly excludes it. A Redis message or idle time cannot establish whether a running execution is still healthy.

Ownership is a **per-execution lease**, not global leader election. All worker pods remain active. Each execution has an owner token and an expiry; a worker with several execution slots renews each active execution separately.

| Failure | Responsible mechanism |
|---|---|
| Initial or retry publication fails | Existing outbox dispatcher |
| Published delivery disappears while job is pending | Existing Redis delivery inspector |
| Worker stops before claiming | Existing pending-delivery inspection |
| Worker stops after claiming, or outcome commit fails | Execution lease expires; new recovery loop handles it |
| Lost already-published failure callback | New notifications use [PostgreSQL delivery records](WEBHOOK-DELIVERY.md); historical callbacks without records need manual handling |

## Chosen protocol

Migration [000005](../backend/db/migrations/000005_add_execution_leases.up.sql) adds worker_id, lease_expires_at, and execution_deadline to jobs, a constraint on lease metadata, and an index for expired running leases. The existing execution_token fences ownership. No new service or queue is required. Read [leases.go](../backend/worker-service/leases.go), [jobs.go](../backend/worker-service/jobs.go), and [execution_recovery.go](../backend/api-service/execution_recovery.go) for the implementation.

1. **Claim:** the pending-to-running transition records a unique execution token, a worker identity unique to the process, a lease expiry, and a task deadline using PostgreSQL time.
2. **Execute and renew:** renew only while the same token/attempt owns a running, unexpired execution. Renewal cannot revive an expired lease. Extensions are capped at the stored task deadline plus a five-second outcome-commit allowance.
3. **Handle uncertainty:** derive a conservative local ownership deadline from database-reported remaining lease time and the start of the database request, with a safety margin. Bound renewal queries by that deadline. Retry transient renewal failures within the remaining allowance; cancel local work if ownership is lost or cannot be confirmed in time. Task timeout and process cancellation also reach the executor.
4. **Finish:** lock/recheck ownership and lease validity before committing an outcome. Heartbeats continue through outcome handling, bounded by the task deadline plus commit allowance. Release lease metadata with the state transition. A stale/expired owner cannot commit success, retry, or failure.
5. **Recover:** a separate bounded API loop selects expired running leases using FOR UPDATE SKIP LOCKED and rechecks under row locks. If retry_count is below max_retries, clear old ownership, increment retry_count, and insert the next attempt's jobs outbox event in the same transaction. Otherwise commit failed plus a jobs:dlq event. Record execution_lease_expired as the reason. Redis is not contacted by this transaction.

Lease renewal, normal completion, and recovery must arbitrate through PostgreSQL row locks. Time-sensitive checks happen after acquiring the row lock so a query that waited cannot use an earlier observation of lease validity. Use database time for authoritative expiry; local timers reduce work after ownership uncertainty and cannot provide hard real-time process isolation.

## Worker dies while Redis is also down

This is the reason to reuse the outbox instead of publishing directly from recovery:

| Step | jobs | job_outbox / Redis |
|---|---|---|
| Worker A claims attempt 0 | Running, owned by A | Original message delivered |
| A crashes; its lease expires | Running until recovery acts | Heartbeats stop |
| Recovery transaction commits | Pending, attempt 1, old ownership cleared | New unpublished event for attempt 1 |
| Dispatcher tries Redis during outage | Still pending, attempt 1 | Event stays unpublished; backoff schedules another publication attempt |
| Redis returns | Still pending until claimed | Dispatcher publishes attempt 1 |
| Worker B wins the normal claim | Running, attempt 1, fresh ownership | B executes |

```mermaid
sequenceDiagram
    participant W as Worker A
    participant P as PostgreSQL
    participant R as Execution recovery
    participant D as Outbox dispatcher
    participant Q as Redis
    participant B as Worker B
    W->>P: Claim attempt 0 with lease
    Note over W: Worker crashes
    Note over P: Lease expires
    R->>P: BEGIN; lock and recheck expired execution
    R->>P: Pending attempt 1 + new outbox event; COMMIT
    D->>Q: Publish attempt 1
    Q--xD: Redis unavailable
    D->>P: Keep unpublished; schedule publication retry
    Note over Q: Redis recovers
    D->>Q: Publish attempt 1
    Q->>B: Deliver attempt 1
    B->>P: Claim with new execution token and lease
```

Both retry state and its publication obligation commit, or neither does. If the API crashes after this commit, another dispatcher can publish; an interrupted dispatch claim may first need to expire. If PostgreSQL is unavailable, recovery waits for it rather than making Redis the authority.

| Operation | Execution retry budget |
|---|---|
| Restore a lost pending delivery | Unchanged; same attempt/event |
| Retry an expired running execution | Consumes one retry; next attempt and new event |
| Retry publishing that event during a Redis outage | Unchanged, however many publication retries occur |
| Expired execution with no retries left | Failed state plus durable DLQ publication obligation |

## Timing and load controls

| Setting | Initial choice | Reason |
|---|---|---|
| WORKER_LEASE_SECONDS | 30; range 6–300 | Bounded crash detection; shorter values permit isolated tests |
| Heartbeat interval | One third of the lease, normally 10 seconds | Allows multiple renewal opportunities |
| Local ownership safety margin | One tenth of the smaller of configured duration and reported remaining lease | Stop conservatively; a long lease setting must still permit short tasks |
| Renewal query timeout | At most 2 seconds and remaining local ownership time | Bound dependency stalls |
| Outcome allowance | 5 seconds beyond stored task deadline | Permit timeout/failure outcome persistence; prevent indefinite renewal |
| EXECUTION_RECOVERY_INTERVAL_SECONDS | 5; range 1–300; 0–20% jitter | Bound polling and replica synchronization |
| EXECUTION_RECOVERY_BATCH_SIZE | 32; range 1–256 | Short bounded recovery transactions |
| Recovery pass timeout | 5 seconds | Limit lock/query waiting and shutdown latency |

These are starting settings, not measured production optima. Healthy active work produces approximately active-executions / heartbeat-interval renewal transactions per second. Benchmark the database cost before increasing concurrency. Large expired backlogs require multiple passes; no fixed recovery SLA is established here.

## Limits and rollout

Lease expiry revokes database ownership; it does not prove the old process or its external action stopped. HTTP actions may succeed before the worker crashes or loses its commit. HTTP tasks send a stable Idempotency-Key equal to job_id across execution retries; receivers must actually implement deduplication for that key. Multiple invocations can still happen, and arbitrary shell side effects remain the application's responsibility.

Do not reclaim running work from Redis PEL idle time alone. Execution recovery works from PostgreSQL even if the old stream entry was deleted or acknowledged. General cleanup of old PEL entries/tombstones remains a separate retention task; correctness does not depend on cleanup succeeding.

Upgrade with a coordinated worker rollout: drain/stop old workers, apply 000005, and start updated workers and API. Old workers can write outcomes without lease checks, so mixed old/new execution protocols are unsupported. Existing running rows with NULL lease metadata are **not automatically replayed or given invented expiry times**; inspect their side effects and resolve them manually. Never migrate an active execution into automatic recovery merely because its age is high. Roll back only after stopping the lease-aware processes and resolving active work.

## Validation coverage

- Worker crash after claim eventually creates a retry and outbox event atomically.
- Redis outage during recovery leaves that event unpublished and later deliverable.
- Active heartbeat protects long work; task deadlines cap renewal.
- Expired/replaced workers cannot renew or save outcomes, including after pausing/resuming.
- Renewal/completion/recovery races have one valid transition; failed outbox insert rolls back recovery.
- Concurrent recovery passes select disjoint batches; terminal/unexpired/legacy unleased rows are excluded.
- Retry exhaustion commits failure and a DLQ event without requiring Redis.
- Database renewal failures cancel local work by the conservative ownership deadline.
- Normal shutdown drains with heartbeats; forced cancellation leaves recoverable ownership when no outcome can commit.
- HTTP retry invocations carry the same idempotency key; a counting receiver separates invocations from deduplicated effects.

All four backend modules passed integration tests with the race detector and go vet. The suite includes a row-lock wait that crosses lease expiry without changing the row version: renewal and completion must reject the expired owner after the wait. An additional completion/recovery arbitration test verifies exactly one durable outcome, with no partial retry/outbox transition.

The process experiment kept an HTTP task active for seven seconds with Redis down and a six-second worker lease; database heartbeats preserved its ownership. After SIGKILL, the API committed pending attempt 1 and its unpublished outbox event in 6.81 seconds while Redis was still down. It completed after Redis returned, 9.22 seconds after worker death, using the same API and surviving worker processes. Two HTTP invocations carried the same key and the fixture applied one deduplicated effect. These are local test observations with short settings, not production recovery targets or exactly-once guarantees.

A second experiment used SIGSTOP/SIGCONT: recovery committed the retry while Redis was down, another worker completed it after Redis returned, and the resumed original worker logged execution.lease_lost without changing the completed state. The receiver again recorded two calls and one deduplicated effect.

See [the repeatable procedure](DURABLE-DISPATCH.md#manual-worker-crash-and-redis-outage-experiment). [Durable job retries](JOB-RETRIES.md) now persist execution-attempt history and schedule recovered executions with backoff. General PEL cleanup and production throughput remain separate work. Notification attempt history and crash recovery are covered by [S07](WEBHOOK-DELIVERY.md).

## Support signals

Worker metrics: execution_lease_renewals_total, execution_lease_renewal_failures_total, execution_lease_losses_total. API metric: execution_recoveries_total with bounded pending/failed status labels. execution.lease_renewed is DEBUG; execution.lease_renewal_failed and execution.lease_lost identify ownership uncertainty. execution.recovered is logged only after the recovery statement completes successfully and includes the old worker/token, resulting attempt/status, new event ID, and outbox_committed=true. No per-job metric labels or payload logs are added.
