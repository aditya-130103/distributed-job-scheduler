# Distributed Job Scheduler — TODO

A checked item completes the action stated: configuring a manifest does not complete its live validation. Unchecked items remain open. The Brain improvement plan uses the same S01–S20 work areas and keeps historical findings separate from current checklists.

## Destination circuit breakers (S07/S08/S14)

Implemented and locally validated. See [design and validation](docs/CIRCUIT-BREAKERS.md). Application probes and graceful termination are also implemented and validated in containers and kind. The deployment pass adds namespace isolation, repeatable configuration, bounded store connections, observability and measured scaling. See the [active production-readiness plan](docs/PRODUCTION-READINESS.md). PostgreSQL retention remains open. Backup automation and new restore drills are deferred; existing persistence and completed validation remain in place.

- [x] Define circuit identity for approved destinations, with separate job and callback traffic; classify outage signals and define cooldown, half-open probes and maximum deferral age
- [x] Coordinate state and expiring probe ownership across worker/notifier replicas; define behavior when the coordination store is unavailable
- [x] Persist deferred jobs/callbacks without consuming an execution/delivery attempt merely because a circuit is open; preserve cancellation, due times and publication obligations
- [x] Expose circuit state, deferral reasons and bounded metrics; test isolation between destinations, restart, concurrent probes, probe-owner crash and receiver recovery
- [x] Validate healthy/outage behavior with two workers, two notifiers, restart and probe-owner pod termination
- [ ] Tune thresholds and coordination contention under sustained load; add configurable policies if needed

## Durable job lifecycle (S02–S05/S08)

Designs: [architecture](docs/ARCHITECTURE.md), [Redis recovery](docs/REDIS-RECOVERY-DESIGN.md), [worker recovery](docs/WORKER-RECOVERY-DESIGN.md), [job retries](docs/JOB-RETRIES.md).

- [x] Commit jobs and initial outbox events together; dispatch with bounded batches and safe multi-replica claims
- [x] Permit acceptance during Redis outages; retry publication without consuming an execution retry
- [x] Claim authoritative PostgreSQL attempts atomically; fence stale outcomes and arbitrate cancellation/edit races
- [x] Commit retry/DLQ events with outcomes; acknowledge Redis only after the required durable transition
- [x] Bound worker/notifier concurrency, enforce deadlines and drain active work during shutdown
- [x] Persist publication receipts, inspect current pending deliveries fairly, repair lost/abandoned deliveries and restore consumer groups
- [x] Renew execution leases and recover interrupted attempts through the outbox, including during Redis outages
- [x] Validate duplicate/stale delivery, Redis loss, worker crash and pause/resume; use stable receiver idempotency keys
- [x] Classify failures and persist backoff/jitter, bounded Retry-After, due times and atomic execution history; validate restart, early-delivery guards and rollback
- [ ] Define explicit zero-retry creation semantics without breaking existing submission-idempotency contracts
- [ ] Add authorized, auditable manual job replay with a defined execution generation; preserve original history
- [x] Bound circuit waiting to one hour since first deferral per job/callback replay
- [ ] Define a general maximum total job age beyond circuit waiting
- [x] Add bounded Redis stream retention, stale terminal tracking cleanup, missing-body handling and durable malformed-delivery quarantine; preserve outstanding work and other groups
- [ ] Define PostgreSQL outbox/job-attempt/quarantine retention and archive policy; measure cleanup throughput and protected-backlog growth
- [x] Add jitter to worker Redis-read error backoff
- [ ] If trusted shell is enabled, bound output and handle subprocess descendants; shell remains disabled by default

## Access, onboarding and isolation (S01)

Designs: [team access](docs/TEAM-ACCESS-DESIGN.md), [onboarding](docs/PLATFORM-ONBOARDING.md), [execution policy](docs/EXECUTION-POLICY.md).

- [x] Add team/application ownership, memberships, scoped application keys and explicit legacy-job mapping
- [x] Authenticate and scope job/notification operations; validate cross-team/application denial, revocation and membership removal
- [x] Integrate OIDC login, team/application selectors, role-aware actions and stale-request handling in the dashboard
- [x] Add explicit administrator bootstrap, administrator-created teams, owner-managed applications/members/keys, last-owner protection and atomic audit
- [x] Provide a persistent local Keycloak platform without seeded employees, teams or credentials
- [x] Disable shell by default, enforce approved HTTP/callback origins and DNS/IP checks, and refuse redirects/proxies at admission and execution
- [x] Show supported job types and approved origins in the dashboard; validate restrictions with isolated receivers
- [x] Enforce dedicated namespaces, restricted application pods and tested NetworkPolicies
- [ ] Validate provider-specific hosting boundaries; isolate custom-code execution if that capability is added
- [ ] Add invitation/directory automation, management-list pagination and platform-admin lifecycle UI when needed
- [ ] Add per-application destination approvals when needed; current approval remains platform operator configuration

## Callback delivery (S07)

Designs: [durable notifications](docs/WEBHOOK-DELIVERY.md), [callback signing](docs/CALLBACK-SIGNING.md).

- [x] Atomically create completion/final-failure notifications; persist bounded callback attempts, retry times and fenced crash recovery
- [x] Provide scoped delivery/history inspection and exhausted-callback replay without rerunning the job
- [x] Enforce platform destination policy and stable notification IDs for receiver deduplication
- [x] Sign callbacks with per-application keys; provide owner-managed staging/activation/overlap/revocation, protected root rotation and a verified Go receiver with durable deduplication
- [x] Validate missing-key deferral without spending attempts, tamper rejection, cross-application isolation, rotation, duplicate delivery after receiver/notifier restart, and dashboard secret clearing
- [ ] Add per-destination traffic limits and safe delivery/attempt retention
- [ ] Define cancellation-event semantics and add callback status/history/replay to the dashboard

## Application contract and dashboard (S09–S13/S17)

- [x] Add application-scoped submission idempotency, immutable original fingerprints and concurrent replay/conflict tests
- [x] Forward idempotency keys through the dashboard proxy and preserve keys for unchanged form retries
- [x] Provide scoped server-side cursor pagination, status filtering and summary queries
- [x] Use the authenticated same-origin proxy; show durable attempt history, failure reasons and earliest retry times
- [x] Document architecture, recovery, access, policy, migrations and the reproducible local platform
- [ ] Add API versioning/OpenAPI and richer HTTP method/header/body contracts with validation
- [ ] Add type/time filters and payload-light lists; measure pagination/summary query plans at realistic cardinality
- [x] Add a signed Go callback receiver example with transactional inbox and business-result writes
- [ ] Add a Go client and expand the consuming example to cover submission and execution
- [ ] Define registered-handler contracts and routing to compatible workers when custom handlers are needed
- [x] Share bounded PostgreSQL/Redis connection configuration; require verified TLS for hosted stores
- [ ] Improve domain/repository boundaries incrementally; module consolidation is a design choice
- [ ] Add optional SSE updates after measuring the existing bounded polling

## Observability, fairness and load (S14/S19/S20)

Guide: [support logging](docs/SUPPORT-LOGGING.md).

- [x] Add structured lifecycle logging and publication/recovery/lease metrics
- [x] Separate committed attempt outcomes, scheduled retries and terminal job outcomes, including recovery, cancellation and circuit-wait expiry
- [x] Measure returned executor-call duration separately from database/queue operations; correct Grafana rate units, replica aggregation and dashboard sample/unavailable labels
- [x] Measure active/available slots, ready backlog/overdue age and callback backlog separately from intentionally scheduled waits
- [x] Add bounded destination/circuit metrics, tested alert rules and private retained lifecycle logs
- [ ] Extend request/trace propagation and connect operator paging destinations when needed
- [ ] Define submission quotas, per-application concurrency/fairness and workload classes
- [x] Define controlled arrival/burst/slow-receiver workloads and measure latency and failure recovery
- [x] Compare one/two/four workers, record resource limits and bottlenecks, and reconcile every accepted job after each experiment
- [ ] Establish sustained-load SLOs and destination-outage capacity; tune from longer soak tests
- [x] Publish reproducible local scaling/recovery results with explicit capacity limits

## Deployment, storage and scaling (S06/S15)

Guides: [persistence and recovery](docs/PERSISTENCE.md), [application health and shutdown](docs/DEPLOYMENT-HEALTH.md).

- [x] Configure Compose named volumes, retained PostgreSQL/Redis PVCs, Redis AOF, store startup/readiness checks and backup/cutover/restore procedures
- [x] Validate disposable Compose store replacement, crash/recreation, down/up and PostgreSQL dump/restore; validate Kubernetes resource schemas
- [x] Configure KEDA for unread consumer-group lag and document one autoscaling owner
- [x] Provide an ingress/TLS manifest; live ingress installation is tracked below
- [x] Add application startup/readiness/liveness probes and validate drain-aware termination in containers and kind; verify dependency outages do not trigger cascading restarts
- [x] Validate worker/callback completion during Kubernetes scale-down and ready API endpoints during a rolling restart; validate forced cancellation and durable recovery in disposable containers
- [x] Move resources to a dedicated namespace and apply tested NetworkPolicies/security settings
- [x] Package local/hosted deployment configuration with release images and consistent migration procedures
- [x] Install and validate ingress/TLS, DNS and OIDC redirects in kind
- [x] Test KEDA scale-up/down, worker disruption and database pool limits at maximum replicas
- [x] Validate PostgreSQL/Redis pod replacement reuses existing Kubernetes PVCs and preserves data
- [ ] **Deferred:** new local/off-host backup automation, S3-compatible destination selection and recurring restore drills
- [ ] **Deferred with disaster recovery:** exercise node/disk loss, measure restore objectives and select hosted storage/HA strategy

## Release checks (S16)

- [x] Run required PostgreSQL/Redis integration fixtures, race tests and vet in CI
- [x] Run dashboard lint and production build in CI
- [x] Validate auth, management, retry and recovery behavior with disposable runtime/browser scenarios
- [x] Automate repeatable container/browser fault scenarios as release checks
- [x] Add image builds and dependency/container checks to the release pipeline
- [x] Confirm the complete platform workflow passes on a clean CI runner, including browser, isolation, recovery, observability and scaling checks

## Later scheduling features (S18/S19)

- [ ] Schedule the first execution at a requested time; this is separate from implemented delayed retries
- [ ] Add cron/time zones, misfire/overlap policy, pause/resume and unique occurrence IDs
- [ ] Add priorities with starvation prevention and job dependencies when demanded by applications
- [ ] Introduce a separate scheduler service only if scheduling needs an independent lifecycle or scaling boundary
