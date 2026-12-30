# Redis delivery recovery: design and reasoning

**Implemented with migration 000004 and real PostgreSQL/Redis integration tests.** This recovers delivery **before an execution is claimed**. Running work uses the separate [execution-lease protocol](WORKER-RECOVERY-DESIGN.md); new callbacks use the separate [durable notification protocol](WEBHOOK-DELIVERY.md). See [architecture](ARCHITECTURE.md) and [validation/rollout](DURABLE-DISPATCH.md).

## 1. Why the outbox needs delivery recovery

Once Redis acknowledges XADD and PostgreSQL records published_at, the normal dispatcher stops selecting the event. Redis can subsequently lose the message while its job remains pending. The outbox obligation survives, but needs to be made publishable again.

```mermaid
sequenceDiagram
    participant P as PostgreSQL
    participant D as Dispatcher
    participant R as Redis
    participant I as Recovery loop
    participant W as Worker
    Note over P: J1 pending; E1 unpublished
    D->>R: XADD E1 / J1 / attempt 0
    R-->>D: Receipt M1
    D->>P: Store published_at and M1
    Note over R: Data loss removes M1
    I->>P: Reserve due inspection of E1
    P-->>I: Publication snapshot; transaction ends
    I->>R: Inspect M1 and worker group
    R-->>I: Entry missing
    I->>P: Lock J1; recheck pending attempt and publication
    I->>P: Make E1 unpublished; COMMIT
    D->>R: XADD same E1 / J1 / attempt 0
    R-->>D: Receipt M2
    D->>P: Confirm M2
    R->>W: Deliver identifier
    W->>P: Atomic pending-to-running claim
```

A restart is not automatically data loss. Retained streams/groups can continue delivering unread work. A connection timeout, missing message, missing group, and worker death during execution require different responses.

## 2. Why published plus pending does not prove loss

With four busy worker slots and 10,000 queued messages, most jobs will be published and pending. Replaying all of them increases queue traffic without adding execution capacity. **Age selects inspection candidates; delivery evidence determines repair.**

| Durable state and Redis observation | Meaning | Implemented action |
|---|---|---|
| Outbox unpublished | Publication outstanding | Existing dispatcher handles it |
| Recently published | Normal latency plausible | Wait for grace |
| Matching entry, no pending-entry-list (PEL) entry, group cursor before ID | Healthy unread backlog | Leave queued; schedule later inspection |
| Matching PEL entry idle below grace | Recently assigned; worker may be about to claim | Wait |
| Matching PEL entry idle beyond grace; database still pending | Possibly abandoned before claim | Guarded outbox redelivery; best-effort old PEL cleanup |
| Known entry missing | Last confirmed delivery unavailable | Guarded redelivery |
| Known ID has different event/job/attempt/schema | ID reuse or invalid entry | Guarded redelivery |
| Matching entry passed by group but absent from PEL; database still pending | Untracked/acknowledged delivery | Guarded redelivery |
| Redis read fails, times out, or group disappears during reads | Unknown | Keep publication confirmed; back off |
| Older publication has no stored receipt | Legacy metadata, not proven loss | Guarded bootstrap replay to establish a receipt |
| Running, terminal, cancelled, owned, or different execution generation | Ineligible | Exclude and recheck before repair |

PostgreSQL pending means execution has not been claimed. Redis pending means a delivery was assigned and has not been acknowledged.

## 3. Alternatives and the decision

| Approach | Benefit | Cost or limitation | Decision |
|---|---|---|---|
| Redis persistence alone | Reduces loss and restart disruption | Cannot repair every lost delivery or abandoned execution | Still needed operationally |
| Replay all old pending attempts | Simpler, reuses outbox | Duplicates healthy backlog; cooldown only bounds amplification | Documented alternative |
| Inspect known delivery, then repair | Avoids replaying known healthy work | Metadata, Redis reads, scheduling writes, cross-system races | Implemented choice |
| Workers poll PostgreSQL directly | Removes cross-store delivery recovery | Changes architecture and moves discovery to PostgreSQL | Valid benchmark alternative |

Inspection is not automatically cheaper. Measure its database/Redis cost against duplicate traffic avoided. Redis does not remove durable claims or outcome writes.

## 4. Metadata, fairness, and ownership

Migration [000004](../backend/db/migrations/000004_add_delivery_inspection.up.sql) adds three outbox columns and an index of pending, unowned jobs. No additional table is needed.

| Field | Purpose |
|---|---|
| redis_message_id | Latest confirmed receipt for exact lookup; NULL for older publications |
| next_check_at | Fair next inspection schedule and reservation expiry |
| inspection_token | Fences an inspector after its reservation is replaced |
| publish_attempts, already present | Publication version; increments on each dispatcher claim |
| published_at, already present | Grace timestamp and part of the checked publication snapshot |
| Event/job/attempt identifiers | Stable across delivery repair |

New confirmations store the receipt, clear any inspection token, and schedule the first check after grace. The pending-jobs partial index and existing unique job/attempt/topic index support joining current pending attempts without deliberately scanning completed history.

### Reserve a batch, then commit

A separate API goroutine joins pending, unowned jobs to their published jobs-topic event for the same retry_count. Only old-enough, due publications without an active publication claim qualify.

A CTE selects a bounded batch ordered by next_check_at and event ID using FOR UPDATE OF j,o SKIP LOCKED. The same statement assigns tokens and advances next_check_at by 30 seconds. **It commits before Redis I/O.** Concurrent replicas reserve disjoint available rows; crashed reservations eventually expire.

Healthy inspections move their next-check time forward so the oldest healthy jobs do not repeatedly monopolize the scan. The batch bounds returned rows and Redis commands, not total PostgreSQL scan/sort cost. Query plans, pending-backlog size, and lock/CPU cost still need load testing.

### Inspect without database locks

1. Ensure jobs/workers exists with XGROUP CREATE ... 0 MKSTREAM; BUSYGROUP is success.
2. Read XINFO GROUPS once, before per-entry checks, for a conservative cursor.
3. Pipeline exact XRANGE and XPENDING lookups for each receipt. Validate identity/schema and compare stream IDs numerically by milliseconds and sequence.
4. Classify using the table above. A failed Redis command makes the batch unknown, never proof of loss.

Pipelining reduces round trips, but does not make observations atomic. Group recreation or worker activity can race with inspection. A stale cursor can defer a decision until another pass; a false positive can produce duplicates. PostgreSQL claims remain the execution authority.

### Recheck and repair

```mermaid
flowchart TD
    A[Reserve due pending attempt] --> B[Inspect Redis without DB locks]
    B --> C{Observation}
    C -- Unknown or healthy --> D[Keep confirmed; schedule later]
    C -- Repair candidate --> E[Begin short PostgreSQL transaction]
    E --> F[Lock job; check pending, unowned, same attempt]
    F --> G{Same publication and inspection ownership?}
    G -- No --> H[Skip stale observation]
    G -- Yes --> I[Existing event becomes unpublished and due; commit]
    I --> J[Existing dispatcher publishes]
    J --> K[Normal worker claim authorizes execution]
```

The job lock serializes repair with claims and cancellation. The outbox update checks event/job/attempt/topic, publication version, receipt, timestamp, inspection token, and absence of an active publisher. It clears publication and ownership for the dispatcher. **The reconciler never calls XADD.**

Finishing a normal inspection also compares its token and publication snapshot before changing next_check_at. A stale inspector cannot clear a newer reservation or reschedule a newer publication. If a pass expires, unfinished reservations age out after 30 seconds.

| Operation | Changes retry_count / consumes execution retries? |
|---|---|
| Retry Redis publication | No |
| Restore delivery before execution | No |
| Retry a committed execution failure | Yes |
| Recover expired running execution | Yes, when budget permits; separate execution-lease protocol |

## 5. Abandoned deliveries and group restoration

For an abandoned delivery still pending in PostgreSQL, commit the repair first. Then a small Lua script atomically verifies the old entry's identity and current PEL idle time before XACK. This reuses the outbox instead of adding a second execution path through XAUTOCLAIM. Cleanup failure cannot undo the committed replacement obligation.

Cleanup here is best effort: a crash after repair but before ACK can leave old tracking. The separate [worker maintenance loop](STREAM-CLEANUP.md) handles old terminal remnants and malformed deliveries. It records missing-body observations before atomically confirming absence and acknowledging stale tracking. Job/outbox history remains intact for reconciliation; this inspector still does not acknowledge missing bodies itself.

Workers handle NOGROUP at runtime and retry reads with a one-second delay. Groups are recreated at **0**, since starting at the latest ID could skip retained work. This can replay history; worker terminal/attempt guards prevent rerunning ineligible executions, but replay still costs reads and database checks.

The S07 notifier now polls PostgreSQL delivery records and does not consume jobs:dlq. Historical callbacks lacking those records are not automatically imported. Redis loss does not erase newly committed notification obligations.

An older published row with a NULL receipt gets a bootstrap replay after grace and a successful Redis check. The next confirmed publication establishes a receipt, ending blind bootstrap replay. Older duplicates may remain; normal worker claims handle them. Pending jobs with no matching outbox event are not backfilled by this mechanism.

Running jobs are excluded from delivery inspection regardless of Redis idle time. They use persisted leases, heartbeats, and the separate execution reaper. Execution tokens fence database outcomes; they cannot undo an HTTP action already performed.

## 6. Load controls and observability

| Setting | Initial default | Range / reason |
|---|---|---|
| RECONCILE_AFTER_SECONDS | 60 seconds | 5–86400; publication grace, PEL idle threshold, normal recheck delay |
| RECONCILE_INTERVAL_SECONDS | 10 seconds | 1–300; delay after a pass, plus 0–20% jitter |
| RECONCILE_BATCH_SIZE | 64 | 1–256; candidates per pass |
| Inspection reservation | 30 seconds | Constant; interrupted reservations become eligible again |
| Whole-pass deadline | 10 seconds | Constant; bounds selection, inspection, repairs, and cleanup |

These are initial settings, not measured production optima. Large backlog/loss requires multiple passes; do not promise recovery within one polling interval. Healthy waiting work also has an ongoing inspection cost.

API /metrics exposes delivery_inspections_total by bounded outcome and delivery_repairs_total by bounded reason. Outcomes include unread, assigned, missing, abandoned, untracked, identity_mismatch, legacy_receipt, unknown, and stale. A rejected repair adds stale as well as its Redis observation; the sum is not unique jobs.

delivery.rearmed logs job/event/attempt/publication version/receipt/reason. Healthy per-event inspection logs are DEBUG. delivery.inspection_degraded reports errors; delivery.old_ack_failed reports cleanup failure after committed repair. Existing outbox logs show republication. No payload is logged. See [support logging](SUPPORT-LOGGING.md).

Pending-age/recovery-latency dashboards, repeated-redelivery alerts, load benchmarks, hosted persistence/restore testing, and PostgreSQL history retention remain operational work. Existing unpublished-outbox gauges do not show all waiting jobs.

## 7. Validation and limits

| Automated scenario | Verified behavior |
|---|---|
| Entry or whole stream lost after confirmation | Same event/attempt rearmed, new receipt stored, delivery readable |
| Healthy backlog larger than a batch | Healthy entries stay confirmed; later missing entry is reached |
| Recently assigned versus abandoned | Recent assignment retained; abandoned work rearmed and old tracking acknowledged |
| Passed/acknowledged entry, job still pending | Guarded redelivery |
| Redis unavailable | Unknown; no repair; later inspection |
| Running/terminal/cancelled/owned/wrong generation | Excluded |
| Claim/cancellation/new attempt/publication/token after inspection | Stale repair rejected |
| Concurrent inspectors / expired reservation | Disjoint bounded batches; old owner fenced |
| Legacy receipt / reused Redis ID | Explicit bootstrap / identity-mismatch handling |
| Group-only loss, retained entries | Restored from 0 without skipping eligible work |
| Worker loop experiences stream/group deletion | Same consumer process resumes; notifier recovery is tested separately against PostgreSQL |
| Migration up/down and prior outbox/duplicate tests | Compatibility and existing guards preserved |

See the [manual Redis data-loss experiment](DURABLE-DISPATCH.md#manual-redis-data-loss-experiment) for the process-level check. These delivery tests establish specific failure/concurrency behavior, not heavy-load throughput, Kubernetes failover, safe trimming, callback durability, or exactly-once effects. Running-execution tests are documented in the [worker recovery guide](WORKER-RECOVERY-DESIGN.md).

## Interview explanation

"The outbox covers publication failures, but Redis can lose a confirmed message. I persist its receipt and inspect current pending attempts in bounded, fairly scheduled batches. Healthy backlog stays queued. A lost or abandoned delivery is rechecked against the job and publication under short database locks, then the same outbox event becomes publishable without consuming an execution retry. Worker claims are still required because the stores cannot be checked atomically. I tested stream/group loss, backlog, stale inspectors, and claim/cancellation races. Already-running executions use a separate lease protocol."
