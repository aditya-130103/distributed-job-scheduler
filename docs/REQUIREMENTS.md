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
- [x] Fence stale inspectors and restore worker/notifier consumer groups at runtime; test stream/group loss and healthy backlog.

## Current service contracts

| Component | Behavior |
|---|---|
| API | Submit/list/read/edit/cancel jobs; transactional submission; embedded dispatcher and delivery-recovery loop |
| Worker | Read Redis identifiers, claim current PostgreSQL attempt, execute noop/HTTP GET/shell, commit outcome before acknowledgement |
| Retry/DLQ | Immediate job retries published through outbox; exhausted failures create jobs:dlq events |
| Notifier | Failure-only callbacks with a limited in-memory retry loop; durable notification recovery remains incomplete |
| Dashboard | Submission, job views, cancellation, periodic HTTP polling |
| Deployment | Compose, Kubernetes manifests, KEDA/CPU-HPA examples, Prometheus metrics, Grafana configuration |

Workers do not poll PostgreSQL for unfinished jobs. The dispatcher polls unpublished outbox events; the recovery loop checks published current pending attempts against Redis. Recovery of already-running jobs and lost callbacks remains unimplemented.

## Next reliability requirements

The next accepted implementation is [worker execution leases and crash recovery](WORKER-RECOVERY-DESIGN.md). Every worker remains active; leases are per execution. An expired running execution consumes one retry when budget remains. Recovery must atomically clear old ownership, move to the next pending attempt, and insert its outbox event. If Redis is down, this transaction still commits in PostgreSQL; the existing dispatcher retries publication without consuming additional execution retries. Without retry budget, commit failure and a DLQ event instead. Expired owners must not renew or overwrite outcomes. Legacy running rows without leases require manual investigation. This requirement is documented first; implementation/tests follow in a separate commit.

- Keep PostgreSQL as the authoritative job store and Redis Streams as the execution delivery path. The [architecture comparison](ARCHITECTURE.md) records the tradeoffs; a PostgreSQL-only queue remains a benchmark alternative, not the selected next implementation.
- Benchmark the implemented [delivery-aware reconciliation](REDIS-RECOVERY-DESIGN.md). Old published/pending work is an inspection candidate, not proof of loss. Validate inspection cost, recovery latency, and query plans against realistic backlog.
- Worker leases/heartbeats and fenced running-job recovery; general PEL/history cleanup beyond best-effort abandoned pre-claim cleanup.
- Durable delayed job retries with jitter, explicit retryability policy, attempt history, and controlled manual replay. Publication backoff already exists; job retry backoff is a separate feature.
- Bounded notifier concurrency and persisted completion/failure deliveries with signatures, stable event IDs, and receiver deduplication guidance.
- Persistent data stores, tested restore, safe stream/outbox retention, readiness probes, and live validation of the configured lag-based scaling with bounded consumers.
- Authentication, tenant authorization, submission idempotency, per-type payload validation, and controlled outbound destinations. Public/shared deployments must not expose unrestricted shell execution.
- Server-side pagination, bounded telemetry labels, and recovery runbooks.

## Application integration target

A caller should submit a named task, receive a job ID, inspect state/results/attempts, cancel when permitted, and receive a signed terminal event. A Go client and registered-handler API can make this reusable outside the repository.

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

The HTTP task performs GET and treats non-2xx as failure. Deadlines are enforced; timeout 0 on creation selects the 30-second default. Creation still treats max_retries=0 as the default of three; distinguishing omitted versus explicit zero remains a follow-up API change. Callbacks are only for exhausted failures. Method/headers/body support and success callbacks must not be inferred from this example.

## Deferred scope

Recovery uses stored receipts, a fenced inspection reservation, bounded batches, and group restoration at 0. Initial grace/batch settings are configurable and need measurement. Age-only redelivery remains a documented alternative; automatic running-job recovery and production-scale performance are not established.

Delayed scheduling and cron follow reliable queue recovery. Priorities/fairness, dependencies, SSE, and a scheduler process should follow concrete demand. Workflow replay, signals, and a Temporal-style SDK are outside the initial project scope.

A PostgreSQL-only queue remains a valid alternative if reducing components becomes the objective. It would replace Redis job delivery rather than add an unrelated second consumer path.
