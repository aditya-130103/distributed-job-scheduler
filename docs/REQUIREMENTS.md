# Requirements and implementation scope

Updated 2026-12-29. This document separates working capabilities from planned guarantees. See [Architecture and job delivery](ARCHITECTURE.md) for the current code path, proposed outbox, and the PostgreSQL-polling alternative.

## Purpose

Build a durable background-job service for Go applications: accept work asynchronously, execute it with controlled concurrency, persist its outcome, and notify the caller. The current repository is a development implementation; the reliability requirements below are not yet complete.

## Current implementation

| Component | Implemented behavior |
|---|---|
| API | Submit/list/read/update/cancel endpoints; writes PostgreSQL, then independently publishes a full job snapshot to Redis |
| Worker | Reads new entries from the Redis workers consumer group; executes noop, HTTP GET, or shell tasks in goroutines; updates PostgreSQL afterward |
| Retry/DLQ | Immediate retry publication; failed jobs go to jobs:dlq after configured retries are exhausted |
| Notifier | Failure-only webhook attempts; limited in-memory retry delays |
| Dashboard | Submission, job views, cancellation, and periodic HTTP polling |
| Deployment | Compose, Kubernetes manifests, KEDA/CPU-HPA examples, Prometheus metrics, and Grafana configuration |

No worker polls PostgreSQL for uncompleted jobs. There is no scheduler-service, execution-claim mechanism, automatic pending-entry recovery, implemented job deadline, or bounded worker pool. Redis consumer groups track pending delivery; the current code does not automatically reclaim it after a crash.

## First milestone: durable publication and safe claims — proposed

- [ ] Commit job creation and an outbox event in one PostgreSQL transaction; return success only after commit.
- [ ] Publish outbox events through a bounded, restartable dispatcher with backoff and safe coordination across replicas.
- [ ] Permit durable acceptance during a Redis outage while reporting degraded dispatch.
- [ ] Carry stable event/job/attempt identifiers and atomically claim the corresponding eligible PostgreSQL job before execution.
- [ ] Make cancellation and edits consistent with claim/state-transition rules.
- [ ] Persist retries and their publication events together; acknowledge deliveries only after the required durable transition succeeds.
- [ ] Test transaction rollback, Redis outage/recovery, dispatcher restart, duplicate publication, stale events, and cancellation races using real PostgreSQL/Redis fixtures.

This milestone does not guarantee completion after a worker dies mid-execution or recovery of messages already confirmed published and subsequently lost by Redis. Those require the recovery mechanisms below. External HTTP/shell effects are not exactly-once.

## Following reliability requirements — not yet implemented

- Worker leases/heartbeats, fenced completion, abandoned-delivery reclamation, and durable-state reconciliation after Redis loss.
- Bounded worker/notifier concurrency, capacity-aware reads, enforced deadlines, and shutdown that drains or leaves recoverable work.
- Durable delayed retries with jitter, explicit retryability rules, attempt history, and controlled manual replay.
- Persisted completion/failure notifications with stable event IDs, signatures, delivery history, and receiver deduplication guidance.
- Persistent data stores, safe stream retention, repeatable migrations, and tested restore procedures.
- Authentication, tenant authorization, submission idempotency, validated task payloads, request limits, and controlled outbound destinations. Shared/public deployments must not expose unrestricted shell execution.
- Server-side pagination, bounded telemetry labels, backlog/recovery metrics, and operational runbooks.

## Application integration target

A caller should be able to submit a named task, receive a job ID, inspect its state/result/attempts, cancel where permitted, and receive a signed terminal event. A Go client and registered-handler API can make these operations reusable outside this repository.

Current example request:

```json
{
  "type": "http_call",
  "payload": {"url": "https://example.com/task"},
  "max_retries": 3,
  "timeout_seconds": 30,
  "callback_url": "https://example.com/job-failed"
}
```

Today the HTTP task is a GET, the timeout value is stored but not enforced, and the callback is used only for exhausted failures. Method/headers/body support, enforced deadlines, and success callbacks must not be inferred from this example.

## Deferred scope

Add delayed execution and cron only after the reliable queue is demonstrated. Priority/fairness, dependency chains, SSE, and a separate scheduler process should follow concrete needs. Durable workflow replay, workflow signals, and a Temporal-style orchestration SDK are outside the initial project scope.

The current plan retains Redis Streams. A PostgreSQL-only queue is a valid alternative if reducing components becomes the goal; adopting it would replace Redis job delivery rather than add an unrelated second consumer path.
