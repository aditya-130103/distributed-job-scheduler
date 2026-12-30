# Distributed Job Scheduler — TODO

## First milestone: durable publication and safe claims

Implemented design: [Architecture and job delivery](docs/ARCHITECTURE.md). Workers read Redis identifiers and claim specific PostgreSQL attempts; the dispatcher polls the outbox. See [tests and rollout](docs/DURABLE-DISPATCH.md).

- [x] Add integration scenarios for Redis publication failure, transaction rollback, dispatcher restart, duplicate events, stale attempts, and cancellation races
- [x] Commit job creation and an outbox event in one PostgreSQL transaction
- [x] Add bounded, retryable outbox dispatch with safe multi-replica claims; allow API startup/submission during Redis outages
- [x] Read authoritative job data and atomically claim the expected attempt before execution; enforce compatible cancellation/edit rules
- [x] Persist retry/DLQ events with state changes and acknowledge only after the required durable transition succeeds
- [x] Bound worker concurrency, enforce job deadlines, and drain active jobs during normal shutdown
- [x] Add required-fixture CI checks and configure KEDA for unread lag

## Next: execution recovery and operation

Lifecycle logging and support visibility follow-ups: [Support logging](docs/SUPPORT-LOGGING.md).

Implemented access boundary: [design](docs/TEAM-ACCESS-DESIGN.md) and [setup/upgrade](docs/TEAM-ACCESS.md).

- [x] Add team/application ownership, user memberships, application keys, and an explicit legacy-job migration
- [x] Authenticate and scope every job/notification query and mutation; test cross-team and cross-application denial
- [x] Add OIDC user sessions and team-role authorization with operator-managed membership provisioning
- [x] Integrate login, team/application selectors, scoped summaries/pagination, and stale-request handling into the dashboard
- [x] Test credential revocation and membership removal; document coordinated ownership migration and auth rollout
- [x] Add administrator team onboarding and owner application/member/key management with atomic audit history
- [x] Add one-time administrator bootstrap and last-owner protection, including concurrent-change tests
- [x] Provide a persistent local platform with PostgreSQL-backed identity and no precreated employee accounts or teams
- [ ] Add invitation/directory automation and pagination for bounded management lists when needed
- [x] Enforce [execution policy](docs/EXECUTION-POLICY.md): default shell denial, approved HTTP/callback origins, DNS/IP validation at connection time, no redirects/proxies, and terminal policy failures
- [x] Show available job types and approved destinations in the dashboard; validate API/worker/notifier restrictions with isolated receivers
- [ ] Finish workload/network isolation before shared hosting; add per-application destination approvals when required

- [x] Implement [delivery-aware reconciliation](docs/REDIS-RECOVERY-DESIGN.md): receipt/version metadata, fair reservations, bounded Redis checks, conditional same-attempt repair
- [x] Restore consumer groups at 0 and recover abandoned deliveries only while PostgreSQL still says pending
- [x] Test lost messages, healthy backlog, unknown state, concurrent inspections, claim/cancellation races, stale observations, and an actual disposable Redis restart
- [x] Implement [per-execution leases, heartbeats, and fenced recovery](docs/WORKER-RECOVERY-DESIGN.md); commit interrupted-attempt retries through the outbox even while Redis is down
- [x] Test worker crash and pause/resume during Redis outage; verify repeated HTTP calls use a stable receiver idempotency key
- [x] Define/test receipt bootstrap for legacy published events; same event/attempt, normal worker duplicate guards
- [ ] Define safe Redis/outbox retention and cleanup of old PEL remnants/tombstones
- [x] [Durable completion/failure webhooks](docs/WEBHOOK-DELIVERY.md): atomic notification creation, bounded sends, persisted retries/attempts, crash recovery, inspection and exhausted-delivery replay
- [ ] Sign webhooks, add per-destination limits and safe delivery-history retention; scoped replay and platform destination authorization are implemented
- [x] Add [submission idempotency](docs/SUBMISSION-IDEMPOTENCY.md): application-scoped keys, immutable original fingerprints, database uniqueness, replay/current-state responses and conflicts
- [x] Forward idempotency headers through the dashboard proxy and retain keys for unchanged form retries; test concurrency, rollback and authorization
- [x] Add [durable job retries](docs/JOB-RETRIES.md): failure classification, backoff/jitter, bounded Retry-After, next due time, atomic attempt history and recovery integration
- [x] Show retry timing and bounded execution history in the dashboard; test early-delivery guards, cancellation, rollback and scoped history
- [ ] Define explicit zero-retry creation semantics without breaking existing submission-idempotency contracts; add controlled manual job replay
- [ ] Evaluate a per-destination circuit breaker after measuring failures across many jobs
- [ ] Test KEDA scale-up/down under load with bounded execution slots and recovery
- [ ] Define workload and latency/recovery objectives; benchmark sustained load, bursts, and replica scaling before claiming heavy-load capacity
- [x] Configure [persistent storage](docs/PERSISTENCE.md): Compose named volumes, PostgreSQL/Redis StatefulSets and retained PVCs, Redis AOF, store startup/readiness checks, and backup/cutover/restore instructions
- [x] Validate disposable Compose store replacement, SIGKILL/recreation, down/up, and PostgreSQL dump/restore; validate Kubernetes resource schemas
- [ ] Validate Kubernetes pod replacement reuses PVCs; test node-loss behavior and measure restore objectives
- [ ] Automate off-host PostgreSQL backups and recurring restore drills; select production storage/HA strategy
- [ ] Liveness and Readiness probes on all deployments
- [ ] Namespace isolation — move all resources to a dedicated `job-scheduler` namespace
- [ ] NetworkPolicy — restrict pod-to-pod traffic
- [ ] SSE endpoint — upgrade 5s polling to server-sent events push
- [ ] Ingress — expose `dashboard.scheduler.local` via nginx-ingress in kind
- [ ] Retry job — needs `POST /jobs/{id}/retry` endpoint
- [ ] scheduler-service — cron scheduling, priority queues, rate limiting, job dependency chains
