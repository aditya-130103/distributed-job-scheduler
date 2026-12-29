# Distributed Job Scheduler — TODO

## First milestone: durable publication and safe claims

Design: [Architecture and job delivery](docs/ARCHITECTURE.md). These changes are proposed; current workers read Redis and do not poll PostgreSQL.

- [ ] Add integration scenarios for Redis publication failure, transaction rollback, dispatcher restart, duplicate events, stale attempts, and cancellation races
- [ ] Commit job creation and an outbox event in one PostgreSQL transaction
- [ ] Add bounded, retryable outbox dispatch with safe multi-replica claims; allow API submission during Redis outages
- [ ] Read authoritative job data and atomically claim the expected attempt before execution; enforce compatible cancellation/edit rules
- [ ] Persist retry/DLQ events with state changes and acknowledge only after the required durable transition succeeds

## Next: execution recovery and operation

- [ ] Add worker leases/heartbeats, fenced completion, and Redis pending-entry reclamation
- [ ] Reconcile durable jobs after loss of already-published Redis entries; define safe stream retention
- [ ] Bound worker/notifier concurrency, enforce job deadlines, and implement shutdown draining
- [ ] PersistentVolumeClaim or managed Postgres plus backup/restore — current Kubernetes pod replacement loses local data
- [ ] Liveness and Readiness probes on all deployments
- [ ] Namespace isolation — move all resources to a dedicated `job-scheduler` namespace
- [ ] NetworkPolicy — restrict pod-to-pod traffic
- [ ] SSE endpoint — upgrade 5s polling to server-sent events push
- [ ] Ingress — expose `dashboard.scheduler.local` via nginx-ingress in kind
- [ ] Retry job — needs `POST /jobs/{id}/retry` endpoint
- [ ] scheduler-service — cron scheduling, priority queues, rate limiting, job dependency chains
