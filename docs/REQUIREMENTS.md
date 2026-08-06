# Distributed Job Scheduler

## What is this project?

A production-grade distributed job scheduling system where clients submit jobs via API, a scheduler distributes them to workers, and workers execute them reliably — with retries, dead-letter handling, and a live dashboard.

Built to learn and demonstrate: Go backend engineering, distributed systems patterns, Docker, Kubernetes, and SRE fundamentals.

---

## Services

### `api-service` (Go)
- REST API to submit, cancel, and query jobs
- Validates job payloads and persists them to Postgres
- Exposes job status and history endpoints
- Publishes jobs to Redis Streams for the scheduler to pick up

### `scheduler-service` (Go) — deferred to end of Phase 1
- Originally planned to sit between api-service and workers for round-robin assignment and timeout handling
- **Skipped for now**: Redis consumer groups already handle load distribution, pending entry tracking, and re-queue on crash — making a scheduler redundant for the current scope
- **Revisit when needed for**: cron-style scheduling, priority queues, rate limiting per tenant, or job dependency chains
- Current architecture: `api-service → Redis Stream → worker-service` (no scheduler in the middle)

### `worker-service` (Go)
- Horizontally scalable — multiple instances run in parallel
- Pulls job assignments, executes job handlers (shell command, HTTP call, no-op)
- Reports completion or failure back to the scheduler
- Designed to scale with HPA in Kubernetes based on queue depth

### `notifier-service` (Go)
- Listens for job completion/failure events
- Sends webhook callbacks to the URL specified in the job payload
- Supports retry with exponential backoff for failed webhook deliveries

### `dashboard` (Next.js)
- Live job list with status, timestamps, retry count
- Trigger manual retry or cancel for a job
- Basic metrics view: jobs per minute, failure rate, queue depth

---

## Key Technical Concepts Covered

| Concept | Where |
|---|---|
| Go HTTP servers, routing | api-service |
| Go goroutines, channels | worker-service (concurrent job execution) |
| Redis Streams (at-least-once delivery) | scheduler ↔ worker messaging |
| Idempotency, deduplication | scheduler-service |
| Retry with exponential backoff + jitter | worker-service, notifier-service |
| Dead-letter queue | scheduler-service (jobs that exceed max retries) |
| Postgres (job persistence, audit log) | api-service |
| Prometheus metrics | all services |
| Structured logging (zerolog/zap) | all services |
| Docker multi-stage builds | all services |
| Docker Compose (local dev) | root compose file |
| Kubernetes Deployments, Services, ConfigMaps | k8s/ directory |
| HPA (Horizontal Pod Autoscaler) | worker-service |
| Grafana dashboards | k8s/monitoring/ |

---

## Build Phases

### Phase 1 — Core Go (no infra)
- api-service: submit/cancel/query jobs, Postgres storage
- worker-service: poll for jobs, execute, update status
- Two services talking to each other locally

### Phase 2 — Messaging + Reliability
- Replace DB polling with Redis Streams
- Add retry logic, exponential backoff, dead-letter queue
- notifier-service: webhook on job completion

### Phase 3 — Docker
- Dockerfile per service (multi-stage)
- docker-compose.yml for full local stack

### Phase 3 — Kubernetes (done)
- Deployments, Services, ConfigMaps for all services
- Deployed and smoke-tested on kind-multi-node-cluster (2 control-plane + 6 worker nodes)
- End-to-end flow verified: submit → worker picks up → completed

### Phase 4 — Autoscaling + Observability (in progress)
- Convert db-migration Pod to a proper Kubernetes Job
- Add resource requests/limits to all deployments
- HPA on worker-service (CPU-based first, then KEDA queue-depth)
- Prometheus + Grafana for metrics (queue depth, jobs/min, failure rate)
- Instrument all services with Prometheus metrics

### Phase 5 — Frontend
- Next.js dashboard: live job list, retry/cancel controls, metrics view
- SSE endpoint on api-service for live job status push

### Phase 6 — Hardening
- Namespace isolation, NetworkPolicy, PVC for Postgres, probes, graceful shutdown

---

## Job Payload (Draft)

```json
{
  "id": "uuid-auto-generated",
  "type": "http_call",
  "payload": {
    "url": "https://example.com/hook",
    "method": "POST",
    "body": "{}"
  },
  "max_retries": 3,
  "timeout_seconds": 30,
  "callback_url": "https://my-service.com/job-done"
}
```

## Job Types (Phase 1 scope)
- `noop` — does nothing, useful for testing
- `http_call` — makes an outbound HTTP request
- `shell` — runs a shell command (sandboxed)

---

## Project Structure (target)

```
distributed-job-scheduler/
├── backend/
│   ├── api-service/
│   │   ├── cmd/
│   │   ├── internal/
│   │   └── Dockerfile
│   ├── scheduler-service/
│   │   ├── cmd/
│   │   ├── internal/
│   │   └── Dockerfile
│   ├── worker-service/
│   │   ├── cmd/
│   │   ├── internal/
│   │   └── Dockerfile
│   └── notifier-service/
│       ├── cmd/
│       ├── internal/
│       └── Dockerfile
├── frontend/
│   └── dashboard/           (Next.js)
├── db/
│   └── migrations/          (SQL migration files)
├── docs/
│   ├── REQUIREMENTS.md
│   └── ARCHITECTURE.md
└── docker-compose.yml
```

---

## Resume Talking Points

- "Built a distributed job scheduler in Go with at-least-once delivery guarantees using Redis Streams"
- "Implemented retry with exponential backoff and dead-letter queuing for failed jobs"
- "Deployed on Kubernetes with HPA on worker pods, scaling based on Redis queue depth"
- "Instrumented all services with Prometheus metrics and built Grafana dashboards for queue health"
