# Distributed Job Scheduler

> Start with the [local platform guide](docs/LOCAL-PLATFORM.md): persistent services, real OIDC login, administrator-created teams, and owner-managed applications and keys. Existing installations must follow the [migration guide](docs/TEAM-ACCESS.md). Job endpoints require a session or application key.

A distributed job scheduler built with Go, PostgreSQL and Redis Streams. It provides durable dispatch and recovery, approved HTTP jobs, independent signed callbacks, team access, a dashboard, and Kubernetes deployment with KEDA, Prometheus and retained logs.

---

## Product tour

These screenshots come from the Kubernetes demo using real OIDC login and persisted job records. The sample scope contains 91 reconciled jobs: 89 completed and two deliberate failures used to demonstrate classification and retries.

### Operate jobs

The dashboard keeps the current scope, durable state, running work and recent outcomes visible without turning the page into a monitoring wall.

![Operations dashboard showing job totals, status overview and recent outcomes](demo/dashboard.png)

The jobs page adds status filters, bounded page sizes and application context.

![Filterable jobs inventory](demo/jobs-list.png)

A job detail shows its persisted payload, timing, outcome and attempt history. The failure example below records four attempts and exposes why the retry budget was exhausted.

| Completed execution | Exhausted retry history |
| --- | --- |
| ![Completed job and persisted execution result](demo/completed-job.png) | ![Failed HTTP job with four recorded attempts](demo/failed-job.png) |

Submission exposes only the job types and destinations allowed by platform policy. The form keeps ownership, retry budget, timeout and callback configuration explicit.

![Submit a policy-approved job](demo/submit-jobs.png)

### Onboard teams and applications

People authenticate through OIDC; login alone grants no job access. A platform administrator creates a team and assigns its first owner. Team owners then register applications, add members, issue credentials and review administrative history.

| Scheduler sign-in | Identity-provider handoff |
| --- | --- |
| ![Scheduler sign-in explains the identity flow](demo/sign-in.png) | ![OIDC identity-provider login](demo/login.png) |

![Create teams and assign accountable owners](demo/platform-teams.png)

| Application management | Human-readable access history |
| --- | --- |
| ![Register and manage team applications](demo/team-applications.png) | ![Audited team and application changes](demo/access-history.png) |

No demo username, password, team or application key is committed. Follow the local platform guide below to create identities through the same onboarding flow.

---

## Quick Start (Local Platform)

Install Docker with Compose v2 (or a compatible container engine). Go 1.27.5 and Node.js 22+ are needed only for development outside the built containers.

```sh
git clone https://github.com/aditya-130103/distributed-job-scheduler.git
cd distributed-job-scheduler
make platform-init
make platform-up
```

Open <http://localhost:3100>. Follow the [first-installation steps](docs/LOCAL-PLATFORM.md#first-installation-establish-the-administrator) to create your identity in Keycloak, sign in, and explicitly bootstrap the first scheduler administrator. Then use **Platform → Create team → Team Settings → Applications** to establish the first usable job scope. No employee accounts, teams, application keys or reusable demo passwords are seeded.

| Service | Address |
|---|---|
| Dashboard | <http://localhost:3100> |
| Application API | <http://localhost:3101> |
| Identity administration | <http://localhost:18083> |

The administrator creates teams in **Platform**. Owners register applications, add existing employees, issue expiring keys, and review access history in **Team Settings**. Employees sign in once before an owner can find their verified email.

```sh
make platform-logs   # follow service logs
make platform-down   # stop while preserving data
make platform-up     # rebuild/start with the same named volumes
```

PostgreSQL, Redis AOF and Keycloak's PostgreSQL data persist across restarts. Infrastructure secrets live in ignored .local/platform.env. This Compose profile uses loopback HTTP; the [Kubernetes guide](docs/KUBERNETES.md) provides HTTPS and enforced network isolation.

Generate a key in Team Settings, store it securely as SCHEDULER_API_KEY, then submit:

```sh
curl -H "Authorization: Bearer $SCHEDULER_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"type":"noop"}' http://localhost:3101/jobs
```

The original make up / make frontend developer setup remains available for separately configured identity providers. See [team access](docs/TEAM-ACCESS.md) and [storage cutover](docs/PERSISTENCE.md) before upgrading existing data.

---

## Architecture

### Design reading guide

| Read | Purpose |
|---|---|
| [Documentation map](docs/README.md) | Current entry points, detailed design contracts and validation boundaries |
| [Architecture and decisions](docs/ARCHITECTURE.md) | Why PostgreSQL plus Redis, atomic two-table submission, dispatcher/worker responsibilities, batch tradeoffs, and implemented limits |
| [Redis recovery design](docs/REDIS-RECOVERY-DESIGN.md) | Implemented delivery inspection/repair, backlog handling, metadata, races, alternatives, and test evidence |
| [Worker recovery design](docs/WORKER-RECOVERY-DESIGN.md) | Execution leases, heartbeats, retry/outbox transactions during Redis outages, stale-worker fencing, and validation |
| [Durable notifications](docs/WEBHOOK-DELIVERY.md) | Completion/failure callbacks, persisted retries, notifier crash recovery, inspection and replay |
| [Team access and authentication plan](docs/TEAM-ACCESS-DESIGN.md) | Implemented ownership, OIDC login, application keys, scoped dashboard, and staged rollout; [operations guide](docs/TEAM-ACCESS.md) |
| [Destination circuit breakers](docs/CIRCUIT-BREAKERS.md) | Shared job/callback circuits, durable deferral, fenced probes and rollout |
| [Lifecycle metrics](docs/LIFECYCLE-METRICS.md) | Attempt versus terminal outcomes, execution timing and dashboard meaning |
| [Stream cleanup](docs/STREAM-CLEANUP.md) | Bounded Redis retention, consumer-group protection and durable malformed-delivery quarantine |
| [Durable job retries](docs/JOB-RETRIES.md) | Failure classification, backoff/jitter, due-time guards, attempt history and coordinated rollout |
| [Submission idempotency](docs/SUBMISSION-IDEMPOTENCY.md) | Application-scoped keys, concurrent submissions, replay/conflict rules, migration and client usage |
| [Execution policy](docs/EXECUTION-POLICY.md) | Default shell denial, approved HTTP/callback destinations, checked DNS/IP connections, configuration and failure behavior |
| [Platform onboarding](docs/PLATFORM-ONBOARDING.md) | Why administrators create teams, owner permissions, identity lookup, atomic audit and key rotation; [local walkthrough](docs/LOCAL-PLATFORM.md) |
| [Persistent storage and recovery](docs/PERSISTENCE.md) | Volume choices, Redis AOF, existing-install cutover, backup/restore, and durability limits |
| [Application health and shutdown](docs/DEPLOYMENT-HEALTH.md) | Probe dependencies, drain sequence, termination budgets and deployment validation |
| [Validation and rollout](docs/DURABLE-DISPATCH.md) | Existing tests, runtime settings, deployment steps, and operational limitations |
| [Requirements](docs/REQUIREMENTS.md) and [TODO](TODO.md) | What is delivered and what is still planned |

Delivery recovery handles current pending attempts with matching outbox events. Execution leases recover interrupted running attempts within their retry budget. Discuss behavioral changes and validation before implementation, and keep docs aligned with tested behavior.

```mermaid
flowchart LR
    App[Application or dashboard] --> API
    API -->|Transaction: job plus event| PG[PostgreSQL]
    PG --> Dispatcher[Outbox dispatcher inside API]
    Dispatcher --> Redis[Redis Streams]
    Redis --> Worker[Bounded workers]
    Worker -->|Claim and commit outcome| PG
    PG -->|Claim due notifications| Notifier[Bounded webhook sender]
    Notifier --> Application[Application callback]
    Notifier -->|Persist delivery outcome| PG
    PG --> Recovery[Delivery inspection inside API]
    Recovery -->|Inspect receipt| Redis
    Recovery -->|Guarded outbox repair| PG
```

### Current data flow

1. POST /jobs commits the job and an outbox event together, then returns 201. Redis need not be available for submission or API startup.
2. The embedded dispatcher claims due events in bounded batches, publishes them to Redis, and records confirmation. Failed publications retry with backoff; expired dispatcher claims can be replayed after restart.
3. A free worker slot reads a Redis message and atomically claims the matching pending attempt in PostgreSQL. The worker executes the current database payload, not an old stream snapshot.
4. Success, retry, or exhausted failure is recorded in a database transaction. Retry/failure publication events commit with that transition. The delivery is acknowledged only after durable outcome handling.
5. Terminal completion/failure also commits a webhook delivery when a callback URL is configured. The notifier claims due PostgreSQL deliveries, sends bounded HTTP requests, and persists success, retry timing, or visible exhaustion. Notification retries never rerun jobs; jobs:dlq remains failure history.
6. KEDA configuration targets unread consumer-group lag, which is compatible with workers fetching only when execution slots are free.
7. The recovery loop inspects older current pending attempts using stored Redis receipts. It leaves healthy backlog queued and rearms missing/abandoned deliveries after rechecking durable state. Running consumers restore missing groups at 0.
8. Workers renew per-execution PostgreSQL leases. A separate API loop recovers expired running executions by committing the next pending attempt and outbox event, or a terminal failure/DLQ event when retries are exhausted. Redis publication failures do not consume execution retries.

The outbox preserves publication obligations for new work, execution retries, and recovered worker leases while PostgreSQL remains intact. External effects are not exactly-once; HTTP receivers must honor the stable Idempotency-Key to deduplicate retries. Callbacks use their own stable event ID for receiver deduplication. Legacy running rows without leases and historical callbacks without delivery records require manual handling. Dispatch, delivery inspection, and execution recovery have separate timing controls.

See [architecture](docs/ARCHITECTURE.md), [validation and upgrade instructions](docs/DURABLE-DISPATCH.md), and [remaining work](TODO.md). Drain/stop older workers and apply migrations through 000014 using the [staged ownership procedure](docs/TEAM-ACCESS.md#existing-installation-staged-migration) before starting updated API/workers/notifiers. Stop old Redis notifiers before switching to durable delivery; see the [notification upgrade procedure](docs/WEBHOOK-DELIVERY.md#upgrade-and-rollback).

### Services

| Service | Language | Port | Role |
|---|---|---|---|
| api-service | Go | 3001 | REST API, job ingestion |
| worker-service | Go | — | Job execution, retry logic |
| notifier-service | Go | — | PostgreSQL notification claims, webhook delivery and retry recovery |
| frontend | Next.js | 3000 | Dashboard UI |
| postgres | PostgreSQL 16 | 5432 | Job state store |
| redis | Redis 7 | 6379 | Job queue (Redis Streams) |

---

## Job Types

| Type | Payload | Behaviour |
|---|---|---|
| `noop` | `{}` | Completes immediately, no-op |
| `http_call` | `{"url": "https://..."}` | GET to an approved origin; validates destination IPs, refuses redirects |
| `shell` | `{"command": "echo hi"}` | Disabled by default; trusted installations may explicitly enable `sh -c` (not sandboxed) |

The default destination list is empty: only no-op jobs without callbacks are available until an operator approves a receiver. See [configuration and rollout](docs/EXECUTION-POLICY.md). Policy violations fail permanently without job retries; blocked callbacks become exhausted.

**Default values** when omitted or zero on creation: `max_retries=3`, `timeout_seconds=30`. Deadlines are enforced with a maximum of 3600 seconds. `WORKER_CONCURRENCY` defaults to 8 execution slots per worker.

**Retry logic:** retryable failures with budget remaining atomically commit attempt history, a future retry time and a `jobs` outbox event. Backoff with jitter starts at 1–2 seconds and caps its exponential ceiling at 60 seconds; bounded Retry-After values can extend the delay. Permanent failures or exhausted budgets commit `failed`, DLQ history and any terminal callback. Waiting retries occupy no worker slots. [Destination circuits](docs/CIRCUIT-BREAKERS.md) defer calls to unhealthy origins without consuming attempts; job and callback circuits are separate. See [policy and flow](docs/JOB-RETRIES.md). Worker shutdown stops fetching and allows 20 seconds for active work to drain.

---

## Kubernetes deployment

Use the [deployment guide](docs/KUBERNETES.md) for local/hosted profiles, isolation, HTTPS/OIDC, connection budgets and migration-first releases. Reuse an existing healthy cluster when possible; kindnet replacement is restricted to an explicitly selected empty cluster.

```bash
python3 dev/k8s.py bootstrap
python3 dev/k8s.py build --tag demo-1
python3 dev/k8s.py deploy --tag demo-1
python3 dev/k8s.py addons
```

The local dashboard is <https://dashboard.scheduler.127.0.0.1.sslip.io:8443>. Its local CA requires explicit trust. Deployment creates infrastructure credentials but no business users or teams. Applications use the same HTTPS origin with /api/jobs and a scoped Bearer key.

See [production readiness](docs/PRODUCTION-READINESS.md), [private monitoring and logs](docs/OPERATIONS.md) and [load validation](docs/LOAD-VALIDATION.md). PVCs preserve runtime data across pod replacement; backups and node-loss recovery remain deferred.

---

## API Reference

Local Kubernetes base URL: `https://dashboard.scheduler.127.0.0.1.sslip.io:8443/api`. Direct API development uses its configured local port. Requests below require a scoped application Bearer key or a dashboard session.

### Create a job

This HTTP/callback example requires both origins to be explicitly approved by an operator. Without approvals, submit `{"type":"noop"}`. All job endpoints require authentication.

```http
POST /jobs
Content-Type: application/json
```

```json
{
  "type": "http_call",
  "payload": { "url": "https://httpbin.org/get" },
  "max_retries": 3,
  "timeout_seconds": 30,
  "callback_url": "https://example.com/webhook"
}
```

Response `201`:

```json
{
  "id": "550e8400-e29b-41d4-a716-446655440000",
  "type": "http_call",
  "status": "pending",
  ...
}
```

### Retry a submission safely

Send a stable `Idempotency-Key` header for one intended submission. The first request creates a job with 201. Repeating the same application/key/request returns 200 with the original job's current status and `Idempotency-Replayed: true`. Different content under the same key returns 409. Without a key, requests create independent jobs.

Keys are scoped to applications, survive API restarts and API-key rotation, and remain protected while the job record exists. The dashboard reuses a key after an uncertain response while the form remains open; application clients should persist operation keys across their own restarts. Apply migration 000010 before updating APIs. See [design and examples](docs/SUBMISSION-IDEMPOTENCY.md).

### List all jobs

```http
GET /jobs
```

### Get a single job

```http
GET /jobs/{id}
```

### Inspect execution attempts

`GET /jobs/{id}/attempts` returns the latest 50 execution attempts and `has_more`. Job responses include `next_attempt_at`, `deferred_reason` and `circuit_wait_started_at`; circuit waiting is distinct from an execution retry. History uses the same team/application authorization as the job and records only executions observed after migration 000011.

### Cancel a job

Only `pending` jobs can be cancelled.

```http
POST /jobs/{id}/cancel
```

### Update a job

```http
PUT /jobs/{id}
Content-Type: application/json
```

Editable fields are `payload`, `max_retries`, `timeout_seconds`, and `callback_url`. Updates are accepted only while the job is pending before its first execution (`retry_count=0`); running, retried, and terminal jobs return `409 Conflict`. Status and retry count cannot be edited directly.

---

## Inspect or replay a notification

Callbacks are sent on completion and final failure when callback_url is configured. Notification status is separate from job status:

```bash
curl -H "Authorization: Bearer $SCHEDULER_API_KEY" http://localhost:3001/jobs/JOB_UUID/notification
curl -H "Authorization: Bearer $SCHEDULER_API_KEY" -X POST http://localhost:3001/jobs/JOB_UUID/notification/replay
```

Replay returns 202 only for exhausted deliveries; active or delivered records return 409. No notification record returns 404. Replay preserves the event ID and attempt history and never reruns the job. See [retry policy, receiver deduplication, and upgrade steps](docs/WEBHOOK-DELIVERY.md).

## Database Schema

The schema below shows the original job record for orientation, not the complete
current schema. Migrations 000003–000014 add durable dispatch/recovery, ownership,
idempotency, retry history, circuits, quarantine and callback signing. See
[architecture](docs/ARCHITECTURE.md) and the SQL files under
`backend/db/migrations/` for authoritative columns and constraints.

```sql
CREATE TABLE jobs (
    id              UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    type            VARCHAR(50)  NOT NULL,
    status          VARCHAR(20)  NOT NULL DEFAULT 'pending',
    payload         JSONB        NOT NULL DEFAULT '{}',
    max_retries     INT          NOT NULL DEFAULT 3,
    retry_count     INT          NOT NULL DEFAULT 0,
    timeout_seconds INT          NOT NULL DEFAULT 30,
    callback_url    TEXT,
    error_message   TEXT,                          -- latest failed attempt; cleared on success
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
```

Migrations are in `backend/db/migrations/` and run via the `db-migration` Kubernetes Job using [golang-migrate](https://github.com/golang-migrate/migrate).

---

## Observability

### Prometheus metrics

For correlated lifecycle logs and support triage, see [support logging](docs/SUPPORT-LOGGING.md). Recovery test procedures are in [validation and rollout](docs/DURABLE-DISPATCH.md).

Each Go service exposes metrics internally: API on 9090, worker/notifier on 9091. The public API listener does not expose /metrics.

| Metric | Service | Description |
|---|---|---|
| `jobs_submitted_total` | api-service | Counter by job type |
| `outbox_publications_total` | api-service | Successful Redis publications, including duplicates |
| `outbox_publication_failures_total` | api-service | Failed or uncertain publication attempts |
| `outbox_pending_events` | api-service | Shared database backlog awaiting publication |
| `outbox_oldest_pending_seconds` | api-service | Age of oldest unpublished event |
| `delivery_inspections_total` | api-service | Bounded inspection outcomes, including unknown and stale observations |
| `delivery_repairs_total` | api-service | Committed same-attempt redelivery repairs by reason |
| `execution_recoveries_total` | api-service | Expired executions recovered to pending or failed |
| `execution_lease_renewals_total` | worker-service | Confirmed execution lease renewals |
| `execution_lease_renewal_failures_total` | worker-service | Failed or uncertain renewals |
| `execution_lease_losses_total` | worker-service | Local executions cancelled after ownership loss/uncertainty |
| `job_attempt_outcomes_total` | worker-service / api-service | Committed completed, failed or interrupted attempts by job type |
| `job_retries_scheduled_total` | worker-service / api-service | Committed execution retries by job type |
| `job_outcomes_total` | worker-service / api-service | Committed terminal completed, failed or cancelled jobs by type |
| `job_execution_duration_seconds` | worker-service | Returned executor-call duration, excluding database and queue operations |
| `stream_maintenance_events_total` | worker-service | Quarantine, acknowledgement, deletion, skip and error outcomes by stream |
| `http_request_duration_seconds` | api-service | Histogram by method/path/status |

The local addon stack installs private Prometheus scraping, alert rules, Loki and Fluent Bit. See [operations](docs/OPERATIONS.md) for due backlog/age, worker/notifier slots, pool metrics, retained-log queries and operator access. The ServiceMonitor examples in `k8s/prometheus/` support installations that already use Prometheus Operator.

Outbox backlog gauges report the same database state from every API replica; aggregate them with `max` rather than `sum`.
Their count and age include intentionally scheduled waits, so they do not measure ready-work delay. Lifecycle counters are best-effort observations after confirmed commit; PostgreSQL remains authoritative for exact reconciliation. See [metric contracts and rollout](docs/LIFECYCLE-METRICS.md).

### Grafana dashboard

An optional Grafana dashboard is available in `k8s/config/grafana-dashboard-configmap.yaml`. Install it into your existing Grafana setup and connect Prometheus. The local addon command does not install Grafana.

Useful queries to try in Prometheus:

```promql
# Jobs submitted per second, summed across replicas
sum by (job_type) (rate(jobs_submitted_total[5m]))

# Failure share of observed completed/failed outcomes (not a submission cohort)
sum by (job_type) (rate(job_outcomes_total{status="failed"}[5m]))
  / sum by (job_type) (rate(job_outcomes_total{status=~"completed|failed"}[5m]))

# 95th percentile API latency per route across replicas and response statuses
histogram_quantile(0.95, sum by (le, method, path) (rate(http_request_duration_seconds_bucket[5m])))
```

---

## Autoscaling and releases

KEDA scales bounded workers from Redis consumer-group unread lag. One HPA owns the worker Deployment; the CPU HPA is an alternative example. See [scaling decisions](docs/KEDA.md) and [experiments](docs/LOAD-VALIDATION.md).

Build each changed release with a new image tag, then run dev/k8s.py deploy using that tag/profile. Migration must succeed before application rollout. Read [deployment operations](docs/KUBERNETES.md) before upgrades or runtime restarts.

## Backend checks

`make test` runs race tests and vet across the Go modules. `make integration` requires disposable PostgreSQL and Redis fixtures and fails if they are unavailable. See [fixture setup and covered failure scenarios](docs/DURABLE-DISPATCH.md). GitHub Actions runs the integration target on pushes and pull requests.

## Project structure

| Directory | Purpose |
| --- | --- |
| backend/api-service | Authenticated API, outbox dispatch, delivery/execution recovery |
| backend/worker-service | Bounded consumers, execution leases, retries and stream cleanup |
| backend/notifier-service | Durable signed webhook delivery |
| backend/db | Migration runner and schema history |
| backend/storeconfig | Shared bounded connection and verified TLS configuration |
| backend/servicehealth | Probe and graceful shutdown lifecycle |
| backend/executionpolicy, circuitbreaker, webhooks | Shared execution security, destination circuits and signing |
| frontend/dashboard | Next.js dashboard and authenticated same-origin proxy |
| k8s/base, overlays, storage, identity | Shared applications and local/hosted profiles |
| k8s/observability, platform, keda | Private monitoring/logs, ingress and autoscaling |
| dev | Local Compose and Kubernetes lifecycle commands |
| test/platform | Disposable browser, fault and measured scaling checks |
| docs | Design decisions, contracts, operation and validation |

### Verified callbacks

Callbacks use application-specific HMAC-SHA256 signatures. Owners configure keys under **Settings → Callbacks**, with staging, activation, overlap and revocation. See [callback signing](docs/CALLBACK-SIGNING.md) and the [Go receiver example](backend/webhooks/README.md). Local upgrades should rerun `dev/platform.sh init` to add infrastructure signing configuration while preserving credentials.
