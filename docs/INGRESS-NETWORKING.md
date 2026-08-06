# Ingress & Kubernetes Networking — How Traffic Reaches the Cluster

## The Core Problem

kind (Kubernetes IN Docker) runs your entire cluster inside Docker containers on your Mac. Each node is a Docker container with its own network namespace. Your Mac can only reach ports that Docker explicitly maps from the container to `localhost` at container creation time.

---

## How kind is set up by default

When you create a kind cluster, Docker only maps one port:

```
Mac localhost:63523  →  kind control-plane container:6443  (Kubernetes API server)
```

This is why `kubectl` works — it connects to the API server via this mapped port. Everything else running inside the cluster (your pods on port 3001, nginx on port 80) is completely unreachable from your Mac because Docker has no mapping for those ports.

---

## How port-forward works (and why it always works)

`kubectl port-forward` doesn't need any new port mapping. It tunnels through the already-mapped API server port:

```
Mac terminal: curl localhost:3001
      ↓
kubectl process on your Mac
      ↓
tunnels through Mac:63523 → container:6443 (API server)
      ↓
API server proxies to the target pod inside the cluster
```

This is why port-forward works for any pod regardless of what ports are mapped — it piggybacks on the one port that is mapped (6443). But it only works from your terminal, not from a real browser navigating to a URL.

---

## Why NodePort is unreliable on kind

NodePort exposes a port on the node's IP (e.g. `172.18.0.3:30844`). The node is a Docker container — its IP is a Docker internal IP, not `localhost`. kind sometimes works around this via Docker networking quirks, but it's inconsistent and not guaranteed. Not suitable for a real frontend.

---

## The proper solution — extraPortMappings

`extraPortMappings` is a kind cluster config field that tells Docker to add explicit port mappings at cluster creation time:

```yaml
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
    extraPortMappings:
      - containerPort: 80    # nginx-ingress listens here inside the container
        hostPort: 80         # your Mac can now reach this
      - containerPort: 443
        hostPort: 443
```

After this, the path for a real browser is:

```
Mac browser → localhost:80
      ↓
Docker port mapping (explicit, guaranteed)
      ↓
kind control-plane container port 80
      ↓
nginx-ingress pod (listening on port 80)
      ↓
reads Ingress routing rules
      ↓
routes to the right Service inside the cluster
```

**Important:** `extraPortMappings` can only be set at cluster creation time — you cannot add them to an existing cluster. The cluster must be deleted and recreated with the new config. All manifests are safe in the repo.

---

## What Ingress is

Ingress is a Kubernetes object that defines HTTP routing rules. It works with an **Ingress Controller** (we use nginx) which is the actual running pod that reads these rules and acts as a reverse proxy.

**Two parts:**

| Part | What it is |
|---|---|
| Ingress Controller | Running pod (nginx) — the actual reverse proxy |
| Ingress object | YAML routing rules — "route this hostname to this Service" |

Example Ingress rule:
```yaml
apiVersion: networking.k8s.io/v1
kind: Ingress
spec:
  rules:
    - host: dashboard.scheduler.local
      http:
        paths:
          - path: /
            backend:
              service:
                name: frontend
                port:
                  number: 3000
```

---

## What we expose vs what stays internal

```
Internet / Browser
      ↓
Mac localhost:80  →  Docker  →  kind container:80
      ↓
nginx-ingress
      ↓
dashboard.scheduler.local  →  frontend Service only
```

**Exposed via Ingress (one door):**
- `dashboard.scheduler.local` → frontend pod

**Stays ClusterIP (never reachable from outside):**
- `api-service` — frontend calls it via internal DNS
- `postgres`, `redis` — internal only
- `Grafana`, `Prometheus` — port-forward only (your terminal, not users)

---

## How the frontend reaches api-service internally

The frontend pod runs inside the cluster. It calls api-service using Kubernetes internal DNS — no Ingress needed:

```
frontend pod
      ↓
http://api-service.default.svc.cluster.local:3001
      ↓
api-service pod (ClusterIP — never exposed externally)
```

The user never touches api-service directly. All requests go:
```
Browser → Ingress → frontend → api-service (internal)
```

---

## Port mapping comparison

| Method | How it works | Works in browser? | Reliable? |
|---|---|---|---|
| `port-forward` | Tunnels through API server (6443) | Terminal only | Yes |
| NodePort | Docker networking quirk | Sometimes | Inconsistent |
| `extraPortMappings` + Ingress | Explicit Docker port binding | Yes | Yes, always |

---

## Why extraPortMappings only goes on one control-plane node

When you have multiple control-plane nodes, you might think all of them need `extraPortMappings`. They don't — and here's why:

**Docker can only bind a host port to one container at a time.** If two control-plane containers both tried to map to `hostPort: 80`, Docker would reject it — two processes can't listen on the same port on your Mac simultaneously.

nginx-ingress runs as a DaemonSet with `hostNetwork: true` — meaning it binds directly to the node's network interface on port 80/443. It runs on all nodes, but only the node that has `hostPort: 80` mapped to your Mac is reachable from the browser.

So the correct config is:

```yaml
nodes:
  - role: control-plane
    extraPortMappings:          # ← port 80/443 mapped to Mac on this node only
      - containerPort: 80
        hostPort: 80
      - containerPort: 443
        hostPort: 443
  - role: control-plane         # ← second control-plane, no port mapping needed
  - role: worker
  ...
```

Traffic flow:
```
Mac browser → localhost:80
      ↓
Docker maps to first control-plane container only
      ↓
nginx-ingress pod on that node (hostNetwork: true, listening on port 80)
      ↓
routes to the right Service
```

The second control-plane runs nginx-ingress too (DaemonSet), but its port 80 is not reachable from your Mac — Docker has no mapping for it. That's fine — we only need one entry point.

Since `dashboard.scheduler.local` is not a real DNS name, you add it to `/etc/hosts` on your Mac so the browser resolves it to localhost:

```
127.0.0.1  dashboard.scheduler.local
```

The browser then hits `localhost:80`, Docker maps it to the kind container, nginx-ingress routes it to the frontend.
