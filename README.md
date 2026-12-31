# Distributed Job Scheduler

> Start with the [local platform guide](docs/LOCAL-PLATFORM.md): persistent services, real OIDC login, administrator-created teams, and owner-managed applications and keys. Existing installations must follow the [migration guide](docs/TEAM-ACCESS.md). Job endpoints require a session or application key.


A distributed job scheduling system built with Go microservices, deployed on Kubernetes (kind). Supports no-op and approved HTTP jobs, with a trusted shell opt-in, retry logic, a dead-letter queue, autoscaling via KEDA, and a full observability stack with Prometheus and Grafana.

---

## Screenshots

**Dashboard** — live stats, queue overview, running jobs, recent activity

![Dashboard](demo/dashboard.png)

**Jobs List** — 400 jobs across all types, filterable by status, paginated

![Jobs List](demo/jobs-list.png)

**Submit Job** — job type selector, JSON payload editor, retries, timeout, callback URL

![Submit Job](demo/submit-jobs.png)

**Failed Job Detail** — error message, retry count, timeline, payload

![Failed Job](demo/failed-job.png)

**Grafana** — jobs submitted/min, failure rate, duration p99, worker replicas, API latency

![Grafana](demo/grafana.png)

---

## Quick Start (Local Platform)

Install Docker with Compose v2 (or a compatible container engine). Go 1.25 and Node.js 20+ are needed only for development outside the built containers.

```sh
git clone https://github.com/aditya-130103/distributed-job-scheduler.git
cd distributed-job-scheduler
make platform-init
make platform-up
```

Open http://localhost:3100. Follow the [first-installation steps](docs/LOCAL-PLATFORM.md#first-installation-establish-the-administrator) to create your identity in Keycloak, sign in, and explicitly bootstrap the first scheduler administrator. No employee accounts, teams, or application keys are seeded.

| Service | Address |
|---|---|
| Dashboard | http://localhost:3100 |
| Application API | http://localhost:3101 |
| Identity administration | http://localhost:18083 |

The administrator creates teams in **Platform**. Owners register applications, add existing employees, issue expiring keys, and review access history in **Team Settings**. Employees sign in once before an owner can find their verified email.

```sh
make platform-logs   # follow service logs
make platform-down   # stop while preserving data
make platform-up     # rebuild/start with the same named volumes
```

PostgreSQL, Redis AOF and Keycloak's PostgreSQL data persist across restarts. Infrastructure secrets live in ignored .local/platform.env. This local profile uses loopback HTTP; hosting requires TLS and further execution/network hardening.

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

See [architecture](docs/ARCHITECTURE.md), [validation and upgrade instructions](docs/DURABLE-DISPATCH.md), and [remaining work](TODO.md). Drain/stop older workers and apply migrations through 000012 using the [staged ownership procedure](docs/TEAM-ACCESS.md#existing-installation-staged-migration) before starting updated API/workers/notifiers. Stop old Redis notifiers before switching to durable delivery; see the [notification upgrade procedure](docs/WEBHOOK-DELIVERY.md#upgrade-and-rollback).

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

## Prerequisites

| Tool | Version | Notes |
|---|---|---|
| Docker Desktop | latest | **Disable** Docker VMM Beta — breaks `kind load` |
| kind | ≥ 0.24 | `brew install kind` |
| kubectl | ≥ 1.28 | `brew install kubectl` |
| helm | ≥ 3.14 | `brew install helm` |
| Go | ≥ 1.25 | Only needed for local dev |

> **Docker VMM Beta** (Docker Desktop → Settings → Beta Features) must be **off**. When enabled, `buildx` writes images to an isolated VM store that `kind load docker-image` cannot access. With it off, use `DOCKER_BUILDKIT=0 docker build` (legacy builder) to write to the standard daemon store.

---

## First-Time Setup

### 1. Create the kind cluster

```bash
kind create cluster --name multi-node-cluster --config k8s/kind-config.yaml
```

The config creates 2 control-plane nodes + 6 workers. The primary control-plane node maps host ports 80 and 443 for future ingress use.

Export kubeconfig after creation (also needed after every Docker Desktop restart that changes the API server port):

```bash
kind export kubeconfig --name multi-node-cluster
```

Verify:

```bash
kubectl get nodes
# should show 2 control-plane + 6 worker nodes
```

### 2. Install KEDA

KEDA CRDs and the operator must be installed before any app manifests (the ScaledObject CRD must exist):

```bash
kubectl apply --server-side \
  -f https://github.com/kedacore/keda/releases/download/v2.16.0/keda-2.16.0.yaml
```

Wait for KEDA pods:

```bash
kubectl get pods -n keda
```

### 3. Install Prometheus + Grafana

```bash
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm repo update
helm install prometheus prometheus-community/kube-prometheus-stack --namespace monitoring --create-namespace
```

The default install sets `serviceMonitorSelector: {matchLabels: {release: prometheus}}`. All ServiceMonitor files in this repo already carry that label — targets will appear as `ACTIVE (up)` automatically.

Apply the Grafana dashboard ConfigMap:

```bash
kubectl apply -f k8s/config/grafana-dashboard-configmap.yaml
```

Wait for monitoring stack:

```bash
kubectl get pods -n monitoring
```

---

## Building Images

All images must be built with `DOCKER_BUILDKIT=0` (legacy builder) so they land in the standard Docker daemon store where `kind load` can find them.

Run these commands from the repository root. Go service builds use the backend context so they include the shared execution policy module.

```bash
DOCKER_BUILDKIT=0 docker build -t db:v2 backend/db
DOCKER_BUILDKIT=0 docker build -f backend/api-service/Dockerfile -t api-service:v3 backend
DOCKER_BUILDKIT=0 docker build -f backend/worker-service/Dockerfile -t worker-service:v2 backend
DOCKER_BUILDKIT=0 docker build -f backend/notifier-service/Dockerfile -t notifier-service:v1 backend
DOCKER_BUILDKIT=0 docker build -t frontend:v3 frontend/dashboard
```

The dashboard uses a same-origin API proxy; configure its server-side `API_URL` at runtime. Browser requests do not require a baked-in API address.

---

## Loading Images into kind

After building, load every image into all cluster nodes:

```bash
kind load docker-image \
  db:v2 \
  api-service:v3 \
  worker-service:v2 \
  notifier-service:v1 \
  frontend:v3 \
  --name multi-node-cluster
```

Verify an image is present on a node:

```bash
docker exec multi-node-cluster-worker \
  crictl images | grep api-service
```

---

## Deploying to Kubernetes

For a fresh install, apply everything in order. Check `kubectl get storageclass` for a working default storage provisioner first. Existing Deployment-based stores require the [backup and cutover procedure](docs/PERSISTENCE.md#upgrade-an-existing-installation-first); applying StatefulSets does not migrate their data or remove the old Deployments.

```bash
# 1. ConfigMap and Secrets
kubectl apply -f k8s/config/configmap.yaml
kubectl apply -f k8s/config/secrets.yaml

# 2. Stateful dependencies
kubectl apply -f k8s/services/postgres.yaml
kubectl apply -f k8s/services/redis.yaml
kubectl apply -f k8s/deployments/postgres.yaml
kubectl apply -f k8s/deployments/redis.yaml

# 3. Wait for both stores and their persistent volumes
kubectl rollout status statefulset/postgres --timeout=300s
kubectl rollout status statefulset/redis --timeout=300s
kubectl get pvc data-postgres-0 data-redis-0

# 4. Run DB migrations
kubectl apply -f k8s/jobs/db-migration.yaml
kubectl wait --for=condition=complete job/db-migration --timeout=60s

# 5. Application services
kubectl apply -f k8s/deployments/api-service.yaml
kubectl apply -f k8s/services/api-service.yaml
kubectl apply -f k8s/deployments/worker-service.yaml
kubectl apply -f k8s/services/worker-notifier-services.yaml
kubectl apply -f k8s/deployments/notifier-service.yaml
kubectl apply -f k8s/deployments/frontend.yaml
kubectl apply -f k8s/services/ # picks up any remaining service files

# 6. KEDA autoscaler
kubectl apply -f k8s/keda/scaled-object.yaml

# 7. Prometheus ServiceMonitors
kubectl apply -f k8s/prometheus/
```

Check everything is running:

```bash
kubectl get pods
# NAME                                READY   STATUS
# api-service-xxx                     1/1     Running
# worker-service-xxx                  1/1     Running
# notifier-service-xxx                1/1     Running
# frontend-xxx                        1/1     Running
# postgres-0                          1/1     Running
# redis-0                             1/1     Running
```

---

## Accessing the Services

All access from your host goes through `kubectl port-forward`. Start all forwards in separate terminals (or background them):

```bash
# Dashboard
kubectl port-forward svc/frontend 3000:3000

# API service (also needed by the frontend bundle)
kubectl port-forward svc/api-service 3001:3001

# Prometheus
kubectl port-forward -n monitoring svc/prometheus-kube-prometheus-prometheus 9090:9090

# Grafana
kubectl port-forward -n monitoring svc/prometheus-grafana 3002:80
```

| URL | What |
|---|---|
| http://localhost:3000 | Dashboard UI |
| http://localhost:3001 | API service (REST) |
| http://localhost:9090 | Prometheus |
| http://localhost:3002 | Grafana (admin / see password below) |

Get the Grafana admin password:

```bash
kubectl get secret -n monitoring prometheus-grafana \
  -o jsonpath='{.data.admin-password}' | base64 -d
```

---

## API Reference

Base URL: `http://localhost:3001`

### Create a job

This HTTP/callback example requires both origins to be explicitly approved by an operator. Without approvals, submit `{"type":"noop"}`. All job endpoints require authentication.

```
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

```
GET /jobs
```

### Get a single job

```
GET /jobs/{id}
```

### Inspect execution attempts

`GET /jobs/{id}/attempts` returns the latest 50 execution attempts and `has_more`. Job responses include `next_attempt_at`, `deferred_reason` and `circuit_wait_started_at`; circuit waiting is distinct from an execution retry. History uses the same team/application authorization as the job and records only executions observed after migration 000011.

### Cancel a job

Only `pending` jobs can be cancelled.

```
POST /jobs/{id}/cancel
```

### Update a job

```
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

The schema below shows the original job record. Migration 000003 adds `jobs.execution_token` and `job_outbox`; 000004 adds delivery inspection; 000005 adds worker identity, lease expiry, and execution deadlines; 000006 adds webhook_deliveries and webhook_attempts; 000007/000008 add identities and required team/application ownership. See [architecture](docs/ARCHITECTURE.md).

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

ServiceMonitor resources in `k8s/prometheus/` configure scraping. The `release: prometheus` label on each ServiceMonitor matches the default kube-prometheus-stack selector.

Outbox backlog gauges report the same database state from every API replica; aggregate them with `max` rather than `sum`.
Their count and age include intentionally scheduled waits, so they do not measure ready-work delay. Lifecycle counters are best-effort observations after confirmed commit; PostgreSQL remains authoritative for exact reconciliation. See [metric contracts and rollout](docs/LIFECYCLE-METRICS.md).

### Grafana dashboard

A pre-built dashboard is provisioned automatically via the ConfigMap in `k8s/config/grafana-dashboard-configmap.yaml`. Find it under **Dashboards → Distributed Job Scheduler**.

Useful queries to try in Prometheus:

```
# Jobs submitted per second, summed across replicas
sum by (job_type) (rate(jobs_submitted_total[5m]))

# Failure share of observed completed/failed outcomes (not a submission cohort)
sum by (job_type) (rate(job_outcomes_total{status="failed"}[5m]))
  / sum by (job_type) (rate(job_outcomes_total{status=~"completed|failed"}[5m]))

# 95th percentile API latency per route across replicas and response statuses
histogram_quantile(0.95, sum by (le, method, path) (rate(http_request_duration_seconds_bucket[5m])))
```

---

## Autoscaling (KEDA)

The KEDA configuration targets unread consumer-group lag in the `jobs` Redis stream. Pending entries alone would hide waiting work now that execution slots are bounded. Live scaling with this change has not yet been benchmarked:

```yaml
minReplicaCount: 1
maxReplicaCount: 5
triggers:
  - type: redis-streams
    metadata:
      stream: jobs
      consumerGroup: workers
      lagCount: "10"               # target average unread backlog per replica
      activationLagCount: "0"
```

Polling interval is 30s, cooldown 300s. To watch scaling in action:

```bash
kubectl get hpa --watch
# or
kubectl get pods -l app=worker-service --watch
```

---

## Redeploying After Changes

For the first outbox upgrade, follow the [coordinated migration steps](docs/DURABLE-DISPATCH.md). Old workers cannot consume the new identifier-only messages; do not mix old and new binaries.

The full loop for any service change:

```bash
# 1. Rebuild (example: api-service)
DOCKER_BUILDKIT=0 docker build -f backend/api-service/Dockerfile -t api-service:v4 backend

# 2. Load into kind
kind load docker-image api-service:v4 --name multi-node-cluster

# 3. Update the image tag in the deployment manifest
#    k8s/deployments/api-service.yaml → image: api-service:v4

# 4. Apply and wait
kubectl apply -f k8s/deployments/api-service.yaml
kubectl rollout status deployment/api-service
```

For the frontend, build from the repository root and configure the server-side `API_URL` in the deployment:

```bash
DOCKER_BUILDKIT=0 docker build -t frontend:v4 frontend/dashboard
```

---

## Recovering After Docker Desktop Restart

kind clusters survive Docker restarts but the API server port changes. Run:

```bash
kind export kubeconfig --name multi-node-cluster
kubectl get nodes   # verify connectivity
```

If etcd TLS handshake errors appear in the control-plane container logs, the cluster is unrecoverable without recreation:

```bash
kind delete cluster --name multi-node-cluster
kind create cluster --name multi-node-cluster --config k8s/kind-config.yaml
kind export kubeconfig --name multi-node-cluster
# then redo: install KEDA, install Prometheus, build+load images, deploy
```

---

## Backend checks

`make test` runs race tests and vet across the Go modules. `make integration` requires disposable PostgreSQL and Redis fixtures and fails if they are unavailable. See [fixture setup and covered failure scenarios](docs/DURABLE-DISPATCH.md). GitHub Actions runs the integration target on pushes and pull requests.

## Project Structure

```
distributed-job-scheduler/
├── backend/
│   ├── api-service/        # Go REST API (port 3001)
│   │   ├── main.go         # HTTP server, routes
│   │   ├── handlers.go     # Request handlers + guarded edits/cancellation
│   │   ├── submission.go   # Job + outbox transaction
│   │   ├── outbox.go       # Retryable, fenced publication
│   │   ├── recovery.go     # Delivery inspection, reservations, conditional repair
│   │   ├── execution_recovery.go # Expired running leases and atomic retry/DLQ events
│   │   ├── models.go       # Job struct
│   │   ├── db.go           # PostgreSQL connection
│   │   ├── redis.go        # Redis connection
│   │   ├── metrics.go      # Prometheus counters/histograms
│   │   └── Dockerfile
│   ├── worker-service/     # Go job executor
│   │   ├── main.go         # Redis stream consumer setup
│   │   ├── consumer.go     # Bounded XREADGROUP slots and acknowledgement
│   │   ├── jobs.go         # Atomic claims and outcome/outbox transactions
│   │   ├── executor.go     # Task execution with deadlines
│   │   ├── leases.go       # Heartbeat renewal and local ownership deadlines
│   │   ├── db.go
│   │   ├── redis.go
│   │   ├── metrics.go
│   │   └── Dockerfile
│   ├── notifier-service/   # Go durable webhook sender
│   │   ├── main.go
│   │   ├── consumer.go
│   │   ├── webhook.go
│   │   ├── db.go
│   │   ├── metrics.go
│   │   └── Dockerfile
│   ├── db/                 # DB migration runner
│   │   ├── main.go         # golang-migrate entry point
│   │   ├── migrations/
│   │   │   ├── 000001_create_jobs_table.up.sql
│   │   │   ├── 000002_add_error_message.up.sql
│   │   │   ├── 000003_add_job_outbox.up.sql
│   │   │   ├── 000003_add_job_outbox.down.sql
│   │   │   ├── 000004_add_delivery_inspection.up.sql
│   │   │   ├── 000004_add_delivery_inspection.down.sql
│   │   │   ├── 000005_add_execution_leases.up.sql
│   │   │   ├── 000005_add_execution_leases.down.sql
│   │   │   ├── 000006_add_webhook_deliveries.up.sql
│   │   │   └── 000006_add_webhook_deliveries.down.sql
│   │   └── Dockerfile
│   └── docker-compose.yaml # Local dev (no k8s)
├── frontend/
│   └── dashboard/          # Next.js 16 app
│       ├── app/
│       │   ├── page.tsx            # Dashboard home
│       │   ├── layout.tsx          # Root layout + sidebar
│       │   ├── jobs/page.tsx       # All jobs list
│       │   ├── jobs/new/page.tsx   # Submit job form
│       │   ├── jobs/[id]/page.tsx  # Job detail
│       │   ├── components/         # Reusable UI components
│       │   └── lib/                # API client + types
│       └── Dockerfile
├── k8s/
│   ├── kind-config.yaml            # 2 control-plane + 6 worker nodes
│   ├── config/
│   │   ├── configmap.yaml          # DB_HOST, REDIS_HOST, etc.
│   │   ├── secrets.yaml            # DB credentials
│   │   └── grafana-dashboard-configmap.yaml
│   ├── deployments/                # Application Deployments and data-store StatefulSets
│   ├── services/                   # Standalone Service manifests
│   ├── jobs/
│   │   └── db-migration.yaml       # One-shot migration Job
│   ├── keda/
│   │   └── scaled-object.yaml      # KEDA ScaledObject for worker
│   ├── prometheus/
│   │   ├── api-service-monitor.yaml
│   │   ├── worker-notifier-monitors.yaml
│   │   └── grafana-dashboard.json
│   ├── hpa/
│   │   └── worker-service-hpa.yaml
│   └── monitoring/                 # metrics-server manifests
└── docs/
    ├── ARCHITECTURE.md
    ├── PROMETHEUS-GRAFANA.md
    ├── KEDA.md
    └── ...
```

---

### Verified callbacks

Callbacks use application-specific HMAC-SHA256 signatures. Owners configure keys under **Settings → Callbacks**, with staging, activation, overlap and revocation. See [callback signing](docs/CALLBACK-SIGNING.md) and the [Go receiver example](backend/webhooks/README.md). Local upgrades should rerun `dev/platform.sh init` to add infrastructure signing configuration while preserving credentials.
