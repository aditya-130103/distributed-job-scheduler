# KEDA: scaling workers from Redis Streams backlog

Workers fetch a message only when an execution slot is free. CPU usage does not reliably describe the waiting work, especially for HTTP jobs. The Redis Streams consumer group's **unread lag** provides a signal for that backlog.

The repository targets KEDA 2.21 and Redis 7. The `lagCount` configuration was checked against the [KEDA 2.21 Redis Streams documentation](https://keda.sh/docs/2.21/scalers/redis-streams/); the pinned local addon installs 2.21.2. Reproducible checks and measurement status are in [load validation](LOAD-VALIDATION.md).

## How scaling works

KEDA watches a `ScaledObject` and manages an HPA for the worker Deployment. Its metrics API exposes Redis consumer-group lag as an external metric; the HPA uses that metric to adjust replica count.

```text
Redis stream: jobs, consumer group: workers
                ↓
XINFO GROUPS: unread consumer-group lag
                ↓
KEDA exposes external.metrics.k8s.io
                ↓
HPA compares backlog with target of 10 per replica
                ↓
worker-service scales between 1 and 5 replicas
```

`XINFO GROUPS jobs` reports unread lag. `XPENDING jobs workers` reports entries already delivered but not acknowledged. With eight execution slots per worker, fetching is bounded: pending entries mostly describe active executions and abandoned deliveries, so pending count alone would hide the unread backlog. Lag does not measure the remaining execution time of jobs already running.

## Configuration

The source is [scaled-object.yaml](../k8s/keda/scaled-object.yaml):

```yaml
apiVersion: keda.sh/v1alpha1
kind: ScaledObject
metadata:
  name: worker-service-scaled-object
spec:
  scaleTargetRef:
    apiVersion: apps/v1
    kind: Deployment
    name: worker-service
  minReplicaCount: 1
  maxReplicaCount: 5
  triggers:
    - type: redis-streams
      metadata:
        address: redis.scheduler.svc.cluster.local:6379
        stream: jobs
        consumerGroup: workers
        lagCount: "10"
        activationLagCount: "0"
```

The approximate target is `ceil(unreadLag / 10)`, bounded by the minimum and maximum replicas. For example, lag 20 targets two replicas and lag 50 targets five. Actual changes also depend on metric availability, HPA tolerance, stabilization windows, and controller timing. Scaling is not instantaneous.

HPA reconciliation and its stabilization policy govern scaling between one and five workers. KEDA's cooldown applies to scaling to zero, so this profile omits it. An explicit polling interval is also unnecessary here because metric caching and scaling to zero are disabled.

## Operational decisions

- **Consumer-group lag:** `lagCount` requires Redis 7. Keep this signal aligned with the bounded consumer implementation.
- **One initial worker:** workers create the stream and consumer group at startup. Keeping one replica avoids a fresh-install bootstrap dependency on a group that does not yet exist. Redis consumer groups persist after all workers disconnect; connections do not control their lifetime. Scaling to zero could be introduced after provisioning the group independently and testing activation.
- **One autoscaling owner:** the repository also contains a CPU HPA example. Do not apply it to the same Deployment alongside the KEDA-managed HPA. Remove or deliberately transfer ownership of an existing HPA before enabling KEDA.
- **Redis address:** the fully qualified service name identifies Redis in the `scheduler` namespace even when KEDA runs in another namespace. Change it when deploying Redis elsewhere.
- **Credentials:** the current development Redis has no authentication. For authenticated Redis, use `TriggerAuthentication` with a Kubernetes Secret rather than adding a password to this file.

## Verify before relying on autoscaling

Inspect `XINFO GROUPS jobs`, the ScaledObject conditions, and the generated HPA metrics while submitting a controlled workload. Confirm that unread lag grows when execution slots are full and decreases as workers complete jobs. Validate replica changes under load, including long-running tasks and termination during scale-down.

Worker shutdown allows 20 seconds to drain while active execution leases renew. Uncommitted leased executions become eligible for bounded retry/failure recovery after expiry; legacy unleased running rows need manual investigation. A falling unread lag does not mean every execution has finished. Native-process tests cover the lease protocol, and the platform release checks exercise Kubernetes interruption and autoscaling; see [worker recovery](WORKER-RECOVERY-DESIGN.md) and [durable dispatch limits](DURABLE-DISPATCH.md).

## Related components

| Component | Purpose |
|---|---|
| metrics-server | Exposes pod CPU/memory through `metrics.k8s.io` for resource-based HPA |
| KEDA operator | Reconciles ScaledObjects and their HPAs |
| KEDA metrics API server | Serves scaler metrics through `external.metrics.k8s.io` |
| KEDA admission webhook | Validates KEDA resources |
| ScaledJob | Alternative for creating Kubernetes Jobs instead of scaling long-running worker Deployments |
| TriggerAuthentication / ClusterTriggerAuthentication | References credentials for scalers within a namespace or across namespaces |

## Repeatable local installation

Use dev/k8s.py addons with the chosen cluster and namespace. It installs KEDA into scheduler-system and adjusts the Redis service address to the application namespace. NetworkPolicy permits only its operator to query Redis. The worker HPA has a 60-second scale-down stabilization window and removes at most one replica every 30 seconds; this limits churn while shutdown drains work. Hosted TLS/authenticated Redis needs a matching TriggerAuthentication and verified TLS scaler configuration; the local no-auth trigger must not be copied unchanged.
