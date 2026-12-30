# Prometheus & Grafana — Complete Guide

API metrics now use the private port 9090. The public API and dashboard proxy do not serve /metrics. The API ServiceMonitor targets the metrics service port; keep it inside the cluster.


## Why we need Prometheus

HPA needs metrics to make scaling decisions. metrics-server provides CPU/memory (built-in resources). But application-level metrics — how many jobs were submitted, how many failed, how long they took — don't exist anywhere by default. Your services need to collect and expose them, and Prometheus needs to scrape and store them.

Without Prometheus:
- No visibility into job throughput, failure rate, or latency
- No data for Grafana dashboards
- No basis for alerting

---

## What gets installed when you run `helm install prometheus kube-prometheus-stack`

The `kube-prometheus-stack` Helm chart installs the entire observability stack in the `monitoring` namespace:

| Pod | Purpose |
|---|---|
| `prometheus-prometheus-kube-prometheus-prometheus-0` | Prometheus itself — scrapes and stores metrics in a time-series database |
| `prometheus-grafana-*` | Grafana — dashboard UI, reads from Prometheus |
| `prometheus-kube-prometheus-operator-*` | Prometheus Operator — watches ServiceMonitor CRDs, auto-configures Prometheus scrape targets |
| `prometheus-kube-state-metrics-*` | Exposes Kubernetes object metrics (pod counts, deployment replicas, job completions) |
| `prometheus-prometheus-node-exporter-*` (×8, one per node) | Exposes node-level hardware metrics — CPU, memory, disk, network per node |
| `alertmanager-*` | Handles alerting rules — sends notifications when thresholds are breached |

**What node-exporter gives you:**
Node exporter runs as a DaemonSet (one pod per node). It scrapes the Linux kernel via `/proc` and `/sys` and exposes hardware metrics like CPU usage, RAM, disk I/O, network bytes. These are node-level metrics — not per-pod. For per-pod CPU/memory you still need metrics-server.

---

## The Prometheus data model

Prometheus stores everything as time series. Each time series is identified by a metric name and a set of labels:

```
jobs_submitted_total{job_type="noop", namespace="default", pod="api-service-xyz"} 42
```

**Four metric types:**

| Type | Goes down? | Use for |
|---|---|---|
| Counter | Never | Total count of events (jobs submitted, requests served) |
| Gauge | Yes | Current value (queue depth, active connections, replicas) |
| Histogram | Never | Distribution of values (request duration, job execution time) |
| Summary | Never | Similar to Histogram but calculates quantiles client-side |

**Cardinality** — each unique combination of label values creates a separate time series. Never use labels with unbounded values (user IDs, UUIDs, IP addresses) — they create millions of series and exhaust Prometheus memory. Only use labels with a small fixed set of values (job_type: noop/http_call/shell, method: GET/POST, status: 200/404/500).

---

## How we instrumented our Go services

We used `github.com/prometheus/client_golang` — the official Prometheus Go client.

### Pattern: metrics.go per service

Metrics are defined as **package-level variables** so they're accessible from all files in the package. A separate `initMetrics()` function registers them with Prometheus and (for services without an HTTP server) starts a metrics HTTP server.

**api-service** — piggybacks on the existing HTTP server (port 3001):
```go
// metrics.go
var jobsSubmittedTotal = prometheus.NewCounterVec(
    prometheus.CounterOpts{
        Name: "jobs_submitted_total",
        Help: "Total number of jobs submitted",
    },
    []string{"job_type"},           // label — noop, http_call, shell
)

var httpRequestDuration = prometheus.NewHistogramVec(
    prometheus.HistogramOpts{
        Name:    "http_request_duration_seconds",
        Buckets: prometheus.DefBuckets,  // 0.005s to 10s
    },
    []string{"method", "path", "status"},
)

func initMetrics() {
    prometheus.MustRegister(jobsSubmittedTotal)
    prometheus.MustRegister(httpRequestDuration)
}
```

`/metrics` endpoint registered on the separate private listener in `routes.go`:
```go
mux.Handle("GET /metrics", promhttp.Handler())
```

HTTP request duration recorded in **middleware** (not individual handlers) so every route is automatically timed:
```go
func middleware(next http.Handler) http.Handler {
    return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        start := time.Now()
        rw := &responseWriter{ResponseWriter: w, status: http.StatusOK}
        next.ServeHTTP(rw, r)
        httpRequestDuration.WithLabelValues(r.Method, r.URL.Path, strconv.Itoa(rw.status)).Observe(time.Since(start).Seconds())
    })
}
```

`responseWriter` is a wrapper that captures the HTTP status code — the standard `http.ResponseWriter` doesn't expose what status was written, so we intercept `WriteHeader()`.

Counter incremented in `createJobHandler`:
```go
jobsSubmittedTotal.WithLabelValues(job.Type).Inc()
```

---

**worker-service and notifier-service** — pure stream consumers with no HTTP server. We spin up a dedicated metrics HTTP server on port 9091:
```go
func initMetrics() {
    prometheus.MustRegister(...)
    go func() {
        http.Handle("/metrics", promhttp.Handler())
        http.ListenAndServe(":9091", nil)
    }()
}
```

Two goroutines run in parallel:
```
main goroutine
  ├── go consumeJobs()           ← reads Redis, processes jobs
  └── go http.ListenAndServe()  ← serves /metrics for Prometheus
```

**worker-service metrics** — recorded at the end of `jobExecuter()` so every job type and outcome is captured:
```go
jobDurationSeconds.WithLabelValues(job.Type).Observe(time.Since(start).Seconds())
if execErr != nil {
    jobsFailedTotal.WithLabelValues(job.Type).Inc()
} else {
    jobsProcessedTotal.WithLabelValues(job.Type).Inc()
}
```

**notifier-service metrics** — recorded in `sendWebhookWithRetry()`:
```go
if err == nil {
    webhooksSentTotal.Inc()
    return nil
}
// after all retries exhausted:
webhooksFailedTotal.Inc()
```

---

## How data flows into Prometheus

```
Your service exposes GET /metrics (plain text format)
      ↓
Prometheus scrapes it every 15s (configured in ServiceMonitor)
      ↓
Parses the text format, stores as time series in its TSDB
      ↓
Grafana queries Prometheus via PromQL
      ↓
Panels display the data
```

The `/metrics` text format looks like:
```
# HELP jobs_submitted_total Total number of jobs submitted
# TYPE jobs_submitted_total counter
jobs_submitted_total{job_type="noop"} 42
jobs_submitted_total{job_type="http_call"} 10
http_request_duration_seconds_bucket{method="POST",path="/jobs",status="201",le="0.1"} 38
http_request_duration_seconds_count{method="POST",path="/jobs",status="201"} 42
```

---

## ServiceMonitor — telling Prometheus what to scrape

Without ServiceMonitor, Prometheus has no idea your services exist. The Prometheus Operator watches `ServiceMonitor` CRDs and automatically updates Prometheus's scrape config when new ones are applied.

**How it finds pods:**

```
ServiceMonitor
  selector.matchLabels: app=api-service   → finds the Kubernetes Service
        ↓
Service
  selector: app=api-service               → routes to pods
        ↓
Prometheus scrapes /metrics on each pod
```

ServiceMonitor targets a **Service**, not pods directly — so when pods restart and get new IPs, Prometheus doesn't need updating.

**The critical label — `release: prometheus`:**

The Prometheus instance installed by Helm only picks up ServiceMonitors that have this label:
```yaml
metadata:
  labels:
    release: prometheus    # ← must match Prometheus serviceMonitorSelector
```

Without this label, Prometheus Operator ignores the ServiceMonitor. This is how multiple Prometheus instances in the same cluster can coexist — each instance only watches monitors with its own release label.

To find what label your Prometheus instance requires:
```bash
kubectl get prometheus -n monitoring -o jsonpath='{.spec.serviceMonitorSelector}'
# {"matchLabels":{"release":"prometheus"}}
```

**ServiceMonitor namespace:**
Prometheus Operator is configured with `serviceMonitorNamespaceSelector: {}` — watches all namespaces. So ServiceMonitors can live in `default` alongside your services.

Our ServiceMonitors (`k8s/prometheus/`):
- `api-service-monitor.yaml` — scrapes port `metrics` (9090) on api-service
- `worker-notifier-monitors.yaml` — scrapes port `metrics` (9091) on worker and notifier

Port names must match the Service port name — not the number. So the Service needs named ports:
```yaml
ports:
  - name: http       # ← this name
    port: 3001
```
And the ServiceMonitor references it by name:
```yaml
endpoints:
  - port: http       # ← same name
```

---

## PromQL — writing queries

PromQL is Prometheus's query language. Key functions:

**`rate(counter[window])`** — per-second rate of increase over the window:
```
rate(jobs_submitted_total[1m])    → jobs per second over last 1 minute
```
Result: `0.58` if 35 jobs were submitted in the last minute (35/60).

**`increase(counter[window])`** — total increase over the window:
```
increase(jobs_submitted_total[5m])    → how many jobs submitted in last 5 minutes
```
Result: `35`. More readable for dashboards showing counts.

**`histogram_quantile(φ, rate(histogram_bucket[window]))`** — calculate percentile latency:
```
histogram_quantile(0.99, sum by (le, job_type) (rate(job_execution_duration_seconds_bucket[5m])))
histogram_quantile(0.50, sum by (le, job_type) (rate(job_execution_duration_seconds_bucket[5m])))
```
Aggregate bucket rates across replicas before calculating percentiles. This measures returned executor calls and excludes persistence and queue waiting; see [metric contracts](LIFECYCLE-METRICS.md).

**Label filtering:**
```
rate(jobs_submitted_total{job_type="noop"}[1m])    → only noop jobs
kube_deployment_status_replicas{deployment="worker-service"}   → worker replica count
```

**`{{label_name}}` in legendFormat:**
In Grafana, `{{job_type}}` in the legend format is replaced with the actual label value — each unique value becomes a separate line on the graph.

---

## Designing the dashboard JSON

A Grafana dashboard is a JSON file. You can write it directly and store it in your repo — no manual UI clicks needed.

**Top-level structure:**
```json
{
  "title": "Distributed Job Scheduler",
  "uid": "job-scheduler",          // unique ID for linking/bookmarking
  "refresh": "15s",                // auto-refresh interval
  "time": { "from": "now-15m", "to": "now" },  // default time range
  "panels": [...]
}
```

**Each panel:**
```json
{
  "id": 1,
  "title": "Jobs Submitted / min",
  "type": "timeseries",            // timeseries, stat, gauge, bar, table
  "gridPos": { "x": 0, "y": 0, "w": 12, "h": 8 },   // 24-column grid
  "targets": [
    {
      "expr": "rate(jobs_submitted_total[1m])",
      "legendFormat": "{{job_type}}"
    }
  ],
  "fieldConfig": {
    "defaults": {
      "unit": "reqps",             // reqps, s, short, bytes, percent
      "color": { "mode": "palette-classic" }
    }
  }
}
```

`gridPos` uses a 24-column grid. `w: 12` = half the screen. `w: 24` = full width. Panels stack vertically by `y` value.

---

## How Grafana auto-loads the dashboard from a ConfigMap

Grafana's Helm chart installs a **sidecar container** (`grafana-sc-dashboard`) that watches for ConfigMaps with the label `grafana_dashboard: "1"` in the monitoring namespace. When it finds one, it reads the JSON inside and reloads Grafana's dashboard provisioning.

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: job-scheduler-dashboard
  namespace: monitoring
  labels:
    grafana_dashboard: "1"      # ← sidecar watches for this label
data:
  dashboard.json: |
    { ... dashboard JSON ... }
```

The flow:
```
kubectl apply configmap (label: grafana_dashboard=1)
      ↓
grafana-sc-dashboard sidecar detects it
      ↓
writes JSON to /tmp/dashboards/dashboard.json
      ↓
calls POST /api/admin/provisioning/dashboards/reload on Grafana
      ↓
dashboard appears in Grafana UI automatically
```

No manual import, no UI clicks — the dashboard is part of your codebase and loads automatically on apply.

---

## Dashboard panels we built

| Panel | PromQL | Type | What it shows |
|---|---|---|---|
| Jobs Submitted / second | `sum by (job_type) (rate(jobs_submitted_total[5m]))` | timeseries | Accepted submissions |
| Jobs Completed / second | `sum by (job_type) (rate(job_outcomes_total{status="completed"}[5m]))` | timeseries | Terminal successful outcomes |
| Terminal Job Failures / second | `sum by (job_type) (rate(job_outcomes_total{status="failed"}[5m]))` | timeseries | Terminal failures, including recovery and circuit expiry |
| Attempt Outcomes / second | `sum by (job_type, outcome) (rate(job_attempt_outcomes_total[5m]))` | timeseries | Completed, failed and interrupted attempts |
| Execution Retries Scheduled / second | `sum by (job_type) (rate(job_retries_scheduled_total[5m]))` | timeseries | Committed execution retries |
| Jobs Cancelled / second | `sum by (job_type) (rate(job_outcomes_total{status="cancelled"}[5m]))` | timeseries | Committed pending-job cancellations |
| Execution Duration p50 / p99 | Histogram queries above | timeseries | Executor timing across replicas |
| Worker Replicas | Sum `kube_deployment_status_replicas` and `kube_deployment_status_replicas_available` for `worker-service` | stat | Total and available replicas; no arbitrary count-based health colors |
| API Request Duration p99 | `histogram_quantile(0.99, sum by (le, method, path) (rate(http_request_duration_seconds_bucket[5m])))` | timeseries | Per-route latency across replicas and response statuses |
| Callbacks Delivered / second | `sum(rate(webhooks_sent_total[5m]))` | stat | Delivered notifications |
| Callbacks Exhausted / second | `sum(rate(webhooks_failed_total[5m]))` | stat | Exhausted notifications, not individual send errors |

The actual dashboard also filters by the selected namespace. Scrape API, worker and notifier services: terminal outcomes can be recorded outside workers. Prometheus counters are operational observations; use PostgreSQL for exact historical counts. The checked-in JSON and provisioned ConfigMap contain the same dashboard.
