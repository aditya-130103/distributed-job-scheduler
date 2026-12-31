# Application health and safe termination

Kubernetes needs different answers to three questions: has the process started, can it serve useful work, and is it still responsive? A dependency outage should remove readiness without repeatedly restarting every application pod. A rollout should stop admission before interrupting active work.

## Probe contract

| Probe | Meaning | Failure response |
| --- | --- | --- |
| `/startupz` | Configuration, required schema, listeners and processing loops initialized | Allow up to 60 seconds before restarting an unresponsive startup; invalid configuration exits immediately |
| `/livez` | The process can answer HTTP | Restart after sustained failure; never query PostgreSQL, Redis or job destinations here |
| `/readyz` | Started, not draining, required dependencies reachable within one shared second | Remove from Service endpoints / mark unready; do not restart just for a dependency outage |

All Go probes share the existing private metrics listener: API `9090`, worker/notifier `9091`. They return generic status text and no credentials or dependency errors. Do not route these ports through public ingress. Listener binding is part of startup; unexpected listener failure triggers orderly process shutdown.

| Service | Readiness dependencies | Reason |
| --- | --- | --- |
| API | PostgreSQL | A successful submission commits job + outbox together. Redis may be down while durable submissions continue. |
| Worker | PostgreSQL and Redis | Execution requires authoritative database ownership and queue delivery. |
| Notifier | PostgreSQL | Callback obligations and claims live in PostgreSQL; Redis is not involved. |
| Dashboard | Next.js `/healthz` responds | The frontend can render login/error states during an API or identity-provider outage. |

Liveness establishes a responsive HTTP process, not proof that every goroutine is making progress. Queue age, failed renewals and callback backlog need separate monitoring. Full worker slots and open destination circuits are normal operating states, not failed probes. A worker's readiness flag does not itself stop Redis consumption: the bounded consumer and database claims still govern work admission. Compose reports health but does not automatically restart a merely unhealthy container.

## Shutdown flow

```mermaid
flowchart TD
    A[SIGTERM or listener failure] --> B[Mark unready and log service.draining]
    B --> C{Service}
    C -->|API| D[Reject new HTTP requests; stop background acquisition]
    C -->|Worker / notifier| E[Cancel fetch / claim context]
    D --> F[Wait up to 10 seconds for admitted HTTP requests]
    E --> G[Keep active work context alive for up to 20 seconds]
    G --> H{Finished?}
    H -->|No| I[Cancel active work; allow 6 seconds to settle]
    H -->|Yes| J[Close private HTTP listener and connections]
    I --> J
    F --> J
    J --> K[Exit; durable leases/outbox recover unfinished work]
```

API shutdown closes its public listener and rejects any new request racing endpoint removal with `503` and `Retry-After: 1`. Requests admitted before drain can complete. Background dispatch/recovery stops acquiring work immediately; an uncertain publication is recovered from durable state. Clients retry ambiguous submissions with the same application-scoped idempotency key.

Workers already use separate fetch and execution contexts. A Redis read returning concurrently with shutdown is already-admitted work and may drain. The notifier now uses the same separation: stop new PostgreSQL claims, let committed claims send and persist their result. A claim racing cancellation may commit or remain uncertain; its lease provides recovery.

The 20-second drain is a deployment budget, not the job timeout. A longer task may be interrupted during rollout. Worker cancellation leaves execution ownership for lease-expiry recovery; notifier cancellation attempts a bounded outcome write, otherwise claim expiry recovers it. External effects remain at least once: receiving applications must deduplicate by stable job/event identity.

| Budget | Duration | Why |
| --- | --- | --- |
| API request drain | 10 seconds | Allow ordinary requests to finish, then cancel remaining connections |
| Worker / notifier drain | 20 seconds | Allow short active jobs/callbacks to finish without spending a retry |
| Cancellation settlement | 6 seconds | Includes notifier's independent 5-second result transaction |
| Private listener shutdown | 2 seconds | Bound probe/metrics connection cleanup |
| Process shutdown ceiling | 35 seconds | Exit even if a connection-pool close or a goroutine does not settle |
| Kubernetes / Compose grace | 40 seconds | Leave margin before runtime SIGKILL |

Kubernetes uses a rolling update with zero unavailable replicas, one surge replica and a short ready period before retiring the old pod. This requires spare cluster resources and compatible schema changes. There is no unauthenticated drain endpoint or fixed preStop sleep. Endpoint removal and SIGTERM can race; rejecting new requests and client retries handle that boundary. Abrupt node loss or SIGKILL cannot drain and still depends on lease/outbox recovery.

The dashboard uses Next.js's built-in signal handling and the same 40-second runtime grace. Its health route bypasses login and does not call the API or Keycloak.

## Rollout

This change needs no new migration or credentials; the existing schema through `000014` and callback root configuration still apply. Rebuild the API, worker, notifier and dashboard images, and deploy those images together with the updated probe/grace settings. An older image without these routes will fail the new probes. Keep PostgreSQL and Redis available during planned application replacement so active work can finish its outcome writes.

Use a new image tag for Kubernetes and wait for rollout status. Compose application recreation uses the configured 40-second stop grace. Preserve existing store volumes and platform environment files. A full stack shutdown or infrastructure outage can still interrupt work; recovery remains part of the contract.

## Validation

Run `test/check.sh --integration` against disposable PostgreSQL/Redis and dashboard lint/build. Health tests cover startup, bounded dependency checks, dependency-independent liveness, draining admission and listener conflicts. Notifier tests distinguish successful drain from forced cancellation and verify that queued deliveries remain unclaimed.

Live deployment checks must use disposable stores and an isolated Kubernetes namespace. Check all application probes, PostgreSQL/Redis outage and recovery, active work during SIGTERM, bounded cancellation, rollout availability and listener failure. Do not use presentation users, teams, jobs or volumes as fixtures. Record passed scenarios separately from remaining deployment work in [TODO](../TODO.md).

Validated behavior:

| Check | Result |
| --- | --- |
| Eight Go modules | PostgreSQL/Redis integration tests, race detection and vet pass, including probe state/deadline/concurrency and notifier admission/drain tests |
| Dashboard and images | Lint, production build and all four application image builds pass; all three Compose profiles validate |
| Container Redis outage | Only worker readiness fails; API accepts a durable submission that completes after Redis recovers |
| Container PostgreSQL outage | Backend readiness fails while startup/liveness remain successful; readiness recovers when PostgreSQL resumes |
| Container graceful SIGTERM | Worker job and callback finish; queued work stays unclaimed until replacement; normal exits occur within runtime grace |
| Container drain deadline | Worker cancellation leaves a recoverable lease and completes after recovery; notifier cancellation persists a retry and replacement delivers |
| Listener conflict | Startup fails instead of running without a usable listener |
| Kubernetes probes | All four applications become Ready using the checked-in probe/grace/rollout settings in an isolated kind namespace |
| Kubernetes store outages | Removing fixture Service endpoints and closing existing clients changes the expected Ready conditions; no application restarts over more than three liveness periods; restoring access restores readiness |
| Kubernetes pod termination | Scaling worker/notifier to zero drains the active job/callback before deletion; replacement pods become Ready |
| Kubernetes rolling API restart | A ready Service endpoint remains present in sampled checks throughout the rollout |

Kubernetes validation used disposable stores and test-only identities/destinations. It did not test PVC replacement, node loss, ingress/OIDC, KEDA autoscaling or sustained traffic capacity. The runtime fault harness is a local validation artifact; automating these scenarios as release checks remains open under S16.

Health probes do not complete namespace/NetworkPolicy isolation, hosted ingress/TLS/OIDC, autoscaling/load validation, image release packaging or backup/restore drills. Those remain separate deployment tasks.
