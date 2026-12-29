# Kubernetes Setup Guide

Current access requirements: configure the HTTPS dashboard origin, OIDC provider/client, optional runtime client Secret, and TLS certificate. Apply ownership migrations through 000008 before API startup. Existing installs require explicit legacy-job mapping. Follow [team access setup](TEAM-ACCESS.md); older commands below assume these prerequisites. API metrics now use the private service port 9090.


This guide walks through the complete Kubernetes deployment from a fresh machine.
For local Docker Compose dev, see the [Quick Start in README](../README.md#quick-start-local-dev).

---

## Why Kubernetes?

Docker Compose runs everything on one machine with no fault tolerance. Kubernetes adds:

| Problem | Kubernetes solution |
|---------|---------------------|
| Worker pod crashes mid-job | Deployment restarts it automatically |
| Traffic spike, queue grows | KEDA scales worker pods based on Redis queue depth |
| No visibility into what's running | Prometheus scrapes metrics, Grafana dashboards show health |
| Postgres/Redis config scattered | ConfigMaps and Secrets centralise all config |

This project runs on a **kind** (Kubernetes in Docker) cluster — a real multi-node Kubernetes cluster running locally inside Docker containers. 2 control-plane nodes + 6 worker nodes.

---

## Prerequisites

Install these before starting:

```bash
brew install kind kubectl helm
```

| Tool | Version | Purpose |
|------|---------|---------|
| Docker Desktop | latest | Runs the cluster nodes as containers — **disable Docker VMM Beta** in Settings → Beta Features, it breaks `kind load` |
| kind | ≥ 0.24 | Creates the local multi-node cluster |
| kubectl | ≥ 1.28 | Applies manifests, checks pod status |
| helm | ≥ 3.14 | Installs Prometheus + Grafana |

---

## Step 1 — Create the kind cluster

```bash
kind create cluster --name multi-node-cluster --config k8s/kind-config.yaml
```

The `kind-config.yaml` creates **2 control-plane + 6 worker nodes**. Control-plane nodes manage scheduling and cluster state. Worker nodes run your application pods.

Export the kubeconfig so `kubectl` knows which cluster to talk to:

```bash
kind export kubeconfig --name multi-node-cluster
```

Verify all 8 nodes are Ready:

```bash
kubectl get nodes
# NAME                                STATUS   ROLES
# multi-node-cluster-control-plane    Ready    control-plane
# multi-node-cluster-control-plane2   Ready    control-plane
# multi-node-cluster-worker           Ready    <none>
# multi-node-cluster-worker2          Ready    <none>
# ... (6 workers total)
```

> **After every Docker Desktop restart:** the API server port changes. Re-run `kind export kubeconfig --name multi-node-cluster` to update it. If etcd TLS errors appear in logs, the cluster is unrecoverable — delete and recreate it.

---

## Step 2 — Install KEDA

KEDA (Kubernetes Event Driven Autoscaling) scales the worker Deployment based on how many jobs are pending in the Redis stream — not CPU. Install it before the app manifests because the `ScaledObject` CRD must exist first.

```bash
kubectl apply --server-side \
  -f https://github.com/kedacore/keda/releases/download/v2.16.0/keda-2.16.0.yaml
```

Wait for KEDA to be ready:

```bash
kubectl get pods -n keda
# keda-operator-*              Running
# keda-metrics-apiserver-*     Running
# keda-admission-webhooks-*    Running
```

**Why KEDA instead of standard HPA?**
Standard HPA scales on CPU/memory. Our workers can be sitting at 5% CPU while 500 jobs pile up in the queue. KEDA reads the actual Redis `XPENDING` count and scales workers directly based on work waiting — the right signal.

See [docs/KEDA.md](KEDA.md) for full details on how KEDA works and the ScaledObject configuration.

---

## Step 3 — Install Prometheus + Grafana

```bash
helm repo add prometheus-community https://prometheus-community.github.io/helm-charts
helm repo update
helm install prometheus prometheus-community/kube-prometheus-stack \
  --namespace monitoring \
  --create-namespace
```

This installs Prometheus, Grafana, Alertmanager, and node exporters in the `monitoring` namespace. The Prometheus Operator watches `ServiceMonitor` CRDs — when we apply our ServiceMonitor files later, targets appear automatically.

Apply the pre-built Grafana dashboard:

```bash
kubectl apply -f k8s/config/grafana-dashboard-configmap.yaml
```

Wait for the monitoring stack:

```bash
kubectl get pods -n monitoring
# All pods should show Running or Completed
```

See [docs/PROMETHEUS-GRAFANA.md](PROMETHEUS-GRAFANA.md) for full details on metrics, dashboards, and PromQL queries.

---

## Step 4 — Build Docker images

All images must be built with `DOCKER_BUILDKIT=0` (legacy builder) so they land in the standard Docker daemon store where `kind load` can find them. The new BuildKit writes to an isolated store that kind cannot access.

```bash
cd backend/db
DOCKER_BUILDKIT=0 docker build -t db:v2 .

cd backend/api-service
DOCKER_BUILDKIT=0 docker build -t api-service:v3 .

cd backend/worker-service
DOCKER_BUILDKIT=0 docker build -t worker-service:v2 .

cd backend/notifier-service
DOCKER_BUILDKIT=0 docker build -t notifier-service:v1 .

cd frontend/dashboard
DOCKER_BUILDKIT=0 docker build \
  --build-arg NEXT_PUBLIC_API_URL=http://localhost:3001 \
  -t frontend:v3 .
```

> **Frontend note:** `NEXT_PUBLIC_*` env vars are baked into the JS bundle at build time — setting them in Deployment YAML has no effect. The `--build-arg` above bakes `localhost:3001` which matches the port-forward for local access.

---

## Step 5 — Load images into the cluster

kind clusters are isolated from your Docker daemon — images must be explicitly loaded into each node:

```bash
kind load docker-image \
  db:v2 \
  api-service:v3 \
  worker-service:v2 \
  notifier-service:v1 \
  frontend:v3 \
  --name multi-node-cluster
```

Verify an image landed on a node:

```bash
docker exec multi-node-cluster-worker crictl images | grep api-service
```

---

## Step 6 — Deploy the application

For a fresh install, apply manifests in dependency order. Check `kubectl get storageclass` for a working default provisioner. The PostgreSQL and Redis StatefulSets request retained PVCs (5 GiB and 1 GiB). Existing Deployment-based installations must follow the [backup and storage cutover](PERSISTENCE.md#upgrade-an-existing-installation-first) first: changing resource kind does not move data or remove the old controllers. kind local volumes do not survive deleting the cluster.

```bash
# 1. Config and secrets
kubectl apply -f k8s/config/configmap.yaml
kubectl apply -f k8s/config/secrets.yaml

# 2. Stateful services (Postgres, Redis)
kubectl apply -f k8s/services/postgres.yaml
kubectl apply -f k8s/services/redis.yaml
kubectl apply -f k8s/deployments/postgres.yaml
kubectl apply -f k8s/deployments/redis.yaml

# 3. Wait for store readiness and volume provisioning
kubectl rollout status statefulset/postgres --timeout=300s
kubectl rollout status statefulset/redis --timeout=300s
kubectl get pvc data-postgres-0 data-redis-0

# 4. Run DB migrations (one-shot Job — creates the jobs table)
kubectl apply -f k8s/jobs/db-migration.yaml
kubectl wait --for=condition=complete job/db-migration --timeout=60s

# 5. Application services
kubectl apply -f k8s/deployments/api-service.yaml
kubectl apply -f k8s/services/api-service.yaml
kubectl apply -f k8s/deployments/worker-service.yaml
kubectl apply -f k8s/deployments/notifier-service.yaml
kubectl apply -f k8s/services/worker-notifier-services.yaml
kubectl apply -f k8s/deployments/frontend.yaml
kubectl apply -f k8s/services/

# 6. KEDA autoscaler for worker pods
kubectl apply -f k8s/keda/scaled-object.yaml

# 7. Prometheus scrape targets
kubectl apply -f k8s/prometheus/
```

Verify everything is running:

```bash
kubectl get pods
# api-service-*       1/1   Running
# worker-service-*    1/1   Running
# notifier-service-*  1/1   Running
# frontend-*          1/1   Running
# postgres-0          1/1   Running
# redis-0             1/1   Running
```

---

## Step 7 — Access the services

All access from your host goes through `kubectl port-forward`. Run each in a separate terminal:

```bash
kubectl port-forward svc/frontend 3000:3000
kubectl port-forward svc/api-service 3001:3001
kubectl port-forward -n monitoring svc/prometheus-kube-prometheus-prometheus 9090:9090
kubectl port-forward -n monitoring svc/prometheus-grafana 3002:80
```

| URL | What |
|-----|------|
| http://localhost:3000 | Dashboard UI |
| http://localhost:3001 | API service |
| http://localhost:9090 | Prometheus |
| http://localhost:3002 | Grafana |

Get the Grafana admin password:

```bash
kubectl get secret -n monitoring prometheus-grafana \
  -o jsonpath='{.data.admin-password}' | base64 -d
```

---

## Redeploying after a code change

```bash
# 1. Rebuild (example: worker-service)
cd backend/worker-service
DOCKER_BUILDKIT=0 docker build -t worker-service:v3 .

# 2. Load into cluster
kind load docker-image worker-service:v3 --name multi-node-cluster

# 3. Update image tag in the manifest
#    k8s/deployments/worker-service.yaml → image: worker-service:v3

# 4. Apply and verify
kubectl apply -f k8s/deployments/worker-service.yaml
kubectl rollout status deployment/worker-service
```

---

## Recovering after Docker Desktop restart

```bash
kind export kubeconfig --name multi-node-cluster
kubectl get nodes   # verify connectivity
```

If etcd TLS errors appear, recreate the cluster:

```bash
kind delete cluster --name multi-node-cluster
kind create cluster --name multi-node-cluster --config k8s/kind-config.yaml
kind export kubeconfig --name multi-node-cluster
# then redo: Steps 2–7
```

---

## How the pieces fit together

```
Your machine
├── kind cluster (Docker containers acting as K8s nodes)
│   ├── control-plane ×2  — scheduler, etcd, API server
│   └── worker nodes ×6   — runs your pods
│       ├── api-service pod        ← handles HTTP, writes to Postgres + Redis
│       ├── worker-service pod(s)  ← reads from Redis, executes jobs (1–5 replicas)
│       ├── notifier-service pod   ← claims PostgreSQL notifications, sends webhooks
│       ├── frontend pod           ← Next.js dashboard
│       ├── postgres pod           ← job state store
│       └── redis pod              ← job queue (Redis Streams)
├── monitoring namespace
│   ├── prometheus     ← scrapes /metrics from all services every 15s
│   ├── grafana        ← dashboards (queue depth, throughput, failure rate)
│   └── alertmanager   ← sends alerts when thresholds breached
└── keda namespace
    ├── keda-operator            ← watches ScaledObject, manages HPA
    └── keda-metrics-apiserver   ← reads Redis XPENDING, serves to HPA
```
