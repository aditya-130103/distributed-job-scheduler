# Documentation map

Use this page to distinguish current operating guidance from design detail and
validation evidence. All documents describe the current schema unless a section is
explicitly titled as an upgrade from an older release.

## Start here

| Goal | Document |
| --- | --- |
| Run the persistent Compose platform | [Local platform](LOCAL-PLATFORM.md) |
| Deploy to Kubernetes | [Kubernetes deployment](KUBERNETES.md) |
| Understand the end-to-end job flow | [Architecture](ARCHITECTURE.md) |
| Operate metrics, alerts and logs | [Operations](OPERATIONS.md) |
| See tested behavior and current limits | [Production readiness](PRODUCTION-READINESS.md) and [load validation](LOAD-VALIDATION.md) |
| See open work | [Repository TODO](../TODO.md) |

## Current design contracts

| Area | Documents |
| --- | --- |
| Dispatch and recovery | [Durable dispatch](DURABLE-DISPATCH.md), [Redis recovery](REDIS-RECOVERY-DESIGN.md), [worker recovery](WORKER-RECOVERY-DESIGN.md) |
| Attempts and retry control | [Job retries](JOB-RETRIES.md), [circuit breakers](CIRCUIT-BREAKERS.md), [submission idempotency](SUBMISSION-IDEMPOTENCY.md) |
| Notifications | [Webhook delivery](WEBHOOK-DELIVERY.md), [callback signing](CALLBACK-SIGNING.md) |
| Identity and authorization | [Team access design](TEAM-ACCESS-DESIGN.md), [team access operation](TEAM-ACCESS.md), [platform onboarding](PLATFORM-ONBOARDING.md) |
| Execution safety | [Execution policy](EXECUTION-POLICY.md), [stream cleanup](STREAM-CLEANUP.md) |
| Runtime behavior | [Health and shutdown](DEPLOYMENT-HEALTH.md), [persistence](PERSISTENCE.md), [KEDA](KEDA.md) |
| Observability contracts | [Lifecycle metrics](LIFECYCLE-METRICS.md), [support logging](SUPPORT-LOGGING.md) |

## Focused infrastructure notes

- [Ingress and network flow](INGRESS-NETWORKING.md) explains the current
  Traefik/HTTPS/Calico path.
- [Kubernetes resource metrics](METRICS-SERVER.md) explains Metrics Server and its
  relationship to KEDA.
- [Prometheus and Grafana](PROMETHEUS-GRAFANA.md) explains the selected lightweight
  stack and optional dashboard.

## Evidence boundaries

The repository has live local evidence for HTTPS/OIDC, Calico isolation, PVC pod
replacement, Redis loss, worker interruption, private observability and fixed/KEDA
load. It does not claim provider-specific hosting, multi-host HA, disaster recovery,
off-host backups or sustained-load SLOs. Those items remain visible in the TODO.
