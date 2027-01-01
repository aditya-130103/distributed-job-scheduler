# Kubernetes deployment

The local and hosted profiles share the API, bounded workers, notifier, dashboard, restricted pods and default-deny networking. Local adds persistent PostgreSQL, Redis and Keycloak. Hosted expects operator-managed stores and an identity provider with verified TLS. Rendering a hosted profile does not prove a cloud deployment; live checks use kind.

## Layout and reasoning

| Path | Responsibility |
| --- | --- |
| k8s/base | Applications, service account, probes, limits and traffic boundaries |
| k8s/storage | Local PostgreSQL/Redis StatefulSets and retained PVCs |
| k8s/identity | Local Keycloak and its separate persistent database |
| k8s/overlays/local | Complete local platform |
| k8s/overlays/hosted | Application replicas and required external store/identity settings |
| k8s/jobs | Migration template, run before each application release |
| k8s/platform | HTTPS ingress controller |
| k8s/observability | Private Prometheus, alerts, Loki and bounded log shipping |
| k8s/keda | The single worker autoscaling owner |
| dev/k8s.py | Render, build/load, migration-first deployment and local addons |

Applications run as non-root, drop capabilities, use a read-only root filesystem and have no Kubernetes API token. Their namespace enforces restricted Pod Security. Controllers and node log collection live in scheduler-system; Fluent Bit needs read-only host logs and is an explicit operator-level exception.

## Local platform

Use Python 3, Docker-compatible containers, kind, kubectl, Helm and OpenSSL. Budget memory for the entire VM, including existing workloads. Four kind nodes and a second identity provider can exhaust a 4 GiB runtime while compiling images. Go builds bound compiler parallelism and memory.

For a new small cluster:

```bash
python3 dev/k8s.py bootstrap --namespace scheduler
python3 dev/k8s.py build --namespace scheduler --tag demo-1
python3 dev/k8s.py deploy --namespace scheduler --tag demo-1
python3 dev/k8s.py addons --namespace scheduler
```

Bootstrap installs pinned Calico so NetworkPolicies are enforced, and HTTPS ingress. It preserves your previous kubectl context and never deletes a cluster. Reuse a healthy cluster with a policy-enforcing CNI when available. To reuse an **empty** kindnet cluster, explicitly name it:

```bash
python3 dev/k8s.py bootstrap --cluster multi-node-cluster --namespace scheduler --adopt-empty-kindnet
python3 dev/k8s.py build --cluster multi-node-cluster --namespace scheduler --tag demo-1
python3 dev/k8s.py deploy --cluster multi-node-cluster --namespace scheduler --tag demo-1
```

Adoption refuses CNI replacement if application pods or PVCs exist. It replaces kindnet with Calico and restarts cluster DNS and the local storage provisioner to attach them to the new network. Do not use it for populated clusters. Existing clusters without ingress port mappings need a local tunnel:

```bash
kubectl --context kind-multi-node-cluster -n scheduler-system port-forward service/traefik 8443:443 8088:80 --address=127.0.0.1
```

Dashboard: <https://dashboard.scheduler.127.0.0.1.sslip.io:8443>. Identity administration: <https://identity.scheduler.127.0.0.1.sslip.io:8443>. Replace scheduler with the chosen namespace. These DNS names resolve to loopback. If your resolver blocks wildcard loopback DNS, map these exact names to 127.0.0.1 locally. Applications use the dashboard origin followed by /api/jobs and their scoped Bearer key; the proxy forwards authentication to Go.

The local CA is .local/k8s/ca/ca.crt. Trust it explicitly in your browser/profile or use curl --cacert. This is a local CA, not a publicly trusted certificate. The API verifies Keycloak over HTTPS using this CA. PostgreSQL uses verify-full, including hostname validation. Local Redis is private plaintext; hosted Redis requires verified TLS.

Secrets are generated once into private `.local/k8s/{namespace}/secrets.json` and Kubernetes Secrets. Existing credentials are not regenerated on upgrades. Keycloak's bootstrap username is admin; read its password privately from that file. Deployment seeds no employee, team, application or application key. Follow [onboarding](PLATFORM-ONBOARDING.md) and [team access](TEAM-ACCESS.md) to sign in, bootstrap the first platform administrator and create teams.

## Release sequence

```mermaid
flowchart TD
    Build[Build and scan versioned images] --> Render[Render profile and verify settings]
    Render --> Stores[Apply configuration and wait for stores]
    Stores --> Migration[Run release migration Job]
    Migration -->|Successful| Rollout[Roll out applications and wait for readiness]
    Migration -->|Failed| Stop[Stop application rollout and inspect migration]
    Rollout --> Check[Verify HTTPS and job lifecycle]
```

Use a new immutable tag for changed code. A successful migration Job for that tag is reused; an unsuccessful Job blocks release. Migration jobs have a five-minute deadline and do not blindly retry partially applied migrations. Never force the schema clean to hide failure. Preserve backward compatibility while old/new pods overlap; rolling back an image cannot undo a destructive schema change.

The production-check workflow builds and scans all five images, runs the real platform/browser/fault/load checks, and scans source dependencies. A pushed version tag beginning with v publishes the exact tested images to GHCR after the backend and dashboard checks also pass. Branch pushes run checks without publishing release images.

On a constrained local VM, build with --skip-load while its kind nodes are temporarily stopped, then restart those same containers and run dev/k8s.py load with the same cluster/tag. This separates compilation from operating the platform without deleting volumes.

Current schema: 000014. The CLI runs all pending migrations. Do not apply the application overlay manually before migration completion. Pre-ownership installations still need [staged data mapping](TEAM-ACCESS.md#existing-installation-staged-migration).

## Hosted deployment contract

Create the dedicated namespace and provision db-secret and scheduler-webhooks using your secret process. Optionally provide redis-auth and oidc-client. Supply actual nonsecret settings and reviewed egress policy:

```bash
python3 dev/k8s.py render --profile hosted --namespace scheduler \
  --image-prefix ghcr.io/your-org/scheduler --tag release-1 --settings /secure/settings.json
python3 dev/k8s.py deploy --profile hosted --context your-context --namespace scheduler \
  --image-prefix ghcr.io/your-org/scheduler --tag release-1 \
  --settings /secure/settings.json --network /secure/approved-egress.yaml
```

Settings include DB_HOST/PORT/NAME, REDIS_HOST/PORT, AUTH_PUBLIC_URL, OIDC_ISSUER_URL and OIDC_CLIENT_ID. DEPLOYMENT_ENV=hosted requires DB_SSLMODE=verify-full and REDIS_TLS=true. For private CAs, use --trust-secret and set DB_SSLROOTCERT / REDIS_CA_FILE to mounted files under /etc/scheduler/trust; ca.crt also supplies HTTPS trust. Invalid or missing CA files fail startup. There is no insecure-skip-verify option.

Install hosted ingress, real DNS and certificates separately. Configure the controller's namespace/pod selectors in the frontend policy, HTTPS dashboard routes, and the exact OIDC redirect URI. The local bootstrap controller is not automatically installed into hosted clusters. External stores and identity endpoints need explicit egress CIDRs/ports. Native NetworkPolicy cannot approve DNS names; address ranges or an egress gateway must match the destination.

HTTP jobs/callbacks need two independent approvals: EXECUTION_ALLOWED_DESTINATIONS validates origins and resolved IPs, and NetworkPolicy permits packets. Application keys and team ownership do not grant Kubernetes permission to change either boundary.

## Connection budget

Each API, worker and notifier defaults to eight PostgreSQL connections. Migration uses two; operator access uses one. A hosted peak with API 2+1 surge, notifier 2+1 surge and worker 5+1 surge is 12 processes × 8 = 96 connections, before migration and operator headroom. Provision at least 120 usable connections for this example, or reduce DB_MAX_CONNS/replica limits. PostgreSQL reserved connections are separate. Local has fewer API/notifier replicas and fits its default 100-connection ceiling.

Measure pool acquisition delays, cancelled acquisitions and acquired/limit ratio before changing limits. A bounded pool protects PostgreSQL; it does not make slow queries cheap. Redis outages affect worker readiness; API readiness depends on PostgreSQL so durable acceptance can continue.

Pool limits also do not immediately remove server connections left by a crashed pod. Local PostgreSQL enables TCP keepalive after 30 seconds, retries every 10 seconds up to three times, and bounds unacknowledged TCP traffic with a 60-second user timeout. The crash check verifies that the dead worker's sessions disappear. Hosted operators must configure and test equivalent database/pooler timeouts and retain connection headroom for failures and rollouts. These settings detect dead peers; they do not close healthy idle pool connections.

## Validation and limits

[test/platform](../test/platform) provides browser, TLS, network, PVC, Redis-loss, worker-interruption and load checks. It refuses namespaces other than scheduler-check. Fixtures never belong in the presentation namespace. See [load validation](LOAD-VALIDATION.md) and [operations](OPERATIONS.md).

PVC reuse proves pod-replacement persistence. Local-path volumes remain tied to a node; kind nodes share one host. Node/disk loss, off-host backup automation, restore objectives and hosted HA remain deferred. Cron, priorities and dependencies remain outside this pass.
