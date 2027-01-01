# Prometheus and Grafana

This page describes the current observability choices. Use the
[operations guide](OPERATIONS.md) for signals, alerts, log queries and failure
triage.

## Current local stack

`python3 dev/k8s.py addons` installs a small private stack in
`scheduler-system`:

- Prometheus scrapes API, worker and notifier metrics and evaluates alert rules.
- Loki retains selected scheduler container logs.
- Fluent Bit ships structured logs with bounded filesystem buffering.
- KEDA reads Redis lag to scale workers.

Grafana is not installed by that command. The repository keeps an optional
dashboard in `k8s/config/grafana-dashboard-configmap.yaml` and a JSON source under
`k8s/prometheus/` for operators who already run Grafana/Prometheus Operator. Do
not install a second full monitoring stack merely to view the local metrics.

## Metric access and trust boundary

The API exposes metrics on private port 9090; worker and notifier use private port
9091. Public application listeners and dashboard proxy routes do not expose
`/metrics`. Monitoring services have no public ingress.

```bash
kubectl --context kind-multi-node-cluster -n scheduler-system \
  port-forward service/prometheus 39090:9090 --address=127.0.0.1
```

Open <http://127.0.0.1:39090> while the operator-authorized port-forward is
running. Do not expose this unauthenticated endpoint publicly.

## Query rules that matter

Database backlog gauges are emitted by every API replica but describe shared
state, so aggregate them with `max`, not `sum`. Per-process slot and pool metrics
may be summed when total capacity is intended. Keep UUIDs, request IDs and error
text out of labels.

```promql
sum by (job_type) (rate(jobs_submitted_total[5m]))

max(queue_oldest_ready_seconds)

histogram_quantile(
  0.95,
  sum by (le, method, path) (
    rate(http_request_duration_seconds_bucket[5m])
  )
)
```

Execution duration measures the returned executor call. It excludes queue wait and
database persistence. See [metric contracts](LIFECYCLE-METRICS.md) before turning
one graph into an SLO.

## Retention and limitations

The local Prometheus limit is seven days or 1 GB. Loki uses a persistent local PVC
and a 72-hour policy. These are bounded diagnostic stores, not an audit archive or
backup. Alert rules are evaluated, but paging/email/chat receivers are not
configured by this repository. Sustained-load thresholds and hosted retention must
be tuned for the target environment.

The older Helm `kube-prometheus-stack` walkthrough has been removed because it did
not describe the current lightweight installation. Existing Prometheus Operator
users can apply the examples in `k8s/prometheus/` and import the dashboard without
changing the scheduler's private metrics contract.
