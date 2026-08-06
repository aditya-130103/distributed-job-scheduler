# KEDA — Why, What, and How

## Why we need it

CPU-based HPA is a bad proxy metric for a job queue. Workers can be idle (low CPU) while 100 jobs sit in the Redis stream waiting. KEDA solves this by scaling workers based on the **actual Redis queue depth** — the real signal for how much work is pending.

Without KEDA:
- HPA scales based on CPU → workers might be at 10% CPU but queue has 500 jobs
- No way to scale to zero when queue is empty (CPU HPA min is always ≥1)

With KEDA:
- HPA scales based on Redis pending message count → directly tied to work waiting
- Workers scale up the moment jobs arrive, down after queue drains

---

## How KEDA works

KEDA is a Kubernetes **operator** — it watches custom resources (ScaledObject) and manages HPAs on your behalf.

```
You apply ScaledObject
      ↓
KEDA operator sees it → creates keda-hpa-worker-service-scaled-object
      ↓
Every 30s: KEDA metrics-apiserver polls Redis XPENDING jobs workers
      ↓
Serves pending count via external.metrics.k8s.io API
      ↓
HPA reads: current=50 pending, target=10 per replica
calculates: 50/10 = 5 replicas needed
      ↓
HPA scales worker-service from 1 → 5 pods
      ↓
Queue drains → pending=0 → after 300s cooldown → scales back to 1
```

---

## How KEDA differs from metrics-server

Both follow the same pattern — ServiceAccount, ClusterRole, Deployment, Service, APIService. The difference is the API group they register and what they serve:

| | metrics-server | KEDA metrics-apiserver |
|---|---|---|
| Registers | `metrics.k8s.io` | `external.metrics.k8s.io` |
| Data source | kubelet `/stats/summary` | Redis XPENDING |
| Used by HPA when | `type: Resource` | `type: External` |
| Metric | CPU/memory of pods | pending messages in stream |

KEDA also installs **CRDs** — custom resource types that metrics-server didn't need:
- `ScaledObject` — defines what to scale and what trigger to use
- `ScaledJob` — scales Kubernetes Jobs (not Deployments)
- `TriggerAuthentication` — stores credentials for scalers (e.g. Redis password)
- `ClusterTriggerAuthentication` — same but cluster-scoped

---

## What got installed

```
keda namespace:
  keda-operator            → controller — watches ScaledObject CRDs, manages HPAs
  keda-metrics-apiserver   → extension API server — polls Redis, serves external.metrics.k8s.io
  keda-admission           → validating webhook — validates ScaledObject YAML on apply
```

Each has its own Service because each needs to be reachable:
- `keda-metrics-apiserver:443` → HPA calls this via `external.metrics.k8s.io`
- `keda-admission:443` → API server calls this to validate ScaledObjects
- `keda-operator:9666` → gRPC metrics endpoint

---

## The ScaledObject we wrote

```yaml
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: worker-service-scaled-object
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: worker-service        # what to scale

  pollingInterval:  30          # check Redis every 30s
  cooldownPeriod:   300         # wait 5min before scaling down
  minReplicaCount:  1           # always keep 1 worker (keeps consumer group alive)
  maxReplicaCount:  5           # never exceed 5 workers

  triggers:
    - type: redis-streams       # Redis Streams scaler (not redis list)
      metadata:
        address: redis.default.svc.cluster.local:6379  # FQDN — KEDA is in keda ns
        stream: jobs            # which stream to watch
        consumerGroup: workers  # which consumer group's pending count to read
        pendingEntriesCount: "10"  # 1 replica per 10 pending messages
```

**Scaling math:** `replicas = ceil(pendingCount / pendingEntriesCount)`
- 0 pending → 1 replica (minReplicaCount floor)
- 10 pending → 1 replica
- 20 pending → 2 replicas
- 50 pending → 5 replicas (maxReplicaCount ceiling)

---

## Key decisions and why

**`type: redis-streams` not `type: redis`**
`type: redis` is for Redis Lists. `type: redis-streams` is for Redis Streams (XADD/XREADGROUP). Wrong type gives "missing required parameter listName" error.

**`address: redis.default.svc.cluster.local:6379` not `redis:6379`**
KEDA runs in the `keda` namespace. Short DNS names like `redis` only resolve within the same namespace. Full FQDN format: `<service>.<namespace>.svc.cluster.local`.

**`minReplicaCount: 1` not `idleReplicaCount: 0`**
Setting `idleReplicaCount: 0` scales workers to zero when queue is empty. But the Redis consumer group only exists while at least one worker is connected — if all workers are gone, KEDA can't read XPENDING and shows `<unknown>` metrics. Always keep min 1 worker alive.

**Why we deleted the CPU HPA before applying ScaledObject**
KEDA creates and manages its own HPA. If an existing HPA already targets the same Deployment, there's a conflict. Delete the old one first, or use the `transfer-hpa-ownership` annotations.

---

## Other CRDs installed by KEDA

### ScaledJob (`scaledjobs.keda.sh`)
Scales Kubernetes **Jobs** (not Deployments) based on queue depth. Instead of keeping long-running worker pods and feeding them messages, ScaledJob creates a fresh Job pod per batch of messages and terminates it when done. Useful for batch workloads where you want complete isolation per job run.

We use `ScaledObject` (scales a Deployment) because our worker-service is a long-running consumer that processes jobs continuously. ScaledJob would be overkill here.

---

### TriggerAuthentication (`triggerauthentications.keda.sh`)
Stores credentials that scalers need to connect to external systems — Redis password, Kafka credentials, AWS keys etc. Instead of putting secrets directly in the `ScaledObject`, you reference a `TriggerAuthentication` object that points to a Kubernetes Secret.

```
ScaledObject → references TriggerAuthentication → references Secret → contains password
```

Our Redis has no auth so we don't need this. You'd use it the moment you add a Redis password.

---

### ClusterTriggerAuthentication (`clustertriggerauthentications.keda.sh`)
Same as `TriggerAuthentication` but cluster-scoped — one set of credentials shared across all namespaces. Useful when multiple teams in different namespaces all need to connect to the same Redis or Kafka cluster. Avoids duplicating the same Secret + TriggerAuthentication in every namespace.

---

### CloudEventSource (`cloudeventsources.eventing.keda.sh`)
Part of KEDA Eventing — publishes scaling events (scale-up, scale-down, errors) to an external event sink like Azure Event Grid, HTTP endpoint, or Kafka topic. Lets you audit or react to scaling events outside the cluster.

Example: "whenever worker-service scales up, send an event to my Slack webhook."

---

### ClusterCloudEventSource (`clustercloudeventsources.eventing.keda.sh`)
Same as `CloudEventSource` but cluster-scoped — one event sink configuration shared across all namespaces.

---

## The eventing.keda.sh API group

KEDA registers two API groups:

| API group | Purpose |
|---|---|
| `keda.sh` | Core scaling — ScaledObject, ScaledJob, TriggerAuthentication |
| `eventing.keda.sh` | Event publishing — CloudEventSource, ClusterCloudEventSource |

`eventing.keda.sh` is a separate concern from scaling — it's about observability and event-driven reactions to scaling activity. We don't use it in this project but it's installed as part of the KEDA bundle.
