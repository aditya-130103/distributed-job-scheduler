# Kubernetes Setup Guide

Current access requirements: configure the HTTPS dashboard origin, OIDC provider/client, optional runtime client Secret, and TLS certificate. Apply migrations through 000014 before application startup, and provision the scheduler-webhooks Secret described in [callback signing](CALLBACK-SIGNING.md). Existing installs require explicit legacy-job mapping. Follow [team access setup](TEAM-ACCESS.md); older commands below assume these prerequisites. API metrics now use the private service port 9090.


These are local kind deployment examples. Dedicated namespace/network isolation, hosted release packaging, live ingress/OIDC and measured autoscaling remain open in [TODO](../TODO.md). Read [application probes and shutdown](DEPLOYMENT-HEALTH.md) before rollout.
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

This project runs on a **kind** (Kubernetes in Docker) cluster — a real multi-node Kubernetes cluster running locally inside Docker containers. The optional topology file requests 2 control planes and 4 workers; an existing smaller cluster is sufficient for functional tests. Multiple nodes on one laptop do not demonstrate independent hardware failure tolerance.

---

## Prerequisites

Install these before starting:

```bash
brew install kind kubectl helm
```

| Tool | Version | Purpose |
|------|---------|---------|
| Docker Desktop | latest | Runs the cluster nodes as containers |
| kind | ≥ 0.24 | Creates the local multi-node cluster |
| kubectl | ≥ 1.28 | Applies manifests, checks pod status |
| helm | ≥ 3.14 | Installs Prometheus + Grafana |

---

## Step 1 — Create the kind cluster

```bash
kind create cluster --name multi-node-cluster --config k8s/kind-config.yaml
```

The `kind-config.yaml` creates **2 control-plane + 4 worker nodes**. Control-plane nodes manage scheduling and cluster state. Worker nodes run your application pods.

Export the kubeconfig so `kubectl` knows which cluster to talk to:

```bash
kind export kubeconfig --name multi-node-cluster
```

Verify the nodes in your actual cluster are Ready:

```bash
kubectl get nodes
# NAME                                STATUS   ROLES
# multi-node-cluster-control-plane    Ready    control-plane
# multi-node-cluster-control-plane2   Ready    control-plane
# multi-node-cluster-worker           Ready    <none>
# multi-node-cluster-worker2          Ready    <none>
# ... (4 workers in the example configuration)
```

> Reuse an existing healthy cluster when possible; inspect `kind get clusters`, your kubectl context and node status first. If connectivity changes after a runtime restart, inspect the endpoint and export kubeconfig again if needed. Certificate errors require diagnosis; they do not automatically require cluster deletion.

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
Our resource-based HPA example uses CPU/memory, which can stay low while HTTP jobs wait in the queue. HPA also supports external metrics; KEDA supplies the Redis trigger and manages that HPA integration. This manifest uses unread consumer-group lag. Workers read only when a slot is free, so pending deliveries mostly describe active work; unread lag describes waiting work. Scaling thresholds still need measured validation.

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

Build images into the local runtime store before loading them into kind. If using a separate Buildx builder, use `docker buildx build --load ...`. BuildKit does not inherently prevent kind loading. The following tags match the manifests; hosted releases need registry images and an appropriate pull policy.

```bash
docker build -t db-migration:v1 backend/db

docker build -f backend/api-service/Dockerfile -t api-service:v1 backend

docker build -f backend/worker-service/Dockerfile -t worker-service:v1 backend

docker build -f backend/notifier-service/Dockerfile -t notifier-service:v1 backend

docker build -t frontend:v1 frontend/dashboard
```

> Run these commands from the repository root. The Go service build contexts include the shared backend modules. The dashboard uses the runtime API_URL through its same-origin proxy.

---

## Step 5 — Load images into the cluster

kind clusters are isolated from your Docker daemon — images must be explicitly loaded into each node:

```bash
kind load docker-image \
  db-migration:v1 \
  api-service:v1 \
  worker-service:v1 \
  notifier-service:v1 \
  frontend:v1 \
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
# 1. Config and secrets (sample DB credentials are local-only)
kubectl apply -f k8s/config/configmap.yaml
kubectl apply -f k8s/config/secrets.yaml
# Provision scheduler-webhooks separately; do not regenerate roots per rollout.

# 2. Stateful services (Postgres, Redis)
kubectl apply -f k8s/services/postgres.yaml
kubectl apply -f k8s/services/redis.yaml
kubectl apply -f k8s/deployments/postgres.yaml
kubectl apply -f k8s/deployments/redis.yaml

# 3. Wait for store readiness and volume provisioning
kubectl rollout status statefulset/postgres --timeout=300s
kubectl rollout status statefulset/redis --timeout=300s
kubectl get pvc data-postgres-0 data-redis-0

# 4. Run all migrations before starting applications
kubectl apply -f k8s/jobs/db-migration.yaml
kubectl wait --for=condition=complete job/db-migration --timeout=120s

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

An unchanged completed migration Job does not rerun on upgrade. Use a new release Job or deliberately replace the completed Job, and require success before rolling out compatible application images. These baseline manifests still use the default namespace; namespace isolation and coordinated release packaging are separate tasks.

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

Match the dashboard browser URL to `AUTH_PUBLIC_URL` and the identity provider's registered redirect. Local plain HTTP also requires `AUTH_ALLOW_HTTP=true`; the default ConfigMap expects HTTPS ingress. These manifests do not install an identity provider. Configure a reachable provider separately before demonstrating dashboard login.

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
docker build -f backend/worker-service/Dockerfile -t worker-service:v3 backend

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

If certificates or connectivity fail, inspect the context, runtime/node state, API endpoint and certificate validity first. Preserve volumes and backups before considering recovery. Deleting a kind cluster destroys its local persistent data; follow [persistence and recovery](PERSISTENCE.md).

---

## How the pieces fit together

```
Your machine
├── kind cluster (Docker containers acting as K8s nodes)
│   ├── control-plane nodes — scheduler, etcd, API server
│   └── worker nodes       — runs your pods
│       ├── api-service pod        ← commits job + outbox to PostgreSQL; dispatcher publishes Redis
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
    └── keda-metrics-apiserver   ← reads unread Redis consumer-group lag, serves to HPA
```

## Application probes and termination

API/worker/notifier expose private startup, readiness and liveness endpoints on their metrics ports; the dashboard exposes `/healthz`. Readiness checks required stores with a one-second deadline. Liveness does not depend on stores. API accepts durable submissions during Redis outages; worker readiness requires PostgreSQL and Redis, notifier readiness requires PostgreSQL.

Application deployments use zero-unavailable rolling updates, one surge replica, five seconds of stable readiness and a 40-second termination grace. Active worker jobs and callbacks may drain for 20 seconds before cancellation. Surges require spare capacity. Forced deletion/node loss bypasses drain and still relies on PostgreSQL lease/outbox recovery. See the [contract, budgets and diagram](DEPLOYMENT-HEALTH.md).

Do not expose probe/metrics ports through public ingress. Namespace isolation, ingress/TLS/OIDC validation, KEDA scale-up/down, database pool sizing and off-host backup drills remain separate tasks.
