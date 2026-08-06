# Architecture & Design Discussion

## What This System Does

Handles multiple client requests by decoupling job submission from job execution. Clients submit jobs via API and get an instant response. The actual work happens asynchronously in the background.

---

## The Core Problem

Without a job queue:
- Slow operations block the HTTP server
- Traffic spikes crash the server
- Failed jobs are lost forever

With this system:
- API responds in milliseconds (just writes to Postgres + Redis)
- Workers execute jobs in parallel, independently
- Failed jobs are retried automatically

---

## Services

### `api-service`
- The front door. Accepts `POST /jobs`, `GET /jobs/:id`, `DELETE /jobs/:id`
- Validates the job payload (type-specific rules)
- Saves full job record to Postgres
- Publishes job_id to Redis Stream
- Never executes anything — just receives and records

### `scheduler-service` — deferred
- Originally planned for round-robin assignment, timeout detection, and DLQ management
- **Skipped**: Redis consumer groups already handle distribution, coordination, and pending entry tracking
- Revisit for: cron scheduling, priority queues, rate limiting, job dependency chains

### `worker-service`
- Horizontally scalable — multiple instances run in parallel
- Each instance is a Redis consumer in the `workers` consumer group
- Reads full job data directly from Redis Stream (no extra DB query needed)
- Executes based on job type: `noop`, `http_call`, `shell`
- On success: updates Postgres status=completed, XACKs the message
- On failure: increments retry_count and re-queues to `jobs` stream; after max_retries exhausted, marks failed in Postgres and pushes to `jobs:dlq`
- Scaled automatically by Kubernetes HPA based on queue depth

### `notifier-service`
- Listens on the `jobs:dlq` Redis Stream via consumer group
- Fires a webhook POST to the `callback_url` specified in the job when retries are exhausted
- Retries with exponential backoff if the webhook call fails
- Skips silently if no `callback_url` was provided

### `dashboard` (Next.js)
- Live job list with status, retry count, timestamps
- Manual retry and cancel controls
- Metrics view: jobs/minute, failure rate, queue depth

---

## Full Request Flow

```
Client submits POST /jobs
        ↓
api-service validates payload
        ↓
Saves full job record to Postgres (status: pending)
Publishes full job data to Redis Stream "jobs"
        ↓
worker-service reads from "jobs" stream (XREADGROUP)
        ↓
Executes against external resource (HTTP API / OS / nothing)
        ↓
On success:
  Updates Postgres: status = completed
  XACKs the Redis message
        ↓
On failure (retry_count < max_retries):
  Increments retry_count in Postgres
  Re-queues to "jobs" stream
        ↓
On failure (retry_count >= max_retries):
  Updates Postgres: status = failed
  Pushes to "jobs:dlq" stream with error details
  XACKs the original message
        ↓
notifier-service reads from "jobs:dlq"
Fires POST to callback_url with failure details
```

---

## Postgres vs Redis — What Goes Where

| | Postgres | Redis Stream |
|---|---|---|
| Stores | Full job record (all fields, payload, status, timestamps) | Full job data (id, type, payload, retries, callback_url) |
| Purpose | Source of truth, audit log, queryable history | Fast delivery, at-least-once guarantee |
| After job completes | Row stays forever (audit trail) | Message deleted after XACK |
| If Redis crashes | All jobs still exist in Postgres | Re-submit jobs to rebuild the queue |

Redis is the delivery bus. Postgres is the record.

---

## How Multiple Workers Don't Pick the Same Job

Workers never communicate with each other. The infrastructure handles coordination.

**Phase 1 — Postgres (FOR UPDATE SKIP LOCKED):**
```sql
SELECT * FROM jobs
WHERE status = 'pending'
LIMIT 1
FOR UPDATE SKIP LOCKED
```
Worker-1 locks the row. Worker-2 sees the lock, skips it, picks the next one.

**Phase 2+ — Redis Stream consumer groups:**
Redis guarantees each message in a consumer group is delivered to exactly one consumer. No extra coordination needed.

---

## Worker Parallelism — Two Levels

**Level 1: Multiple pods (Kubernetes)**
```
worker-pod-1 → executing job A
worker-pod-2 → executing job B
worker-pod-3 → executing job C
```

**Level 2: Goroutines inside each pod (Go)**
```
worker-pod-1:
  goroutine 1 → job A
  goroutine 2 → job B
  goroutine 3 → job C
```

HPA adds pods when queue depth grows, removes them when queue drains.

---

## Job Types and What They Operate On

| Type | What the payload contains | What the worker operates on |
|---|---|---|
| `noop` | nothing | nothing — immediately succeeds |
| `http_call` | url, method, headers, body | an external HTTP API |
| `shell` | command, timeout | the OS/filesystem of the worker container |

The worker reads `type` from the job record, dispatches to the right handler, executes against the external resource.

---

## Job Payload Validation Rules

### Top-level (all job types)
- `type`: required, must be one of `noop`, `http_call`, `shell`
- `max_retries`: optional, 0–10 (capped)
- `timeout_seconds`: optional, 1–300 (capped)
- `callback_url`: optional, must be a valid https URL if provided

### `http_call` payload
- `url`: required, valid https URL, no private/internal IPs (SSRF prevention)
- `method`: required, one of GET/POST/PUT/DELETE
- `headers`: optional, key-value map
- `body`: optional, only allowed on POST/PUT

### `shell` payload
- `command`: required, whitelisted commands only (no pipes, semicolons, rm -rf, etc.)
- `timeout`: optional, capped at job-level `timeout_seconds`

### `noop` payload
- Must be empty

---

## Notification

The submitter gets notified via webhook when a job completes. Two options:

| Method | How |
|---|---|
| Webhook (push) | notifier-service POSTs to `callback_url` with job result |
| Polling (pull) | submitter calls `GET /jobs/:id` repeatedly |

Webhook payload example:
```json
{
  "job_id": "abc-123",
  "status": "succeeded",
  "result": {},
  "finished_at": "2026-07-06T10:00:00Z"
}
```

---

## Stack and Why

| Tech | Used For | Why |
|---|---|---|
| Go | All backend services | Goroutines for concurrency, fast HTTP servers, strong standard library |
| Postgres | Job persistence, audit log | Durable storage, `FOR UPDATE SKIP LOCKED` for safe polling, JSONB for payload |
| Redis Streams | Job signaling between services | At-least-once delivery, consumer groups, lightweight |
| Prometheus | Metrics collection | Standard Go ecosystem, `/metrics` endpoint per service |
| Grafana | Metrics visualization | Dashboards for queue depth, throughput, error rates |
| Docker Compose | Local dev | One command to run entire stack |
| Kubernetes + HPA | Production | Scale workers based on queue depth automatically |
| Next.js | Dashboard | React with live updates via WebSockets/SSE |

---

## Build Phases

| Phase | What gets built | Status |
|---|---|---|
| 1 | api-service + worker-service + notifier-service, Postgres + Redis, retry/backoff/DLQ | Done |
| 2 | Dockerfiles, docker-compose | Done |
| 3 | Kubernetes deployments, services, config — deployed to kind-multi-node-cluster | Done |
| 4 | HPA (CPU-based done, KEDA queue-depth next), metrics-server, Prometheus + Grafana | In progress |
| 5 | Next.js dashboard — live job list, retry/cancel, metrics view, SSE push | Pending |
| 6 | Hardening — namespaces, NetworkPolicy, PVCs, probes, graceful shutdown | Pending |
| Deferred | scheduler-service — cron, priority queues, rate limiting, job dependency chains | Deferred |
