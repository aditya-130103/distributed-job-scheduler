# Distributed Job Scheduler

A distributed job scheduling system built with Go microservices, deployed on Kubernetes (kind). Supports three job types with retry logic, a dead-letter queue, autoscaling via KEDA, and a full observability stack with Prometheus and Grafana.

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

## Quick Start (Local Dev)

### Prerequisites

| Tool | Install |
|------|---------|
| Docker Desktop | [docker.com](https://www.docker.com/products/docker-desktop) |
| Node.js ≥ 20 | `brew install node` |
| Go ≥ 1.22 | `brew install go` (only needed for local dev outside Docker) |

### Run the full stack

```bash
git clone https://github.com/aditya-130103/distributed-job-scheduler.git
cd distributed-job-scheduler

make up        # auto-creates .env from .env.example, then starts all services
```

Once running, open http://localhost:3000 — the dashboard is served as part of the stack.

> `make frontend` is only needed if you are actively developing the frontend (hot reload). For just running the project, `make up` is all you need.

| Service | URL |
|---------|-----|
| Dashboard | http://localhost:3000 |
| API | http://localhost:3001 |
| Prometheus | http://localhost:9090 (Kubernetes only) |
| Grafana | http://localhost:3002 (Kubernetes only) |

### Other useful commands

```bash
make logs      # follow logs for all services
make restart   # stop and restart everything
make clean     # stop all services and wipe volumes (resets DB + Redis)
make down      # stop all services
```

### Submit your first job

```bash
curl -X POST http://localhost:3001/jobs \
  -H "Content-Type: application/json" \
  -d '{"type": "noop", "max_retries": 3}'
```

Or use the dashboard at http://localhost:3000 → **New Job**.

---

## Architecture

```
┌─────────────────────────────────────────────────────────┐
│                      Browser                            │
│                  localhost:3000                         │
└─────────────────────┬───────────────────────────────────┘
                      │ HTTP
              ┌───────▼────────┐
              │    Frontend    │  Next.js 16 + TailwindCSS
              │  (port 3000)   │
              └───────┬────────┘
                      │ HTTP (localhost:3001)
              ┌───────▼────────┐
              │  API Service   │  Go · port 3001
              │                │  REST API + Prometheus metrics
              └───┬────────┬───┘
                  │        │
           INSERT │        │ XADD → jobs stream
                  │        │
        ┌─────────▼─-┐  ┌───▼──────────────────┐
        │ PostgreSQL │  │       Redis          │
        │ port 5432  │  │    streams: jobs     │
        └─────────▲─-┘  │      jobs:dlq        │
                  │     └───┬──────────────┬───┘
           UPDATE │         │ XREAD        │ XREAD
                  │   ┌─────▼──────┐  ┌───▼────────────--──┐
                  │   │   Worker   │  │    Notifier        │
                  └───│  Service   │  │    Service         │
                      │ (1–5 pods) │  │  (port 3002 /      │
                      │  KEDA HPA  │  │   metrics only)    │
                      └────────────┘  └────────────────────┘
```

### Current data flow

1. Browser calls `POST /jobs` on the API service.
2. API service writes the job to PostgreSQL (`status=pending`), then independently publishes a full job snapshot to the `jobs` Redis stream. A failed Redis publication is logged, but the API still returns 201.
3. Workers wait on `XREADGROUP` for new entries in the `workers` consumer group. They execute the Redis snapshot without first reading or claiming the PostgreSQL row. The executor does not currently set `running`.
4. Each received entry starts an execution goroutine; there is no bounded pool or wait for a free execution slot. After execution, the worker updates PostgreSQL and immediately requeues failures until retries are exhausted.
5. Exhausted failures are written to `jobs:dlq`; the notifier attempts failure callbacks. Successful jobs have no callback today. Worker XACK clears pending-delivery tracking, not the stream entry itself, and can currently happen even after a failed database/publication operation.
6. KEDA configuration watches pending entries and targets 1–5 worker replicas. Consumer groups track abandoned entries, but this implementation has no reclaim loop.

Workers do **not** poll PostgreSQL for unfinished jobs. PostgreSQL stores job records; Redis delivers work. Consequently, a job that never reaches Redis can remain pending indefinitely.

The proposed first reliability milestone is a **transactional outbox plus atomic worker claims**: commit the job and publication event together, retry dispatch from PostgreSQL, and claim the current job attempt before executing it. This is not implemented yet. See [Architecture and job delivery](docs/ARCHITECTURE.md) for the current/proposed flows and the alternative of a PostgreSQL-only queue.

### Services

| Service | Language | Port | Role |
|---|---|---|---|
| api-service | Go | 3001 | REST API, job ingestion |
| worker-service | Go | — | Job execution, retry logic |
| notifier-service | Go | — | DLQ consumer, webhook delivery |
| frontend | Next.js | 3000 | Dashboard UI |
| postgres | PostgreSQL 15 | 5432 | Job state store |
| redis | Redis 7 | 6379 | Job queue (Redis Streams) |

---

## Job Types

| Type | Payload | Behaviour |
|---|---|---|
| `noop` | `{}` | Completes immediately, no-op |
| `http_call` | `{"url": "https://..."}` | GET request to the URL; fails if connection error |
| `shell` | `{"command": "echo hi"}` | Runs via `sh -c`; fails on non-zero exit |

**Default values** when not provided: `max_retries=3`, `timeout_seconds=30`.

**Retry logic:** on failure, if `retry_count < max_retries` the job is re-queued onto the `jobs` stream. Once `retry_count == max_retries` it moves to `jobs:dlq` and status becomes `failed`.

---

## Prerequisites

| Tool | Version | Notes |
|---|---|---|
| Docker Desktop | latest | **Disable** Docker VMM Beta — breaks `kind load` |
| kind | ≥ 0.24 | `brew install kind` |
| kubectl | ≥ 1.28 | `brew install kubectl` |
| helm | ≥ 3.14 | `brew install helm` |
| Go | ≥ 1.22 | Only needed for local dev |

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

```bash
# DB migration runner
cd backend/db
DOCKER_BUILDKIT=0 docker build -t db:v2 .

# API service
cd backend/api-service
DOCKER_BUILDKIT=0 docker build -t api-service:v3 .

# Worker service
cd backend/worker-service
DOCKER_BUILDKIT=0 docker build -t worker-service:v2 .

# Notifier service
cd backend/notifier-service
DOCKER_BUILDKIT=0 docker build -t notifier-service:v1 .

# Frontend — NEXT_PUBLIC_API_URL must be baked at build time
cd frontend/dashboard
DOCKER_BUILDKIT=0 docker build \
  --build-arg NEXT_PUBLIC_API_URL=http://localhost:3001 \
  -t frontend:v3 .
```

> **Frontend note:** `NEXT_PUBLIC_*` env vars are inlined into the JavaScript bundle at `npm run build`. Setting them in the Deployment YAML has no effect. The `--build-arg` above bakes `localhost:3001` in — this matches the port-forward used for local access. If you deploy behind an ingress, rebuild with the ingress hostname instead.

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

Apply everything in order:

```bash
# 1. ConfigMap and Secrets
kubectl apply -f k8s/config/configmap.yaml
kubectl apply -f k8s/config/secrets.yaml

# 2. Stateful dependencies
kubectl apply -f k8s/deployments/postgres.yaml
kubectl apply -f k8s/services/postgres.yaml
kubectl apply -f k8s/deployments/redis.yaml
kubectl apply -f k8s/services/redis.yaml

# 3. Wait for postgres to be ready
kubectl wait --for=condition=ready pod -l app=postgres --timeout=60s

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
# postgres-xxx                        1/1     Running
# redis-xxx                           1/1     Running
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

### List all jobs

```
GET /jobs
```

### Get a single job

```
GET /jobs/{id}
```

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

---

## Database Schema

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
    error_message   TEXT,                          -- set on final failure
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
```

Migrations are in `backend/db/migrations/` and run via the `db-migration` Kubernetes Job using [golang-migrate](https://github.com/golang-migrate/migrate).

---

## Observability

### Prometheus metrics

Each Go service exposes `/metrics` (Prometheus format).

| Metric | Service | Description |
|---|---|---|
| `jobs_submitted_total` | api-service | Counter by job type |
| `jobs_processed_total` | worker-service | Counter by job type |
| `jobs_failed_total` | worker-service | Counter by job type |
| `job_duration_seconds` | worker-service | Histogram by job type |
| `http_request_duration_seconds` | api-service | Histogram by method/path/status |

ServiceMonitor resources in `k8s/prometheus/` configure scraping. The `release: prometheus` label on each ServiceMonitor matches the default kube-prometheus-stack selector.

### Grafana dashboard

A pre-built dashboard is provisioned automatically via the ConfigMap in `k8s/config/grafana-dashboard-configmap.yaml`. Find it under **Dashboards → Distributed Job Scheduler**.

Useful queries to try in Prometheus:

```
# Jobs submitted per type
rate(jobs_submitted_total[5m])

# Job failure rate
rate(jobs_failed_total[5m]) / rate(jobs_submitted_total[5m])

# 95th percentile API latency
histogram_quantile(0.95, rate(http_request_duration_seconds_bucket[5m]))
```

---

## Autoscaling (KEDA)

The worker Deployment is scaled by KEDA based on the pending entry count in the `jobs` Redis stream:

```yaml
minReplicaCount: 1
maxReplicaCount: 5
triggers:
  - type: redis-streams
    metadata:
      stream: jobs
      consumerGroup: workers
      pendingEntriesCount: "10"   # scale up when > 10 unprocessed messages
```

Polling interval is 30s, cooldown 300s. To watch scaling in action:

```bash
kubectl get hpa --watch
# or
kubectl get pods -l app=worker-service --watch
```

---

## Redeploying After Changes

The full loop for any service change:

```bash
# 1. Rebuild (example: api-service)
cd backend/api-service
DOCKER_BUILDKIT=0 docker build -t api-service:v4 .

# 2. Load into kind
kind load docker-image api-service:v4 --name multi-node-cluster

# 3. Update the image tag in the deployment manifest
#    k8s/deployments/api-service.yaml → image: api-service:v4

# 4. Apply and wait
kubectl apply -f k8s/deployments/api-service.yaml
kubectl rollout status deployment/api-service
```

For the frontend, always pass the API URL at build time:

```bash
DOCKER_BUILDKIT=0 docker build \
  --build-arg NEXT_PUBLIC_API_URL=http://localhost:3001 \
  -t frontend:v4 .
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

## Project Structure

```
distributed-job-scheduler/
├── backend/
│   ├── api-service/        # Go REST API (port 3001)
│   │   ├── main.go         # HTTP server, routes
│   │   ├── handlers.go     # Request handlers + middleware
│   │   ├── models.go       # Job struct
│   │   ├── db.go           # PostgreSQL connection
│   │   ├── redis.go        # Redis connection
│   │   ├── metrics.go      # Prometheus counters/histograms
│   │   └── Dockerfile
│   ├── worker-service/     # Go job executor
│   │   ├── main.go         # Redis stream consumer setup
│   │   ├── consumer.go     # XREAD loop
│   │   ├── executor.go     # noop / http_call / shell logic + retry
│   │   ├── db.go
│   │   ├── redis.go
│   │   ├── metrics.go
│   │   └── Dockerfile
│   ├── notifier-service/   # Go DLQ consumer + webhook sender
│   │   ├── main.go
│   │   ├── consumer.go
│   │   ├── webhook.go
│   │   ├── redis.go
│   │   ├── metrics.go
│   │   └── Dockerfile
│   ├── db/                 # DB migration runner
│   │   ├── main.go         # golang-migrate entry point
│   │   ├── migrations/
│   │   │   ├── 000001_create_jobs_table.up.sql
│   │   │   └── 000002_add_error_message.up.sql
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
│   ├── deployments/                # Deployment + Service manifests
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
