# Requirements and implementation scope

See [architecture](ARCHITECTURE.md) for the implemented flow and [tests/rollout](DURABLE-DISPATCH.md) for validation and upgrading.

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
| Worker | Read Redis identifiers, claim current PostgreSQL attempt, enforce execution policy, execute approved work, commit outcome before acknowledgement |
| Retry/DLQ | Classified failures, durable backoff/jitter and bounded Retry-After through the outbox; permanent/exhausted failures create DLQ and terminal callbacks |
| Notifier | Poll due PostgreSQL notifications; bounded HTTP sends, durable backoff, fenced claim recovery, delivery history, and controlled replay |
| Dashboard | OIDC login, team/application selectors, role-aware submission/cancellation, scoped totals and bounded polling |
| Deployment | Compose named volumes; single-replica PostgreSQL/Redis StatefulSets with PVCs and Redis AOF; KEDA/CPU-HPA examples, Prometheus metrics, Grafana configuration |
| Lifecycle reporting | Separate committed attempt/retry/terminal metrics, returned execution duration, correctly aggregated Grafana queries and explicit dashboard sample/unavailable states; see [metric contracts](LIFECYCLE-METRICS.md) |
| Stream maintenance | Bounded worker cleanup of old terminal entries, consumer-group guards, durable malformed-delivery quarantine and missing-body tracking; see [cleanup design](STREAM-CLEANUP.md) |

Workers receive Redis identifiers and claim/renew specific PostgreSQL executions. The API dispatcher polls unpublished events, delivery inspection checks published pending attempts, and execution recovery retries or fails expired running leases. Legacy running rows without leases and historical callbacks lacking durable delivery records remain outside automatic recovery.

## Next reliability requirements

[Worker execution leases and crash recovery](WORKER-RECOVERY-DESIGN.md) are implemented following the documentation-first design. Every worker remains active; leases are per execution. An expired running execution consumes one retry when budget remains. Recovery atomically clears old ownership, moves to the next pending attempt, and inserts its outbox event. If Redis is down, this transaction still commits in PostgreSQL; the dispatcher retries publication without consuming additional execution retries. Without retry budget, recovery commits failure and a DLQ event. Expired owners cannot renew or overwrite outcomes. Legacy running rows without leases require manual investigation.

- Keep PostgreSQL as the authoritative job store and Redis Streams as the execution delivery path. The [architecture comparison](ARCHITECTURE.md) records the tradeoffs; a PostgreSQL-only queue remains a benchmark alternative, not the selected next implementation.
- Benchmark the implemented [delivery-aware reconciliation](REDIS-RECOVERY-DESIGN.md). Old published/pending work is an inspection candidate, not proof of loss. Validate inspection cost, recovery latency, and query plans against realistic backlog.
- General PEL/history cleanup beyond best-effort abandoned pre-claim cleanup; measure heartbeat/recovery cost and validate Kubernetes worker disruption.
- Controlled manual job replay, explicit zero-retry creation semantics and workload tuning for circuit-breaker thresholds. Durable retry classification/backoff/history are implemented; publication and notification backoff remain independent.
- Per-application destination approvals, per-destination limits, delivery retention, and cancellation-event semantics. Completion/failure delivery, stable IDs, per-application signing/rotation and platform destination authorization are implemented.
- Validate Kubernetes PVC reuse after pod replacement; define backup/restore objectives and automate off-host backups and recurring restore drills. Configured volumes do not provide database HA or protection from losing kind nodes.
- PostgreSQL outbox/history/quarantine retention, application readiness probes, and live validation of the configured lag-based scaling with bounded consumers. Redis stream cleanup is implemented; throughput and protected-backlog growth need measurement.
- Richer per-type payload contracts, admission quotas and workload/network isolation. Submission idempotency is implemented with application-scoped database uniqueness. Shared profiles disable shell and enforce outbound destinations.
- Measure scoped pagination/summary query plans and maintain recovery runbooks.

## Application integration target

### Implemented team and application access

Teams own applications; users may belong to multiple teams as viewers, operators or owners. Go validates OIDC sessions for people and hashed, expiring, revocable application keys for machines. Every job and notification operation is scoped; keys cannot read another application in the same team. Login grants no membership automatically. The dashboard provides login, team/application selection, scoped totals, cursor pagination, and stale-request cancellation. See [design](TEAM-ACCESS-DESIGN.md) and [setup/migration](TEAM-ACCESS.md).

Existing jobs require explicit mapping before migration 000008. API metrics use a private listener on 9090. Human job writes require an operator or owner role, a selected application for submission, and CSRF/Origin validation. The shared execution policy adds shell/outbound restrictions; the Kubernetes profile adds tested namespace and network isolation. Hosted-provider boundary validation remains open.

### Internal platform administration

- [x] Explicit first-administrator bootstrap after verified OIDC login; no automatic first-user privilege.
- [x] Administrator creates a team and its first owner atomically; no implicit access to team job data.
- [x] Team owners manage applications, existing employee memberships, expiring keys and access history through the dashboard.
- [x] Restrict exact-email lookup to owners/admins and provider-verified identities; membership uses stable user IDs.
- [x] Serialize membership changes, prevent last-owner removal and commit management changes with their audit records.
- [x] Return application secrets once, store hashes, support overlapping rotation and immediate subsequent-request revocation.
- [x] Persistent container profile with PostgreSQL-backed Keycloak, no seeded business accounts, and non-root application images.
- [ ] Invitation emails, directory synchronization, management-list pagination beyond bounded initial lists, and platform-admin lifecycle UI.

Migration 000009 adds owner roles, platform administration, key metadata and access audit. Existing teams receive no guessed owner; administrators explicitly assign their first owner. See [onboarding design](PLATFORM-ONBOARDING.md) and [local operation](LOCAL-PLATFORM.md).

### Execution boundary

Implemented and validated: [execution policy](EXECUTION-POLICY.md) denies shell by default, requires operator-approved HTTP/callback origins, validates DNS/IPs at connection time, and enforces rules at admission and execution. Redirects and environment proxies are disabled. Denied queued jobs fail durably without execution retries; forbidden callbacks exhaust without sending. The dashboard reflects the available types and origins. No migration is required; deploy the same settings across API/worker/notifier. Network isolation and sandboxed custom handlers remain follow-ups.

### Destination circuit breakers

Migration 000012 adds shared origin/traffic circuit state and durable deferral metadata. Workers and notifiers check the circuit inside their claim transaction before recording an attempt. Open circuits defer work; jobs rearm the same outbox event, callbacks move their next due time. One leased probe tests recovery, generations fence stale outcomes, and expired waits terminate visibly. PostgreSQL failure authorizes no new send. See [policy, flow and rollout](CIRCUIT-BREAKERS.md).

### Durable execution retries

Migration 000011 adds next_attempt_at and job_attempts. Workers atomically record claims and fenced outcomes; temporary failures schedule the next attempt and its outbox event with the same timestamp. The dispatcher publishes when due and the worker independently guards the due time. Lease recovery shares the PostgreSQL backoff function, records interruption and preserves retries while Redis is unavailable. Permanent failures and exhausted budgets terminate immediately and create any terminal notification. GET /jobs/{id}/attempts exposes the latest 50 authorized records; the dashboard shows history, failure reasons and earliest retry time. See [classification, timing, rollout and tests](JOB-RETRIES.md).

### Submission idempotency

POST /jobs accepts an optional Idempotency-Key. Migration 000010 adds immutable key/request hashes to jobs and a unique application/key index. A matching retry returns the original job's current state with 200; changed content returns 409. New work still atomically commits job and outbox with 201. Replays do not create events, reset state or increment new-submission metrics. Current authorization applies to each request; protection lasts while the job record remains. The dashboard retains a key for unchanged retries within the mounted form. See [contract, flow and rollout](SUBMISSION-IDEMPOTENCY.md).

### Job and notification contract

A caller should submit a named task, receive a job ID, inspect state/results/attempts, cancel when permitted, and receive a signed terminal event. Current completion/failure callbacks are durable and signed with per-application keys; owners configure receivers before activation. A Go client and registered-handler API can make this reusable outside the repository.

Current request body example (the operator must first approve `https://example.com`; send an application Bearer key; human submission also selects team/application):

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

Pending-delivery recovery uses stored receipts, fenced inspection, bounded batches, and group restoration at 0. Running-execution recovery uses persisted leases and atomic retry/DLQ events. Initial settings need workload measurements. Legacy unleased executions, historical callback recovery and production-scale performance remain unresolved. Current terminal notifications are signed; see the callback contract below.

Delayed scheduling and cron follow reliable queue recovery. Priorities/fairness, dependencies, SSE, and a scheduler process should follow concrete demand. Workflow replay, signals, and a Temporal-style SDK are outside the initial project scope.

A PostgreSQL-only queue remains a valid alternative if reducing components becomes the objective. It would replace Redis job delivery rather than add an unrelated second consumer path.

## Authenticated callback delivery

- Every callback is signed with an application-specific HMAC-SHA256 key; unsigned sends are forbidden.
- Team owners stage keys, configure receivers, activate with overlap and revoke through authenticated, audited management routes. Submission API keys cannot manage signing keys.
- New callback-bearing jobs require usable signing configuration. Existing callbacks wait durably without spending attempts when a signing key/root is unavailable; idempotent submission replay remains valid.
- Receivers validate raw bytes, expected application, signature headers and timestamp, then durably deduplicate event IDs. Retry/replay keeps event identity and body while refreshing signature time.
- Secrets are shown once, never included in listings/audit/logs, and derived from versioned infrastructure roots outside PostgreSQL. Configure identical root rings in API/notifier only.
- See [design, wire contract and rotation](CALLBACK-SIGNING.md) and [Go receiver example](../backend/webhooks/README.md). Callback rate limits, retention, cancellation events and delivery-history UI remain separate work.

## Application deployment lifecycle

- Startup succeeds only after configuration, required schema, listeners and processing loops initialize. A port conflict fails startup.
- Liveness checks a responsive process independently of PostgreSQL, Redis and destination availability. It does not replace stalled-work alerts.
- API readiness requires PostgreSQL; worker readiness requires PostgreSQL and Redis; notifier readiness requires PostgreSQL. Checks share a one-second deadline and return no dependency details. The dashboard has a dependency-independent health route.
- SIGTERM marks the service unready and stops new admission. The API drains admitted requests for up to 10 seconds; workers and notifiers preserve active work for up to 20 seconds before cancellation. Unfinished work stays recoverable through durable leases/outbox/retries.
- Compose and Kubernetes grant application containers 40 seconds before SIGKILL. Go services have a 35-second total shutdown ceiling, including resource cleanup. Zero-unavailable rolling updates require surge capacity and compatible migrations.
- External effects remain at least once. Health checks and graceful drain do not replace receiver idempotency, network isolation, scaling measurements or backups.

See [decisions, dependency table, flow and validation](DEPLOYMENT-HEALTH.md) and the [production-readiness acceptance status](PRODUCTION-READINESS.md). Backup automation and new restore drills remain deferred.

## Deployment and operation contract

- Run scheduler workloads in a dedicated restricted namespace. Default-deny network rules permit only required store, identity, ingress, DNS, monitoring and operator-approved receiver paths. A policy-enforcing CNI is required.
- Render local/hosted profiles consistently. Use versioned images and require a successful bounded migration Job before changing application Deployments. Failed migrations stop the rollout.
- Bound connection pools per process and budget maximum replicas, surge and maintenance clients. Hosted PostgreSQL uses verify-full; hosted Redis uses verified TLS. Private CAs are mounted from Secrets.
- Use HTTPS for dashboard and identity entry points, exact OIDC redirects and secure session cookies. Application clients can send scoped Bearer keys through the same HTTPS proxy.
- Expose private metrics for due work, deferred work, execution slots and database pools; detect stale snapshots. Retain searchable lifecycle logs with bounded labels and storage, separate from the product UI.
- Validate that store pod replacement preserves PVC identity and data. This does not establish node/disk-loss recovery or hosted storage HA.
- Compare fixed worker counts and KEDA under reproducible workloads. Reconcile every accepted job and publish measured latency, throughput and resource use before making capacity claims.
- Release checks build and scan application images, scan dependencies and exercise real browser/network/recovery/scaling paths. Version-tag publication reuses the exact tested images.

See [deployment](KUBERNETES.md), [operations](OPERATIONS.md), [scaling](KEDA.md) and [validation](LOAD-VALIDATION.md). These requirements preserve the existing at-least-once execution and independent durable callback contracts.
