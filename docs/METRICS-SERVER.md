# Metrics Server — Why, What, and How

## Why we need it

HPA watches CPU/memory of pods and adjusts replica count. But HPA doesn't collect metrics itself — it calls the Kubernetes Metrics API (`metrics.k8s.io`) to ask "what is the current CPU of worker pods?"

That API has no data unless something is feeding it. **metrics-server** is that something — it scrapes CPU/memory from every node's kubelet and serves it via the Metrics API.

Without metrics-server:
- `kubectl top pods` → no data
- HPA shows `cpu: <unknown>/50%` → never scales

---

## How metrics-server works

```
metrics-server pod
    → scrapes kubelet on each node (port 10250)
    → reads CPU/memory stats for all containers
    → serves them via metrics.k8s.io API
            ↓
HPA controller calls metrics.k8s.io
    → gets current CPU of worker pods
    → compares against target (50%)
    → adjusts worker-service replicas
```

---

## Resources we create and why

### 1. ServiceAccount (`service-account.yaml`)
**Namespace:** `kube-system` — metrics-server is cluster infrastructure, not app code.

Gives the metrics-server pod an identity to authenticate with the API server. Kubernetes auto-mounts a JWT token into the pod. Without this, the API server rejects all requests from the pod.

```
metrics-server pod → uses mounted token → authenticates to API server
```

---

### 2. ClusterRole + ClusterRoleBinding (`cluster-role-and-binding.yaml`)

**Why ClusterRole and not Role:**
Nodes (`nodes`, `nodes/metrics`) are cluster-scoped — they have no namespace. Only ClusterRole can grant access to them.

**What permissions are needed:**

| apiGroup | Resource | Verbs | Why |
|---|---|---|---|
| `""` (core) | `nodes`, `pods`, `nodes/stats`, `nodes/metrics` | get, list, watch | Discover nodes/pods + scrape kubelet `/stats/summary` |
| `metrics.k8s.io` | `nodes`, `pods` | get, list, watch | Serve CPU/memory via metrics API |
| `""` (core) | `configmaps` (only `extension-apiserver-authentication`) | get, list, watch | Read CA cert to authenticate incoming requests from API server |
| `authorization.k8s.io` | `subjectaccessreviews` | create | Authorize callers (HPA, kubectl) before serving metrics |

**ClusterRoleBinding** wires the ClusterRole to the ServiceAccount:
```
metrics-server ServiceAccount → ClusterRoleBinding → ClusterRole (permissions)
```

**Key rules:**
- `subjects[].apiGroup` is `""` for ServiceAccount — ServiceAccounts are in the core group (`apiVersion: v1` has no group prefix). If `apiVersion` is just a version like `v1`, the apiGroup is always `""`
- `resourceNames: ["extension-apiserver-authentication"]` — locks the configmap permission to only that specific ConfigMap, not all configmaps

---

### 3. Deployment (`metrics-deployment.yaml`)
Runs the actual metrics-server binary. Key args:
- `--kubelet-insecure-tls` — required for kind (kind uses self-signed kubelet certs)
- `--kubelet-preferred-address-types=InternalIP` — use node IP only (kind nodes have no DNS, ExternalIP/Hostname don't work)
- `--metric-resolution=15s` — scrape interval
- `--kubelet-timeout` is NOT a valid flag in v0.7.2 — removed in newer versions, causes panic on startup

Must reference `serviceAccountName: metrics-server` so the pod gets the mounted JWT token.
Must be in `namespace: kube-system`.
Must have resource requests/limits — without them the pod triggers a "noisy neighbor" warning.

---

### 4. Service (`metrics-service.yaml`)
Exposes metrics-server inside the cluster so the API aggregation layer can reach it.
- `port: 443` → `targetPort: 10250` (must match `--secure-port` in Deployment args)
- `selector: k8s-app: metrics-server` — must match the pod label in the Deployment
- Namespace: `kube-system`

---

### 5. APIService (`api-service.yaml`)
Registers metrics-server as the backend for the `metrics.k8s.io/v1beta1` API. This is what makes `kubectl top` and HPA work — without it, the Metrics API endpoint doesn't exist.

- **Cluster-scoped** — no `namespace` in metadata. Only `spec.service.namespace` is set (pointing to the Service)
- `name` must follow the format `<version>.<group>` → `v1beta1.metrics.k8s.io`
- `insecureSkipTLSVerify: true` — kind-specific, skips TLS cert validation when API server calls metrics-server
- `groupPriorityMinimum` and `versionPriority` — boilerplate (100 is standard), only matter if multiple handlers compete for the same API group

**How HPA knows to call this API:**
HPA is hardwired to call `metrics.k8s.io/v1beta1` when `type: Resource` is set in the HPA spec. You don't configure this — it's built into the HPA controller. The APIService just makes that endpoint exist and routes it to your metrics-server.

---

## How all 5 are connected

```
APIService
  → tells API server: "route metrics.k8s.io calls to metrics-server Service"
        ↓
Service
  → routes traffic to metrics-server pod
        ↓
Deployment (pod)
  → scrapes kubelets using ServiceAccount token
        ↓
ServiceAccount + ClusterRoleBinding + ClusterRole
  → grants the pod permission to read nodes/pods/metrics
```

---

## kind-specific differences

Standard metrics-server won't work on kind out of the box because:
1. kind kubelets use self-signed TLS certs → add `--kubelet-insecure-tls`
2. kind nodes aren't resolvable by hostname → add `--kubelet-preferred-address-types=InternalIP`
3. APIService needs `insecureSkipTLSVerify: true` for the same reason

---

## Debugging log — errors hit during setup

### Error 1: `panic: unknown flag: --kubelet-timeout`
**Cause:** `--kubelet-timeout` was removed in metrics-server v0.7.x. Using it causes an immediate panic at startup.
**Fix:** Remove `--kubelet-timeout=30s` from the Deployment args.

---

### Error 2: `configmaps "extension-apiserver-authentication" is forbidden`
**Cause:** ClusterRole didn't grant permission to read the `extension-apiserver-authentication` ConfigMap. metrics-server reads this at startup to configure how it authenticates incoming requests from the API server.
**Fix:** Add to ClusterRole rules:
```yaml
- apiGroups: [""]
  resources: ["configmaps"]
  resourceNames: ["extension-apiserver-authentication"]
  verbs: ["get", "list", "watch"]
```
`resourceNames` scopes the permission to only that specific ConfigMap.

---

### Error 3: `Failed to scrape node: 403 Forbidden`
**Cause:** ClusterRole didn't include `nodes/stats` and `nodes/metrics` as resources. These are subresources of `nodes` and must be listed explicitly — listing `nodes` alone doesn't grant access to `/stats/summary` on the kubelet.
**Fix:** Add `nodes/stats` and `nodes/metrics` to the core apiGroup rule.

---

### Error 4: `subjectaccessreviews.authorization.k8s.io is forbidden`
**Cause:** metrics-server acts as an extension API server — it authorizes incoming requests (from HPA, kubectl) by calling SubjectAccessReview on the API server. Without `create` on `subjectaccessreviews`, it can't authorize any caller.
**Fix:** Add to ClusterRole rules:
```yaml
- apiGroups: ["authorization.k8s.io"]
  resources: ["subjectaccessreviews"]
  verbs: ["create"]
```

---

## What `kubectl top pods` does

```
kubectl top pods
      ↓
calls GET /apis/metrics.k8s.io/v1beta1/pods
      ↓
API server checks APIService → routes to metrics-server Service (kube-system:443)
      ↓
metrics-server returns cached CPU/memory from last scrape (every 15s)
      ↓
kubectl prints it
```

Returns point-in-time snapshots only — no history. For historical data and graphs, use Prometheus.
