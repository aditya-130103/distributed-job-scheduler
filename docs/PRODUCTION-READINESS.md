# Production readiness work plan

This is the planned production-readiness scope, not a record of completed implementation. Cron, priorities, dependencies and custom handlers remain deferred. Backup automation, new restore drills and external backup storage are also deferred for a separate discussion. The repository TODO and Brain checklist remain the source of completion status. A manifest is configured when it renders; an operational guarantee is checked only after the corresponding live test passes.

## Delivery order

| Area | Change | Acceptance |
| --- | --- | --- |
| Isolation | Dedicated namespaces, restricted application pods, default-deny policies and explicit service paths | Allowed calls work; an unrelated pod cannot reach PostgreSQL/Redis or private metrics; disallowed worker egress fails with a policy-enforcing CNI |
| Release configuration | Kustomize local/hosted profiles, immutable release tags and migration-first deployment | Both profiles render; fresh install and upgrade succeed; missing hosted secrets/configuration fail before rollout |
| Store connections | Configurable database pool limits and verified TLS for hosted stores | Maximum replicas fit the connection budget; certificate verification succeeds for trusted servers and rejects invalid peers |
| Access | Local HTTPS ingress, DNS and a persistent OIDC provider | Real browser login, secure session cookie and logout through ingress; no seeded business identities in the presentation platform |
| Observability | Active slots, due backlog age, pool use, alerts and retained structured logs | Metrics distinguish due work from intentional delay; alerts evaluate; a lifecycle event can be found centrally |
| Persistence | Validate PostgreSQL/Redis pod replacement using existing PVCs | Replacement pods reuse the same volumes and preserve test records/queue state |
| Scaling | Controlled arrivals, bursts, slow receivers and failures; KEDA and fixed worker counts | Reconcile every accepted job; measure latency, throughput, resource/pool use and recovery; publish reproducible results |
| Release checks | Automated container/browser fault scenarios, image builds and dependency/image scanning | Checks run from a clean checkout and in CI; failures block the corresponding release check |
| Remaining runtime safeguards | Bounded error backoff, safe retention and explicit operational limits | Tests cover concurrency, protected work, interruption and boundary conditions |

No backup service or S3 destination is part of this active pass. Revisit backup automation, local/off-host restore drills, node/disk-loss recovery objectives and hosted HA/storage choice later. Existing volumes remain the runtime storage. Credentials and signing roots stay outside Git. Deferred work stays unchecked in TODO; completing this pass will not establish disaster-recovery readiness.

## Network boundary

```mermaid
flowchart LR
    Browser -->|HTTPS| Ingress
    Ingress --> Frontend
    Ingress --> Identity[OIDC provider]
    Frontend -->|HTTP 3001| API
    API --> PostgreSQL
    API --> Redis
    API -->|Verified HTTPS| Identity
    Worker --> PostgreSQL
    Worker --> Redis
    Notifier --> PostgreSQL
    Worker -->|Explicitly approved destinations| Receivers
    Notifier -->|Explicitly approved destinations| Receivers
    Migration[Migration / maintenance jobs] --> PostgreSQL
    KEDA -->|Queue metric| Redis
    Monitoring -->|Private metrics| API
    Monitoring -->|Private metrics| Worker
    Monitoring -->|Private metrics| Notifier
```

Everything else is denied by default, including arbitrary outbound calls. DNS is allowed only to cluster DNS. Platform operators own namespace labels, workload labels and policy changes; team membership does not grant Kubernetes write access. An HTTP destination needs both the application's approved-origin/CIDR configuration and an explicit network allowance. NetworkPolicy does not validate HTTP hostnames or signatures; these controls serve different purposes.

Network validation will require a CNI that enforces policies; the existing training cluster uses kindnet and cannot establish that guarantee. Plan an isolated validation environment. Local-path PVCs survive pod replacement but remain tied to a node; they do not provide node-independent storage or HA.

## Database connection budget

Connection limits must be per process, not derived from the host CPU count. Count maximum replicas, surge pods, notifier/API replicas, migration/maintenance clients and operator headroom before setting the PostgreSQL limit. Start with bounded pools, observe acquisition delays and connection use, and tune from load results. Hosted PostgreSQL uses certificate and hostname verification; local unencrypted connections are an explicit profile setting.

## Release sequence

```mermaid
flowchart TD
    A[Build and test versioned images] --> B[Render chosen deployment profile]
    B --> C[Verify secrets, destination rules and store readiness]
    C --> D[Run one versioned migration Job]
    D -->|Success| E[Roll out compatible application images]
    D -->|Failure| F[Stop; inspect migration state]
    E --> G[Wait for readiness and verify application flow]
    G --> H[Enable or validate autoscaling and monitoring]
```

Migrations must remain compatible while old/new application pods overlap. A failed migration must never be bypassed by marking the schema clean blindly. Data backups and signing-root recovery are separate from rolling back an application image.
