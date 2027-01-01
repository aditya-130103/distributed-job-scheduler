# Kubernetes resource metrics

Metrics Server supplies recent pod and node CPU/memory through the Kubernetes
Metrics API. It enables `kubectl top` and provides resource samples to the load
validation tools. Worker autoscaling does **not** use CPU in the selected
deployment; KEDA scales from Redis consumer-group lag.

## Current installation

The manifests under `k8s/monitoring/` install Metrics Server in `kube-system`:

| Resource | Purpose |
| --- | --- |
| ServiceAccount | Runtime identity with no application credentials |
| ClusterRole / binding | Read node/pod metrics and extension authentication data |
| Deployment | Pinned Metrics Server with bounded resources |
| Service | Internal endpoint for the aggregation layer |
| APIService | Registers `metrics.k8s.io/v1beta1` |

The kind-specific deployment uses node InternalIP addresses and permits the
self-signed kubelet certificates used by kind:

```yaml
args:
  - --secure-port=10250
  - --kubelet-preferred-address-types=InternalIP
  - --kubelet-insecure-tls
  - --metric-resolution=15s
```

Do not copy the insecure kubelet setting into a hosted environment without a
security review. Prefer valid kubelet certificates there.

## Verify and troubleshoot

```bash
kubectl get apiservice v1beta1.metrics.k8s.io
kubectl top nodes
kubectl -n scheduler top pods
kubectl -n kube-system logs deployment/metrics-server
```

Fresh pods may not have samples immediately because Metrics Server reports cached
point-in-time values. Missing short-lived samples in a load run are not proof of
zero resource use. Prometheus provides retained application metrics; Metrics
Server does not.

If the APIService is unavailable, check the deployment, Service endpoints, RBAC
and kubelet reachability. A 403 from the kubelet is an authentication/RBAC issue;
an unknown startup flag indicates manifest/image version drift. The current image
is pinned in `k8s/monitoring/metrics-deployment.yaml`.
