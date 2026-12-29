# Requirements and implementation scope

Updated 2026-12-29. See [architecture](ARCHITECTURE.md) for the implemented flow and [tests/rollout](DURABLE-DISPATCH.md) for validation and upgrading.

## Purpose

Build a durable background-job service for Go applications: accept work asynchronously, execute with controlled concurrency, persist outcomes, and notify callers. This is still a development implementation with explicit recovery and security gaps.

## Implemented first milestone

- [x] Commit the job and outbox event together; return success after commit.
- [x] Publish with bounded dispatch batches, jittered backoff, expiring ownership, and multi-replica claim coordination.
- [x] Permit API startup/submission during Redis outages and expose publication/backlog metrics.
- [x] Carry stable event/job/attempt identifiers and claim the matching PostgreSQL attempt atomically before execution.
- [x] Use current database payload/settings; restrict edits and cancellation to eligible states.
- [x] Persist retry/DLQ events with state transitions; acknowledge only after durable outcome handling.
- [x] Bound worker concurrency, enforce HTTP/direct-subprocess deadlines, and drain active jobs for a bounded shutdown interval.
- [x] Add race-enabled PostgreSQL/Redis integration tests and a required-fixture CI target.
- [x] Persist delivery receipts; inspect current pending attempts fairly and repair missing/abandoned deliveries without consuming execution retries.
- [x] Fence stale inspectors and restore worker consumer groups at runtime; test stream/group loss and healthy backlog.
- [x] Claim per-execution leases, renew ownership, reject expired outcomes, and recover interrupted attempts through the outbox during Redis outages.
- [x] Bound execution recovery by retry budget; test crash/pause/resume and send stable HTTP idempotency keys for receiver deduplication.
- [x] Configure named Compose volumes and retained Kubernetes PVCs for both stores, Redis AOF, store startup/readiness checks, and a [backup/cutover/restore runbook](PERSISTENCE.md).
- [x] Validate store recreation and crash/recreation with disposable Compose volumes; restore matching job/outbox records from a PostgreSQL dump. Kubernetes schemas pass; live PVC replacement is still untested.

- [x] Commit completion/failure notification obligations with terminal outcomes; persist bounded callback attempts, retry timing, expired-claim recovery, and stable event IDs.
- [x] Inspect notification status/history and replay exhausted deliveries without rerunning jobs. See [notification design](WEBHOOK-DELIVERY.md).

## Current service contracts

| Component | Behavior |
|---|---|
| API | Submit/list/read/edit/cancel jobs; transactional submission; embedded dispatcher, pending-delivery inspection, and expired-execution recovery |
| Worker | Read Redis identifiers, claim current PostgreSQL attempt, execute noop/HTTP GET/shell, commit outcome before acknowledgement |
| Retry/DLQ | Immediate job retries published through outbox; exhausted failures create jobs:dlq events |
| Notifier | Poll due PostgreSQL notifications; bounded HTTP sends, durable backoff, fenced claim recovery, delivery history, and controlled replay |
| Dashboard | Submission, job views, cancellation, periodic HTTP polling |
| Deployment | Compose named volumes; single-replica PostgreSQL/Redis StatefulSets with PVCs and Redis AOF; KEDA/CPU-HPA examples, Prometheus metrics, Grafana configuration |

Workers receive Redis identifiers and claim/renew specific PostgreSQL executions. The API dispatcher polls unpublished events, delivery inspection checks published pending attempts, and execution recovery retries or fails expired running leases. Legacy running rows without leases and historical callbacks lacking durable delivery records remain outside automatic recovery.

## Next reliability requirements

[Worker execution leases and crash recovery](WORKER-RECOVERY-DESIGN.md) are implemented following the documentation-first design. Every worker remains active; leases are per execution. An expired running execution consumes one retry when budget remains. Recovery atomically clears old ownership, moves to the next pending attempt, and inserts its outbox event. If Redis is down, this transaction still commits in PostgreSQL; the dispatcher retries publication without consuming additional execution retries. Without retry budget, recovery commits failure and a DLQ event. Expired owners cannot renew or overwrite outcomes. Legacy running rows without leases require manual investigation.

- Keep PostgreSQL as the authoritative job store and Redis Streams as the execution delivery path. The [architecture comparison](ARCHITECTURE.md) records the tradeoffs; a PostgreSQL-only queue remains a benchmark alternative, not the selected next implementation.
- Benchmark the implemented [delivery-aware reconciliation](REDIS-RECOVERY-DESIGN.md). Old published/pending work is an inspection candidate, not proof of loss. Validate inspection cost, recovery latency, and query plans against realistic backlog.
- General PEL/history cleanup beyond best-effort abandoned pre-claim cleanup; measure heartbeat/recovery cost and validate Kubernetes worker disruption.
- Durable delayed job retries with jitter, explicit retryability policy, attempt history, and controlled manual replay. Publication backoff already exists; job retry backoff is a separate feature.
- Callback signing/secret management, outbound destination authorization, per-destination limits, delivery retention, and cancellation-event semantics. Completion/failure delivery and stable IDs are implemented.
- Validate Kubernetes PVC reuse after pod replacement; define backup/restore objectives and automate off-host backups and recurring restore drills. Configured volumes do not provide database HA or protection from losing kind nodes.
- Safe stream/outbox retention, application readiness probes, and live validation of the configured lag-based scaling with bounded consumers.
- Authentication, tenant authorization, submission idempotency, per-type payload validation, and controlled outbound destinations. Public/shared deployments must not expose unrestricted shell execution.
- Server-side pagination, bounded telemetry labels, and recovery runbooks.

## Application integration target

### Proposed team access model — not implemented

The [S01 implementation plan](TEAM-ACCESS-DESIGN.md) defines teams as tenants. A team owns multiple applications; users can belong to multiple teams and view all applications' jobs within an authorized team. The dashboard selects a team and optionally an application. Machine API keys remain scoped to one application. Backend membership/ownership checks must cover lists, totals, details, edits, cancellation, and notification inspection/replay. Human write roles and the login/provider integration are proposed in the plan; this repository does not yet enforce them.

### Job and notification contract

A caller should submit a named task, receive a job ID, inspect state/results/attempts, cancel when permitted, and receive a signed terminal event. Current completion/failure callbacks are durable but unsigned. A Go client and registered-handler API can make this reusable outside the repository.

Current request example:

```json
{
  "type": "http_call",
  "payload": {"url": "https://example.com/task"},
  "max_retries": 3,
  "timeout_seconds": 30,
  "callback_url": "https://example.com/job-failed"
}
```

The HTTP task performs GET, sends Idempotency-Key=job_id across retries, and treats non-2xx as failure. The receiver must implement deduplication to avoid repeated effects. Deadlines are enforced; timeout 0 on creation selects the 30-second default. Creation still treats max_retries=0 as the default of three; distinguishing omitted versus explicit zero remains a follow-up API change. Callbacks cover completion and final failure when callback_url is configured. Callback Idempotency-Key is the notification event ID, distinct from the HTTP task job ID. Configurable task method/headers/body support remains pending.

## Deferred scope

Pending-delivery recovery uses stored receipts, fenced inspection, bounded batches, and group restoration at 0. Running-execution recovery uses persisted leases and atomic retry/DLQ events. Initial settings need workload measurements. Legacy unleased executions, historical callback recovery, signed notifications, and production-scale performance remain unresolved.

Delayed scheduling and cron follow reliable queue recovery. Priorities/fairness, dependencies, SSE, and a scheduler process should follow concrete demand. Workflow replay, signals, and a Temporal-style SDK are outside the initial project scope.

A PostgreSQL-only queue remains a valid alternative if reducing components becomes the objective. It would replace Redis job delivery rather than add an unrelated second consumer path.
