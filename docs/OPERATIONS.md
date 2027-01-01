# Operating the scheduler

PostgreSQL owns job and notification state. Redis is the delivery transport; a healthy queue connection alone does not prove jobs are completing. Observe durable backlog, execution capacity, store pressure and outcomes together.

## Metrics and decisions

| Signal | Meaning | Useful action |
| --- | --- | --- |
| queue_ready_jobs / queue_oldest_ready_seconds | Pending jobs due now; excludes future retry/circuit waits | Inspect workers, Redis and dispatcher when age grows |
| queue_waiting_jobs | Pending jobs with a future attempt time | Check failure/circuit reasons before increasing workers |
| queue_running_jobs | Durable running states, including leases awaiting recovery | Compare with occupied slots and lease recovery |
| callbacks_ready / callbacks_oldest_ready_seconds | Due callbacks or expired claims | Check notifier capacity, signing keys and destination health |
| worker_busy_slots / worker_available_slots | Occupied/free bounded execution slots | Scale only when downstream and database budgets permit |
| notifier_busy_slots / notifier_available_slots | Occupied/free delivery slots | Distinguish slow receivers from absent work |
| database_pool_connections | Acquired, idle, total and limit, per process | Investigate pressure before raising pool limits |
| database_pool_acquire_seconds_total / database_pool_acquires_total | Cumulative acquisition time and successful acquisitions | Use rates to estimate average acquisition delay |
| database_pool_canceled_acquires_total | Acquisitions abandoned while waiting | Investigate query latency, outages or undersized pools |
| scheduler_snapshot_timestamp_seconds | Last successful database backlog snapshot | Treat old gauges as stale, not a healthy zero |

Backlog gauges describe a shared database: aggregate with **max**, never sum across API replicas. Slots and connection counts are per process: sum across pods when measuring total capacity. The snapshot reads are bounded by a three-second timeout and run every ten seconds; they add measurable database work and should be revisited at large cardinality.

Alerts cover missing API scrapes, stale snapshots, overdue jobs/callbacks, publication failures accompanying overdue jobs, and pool pressure. Raw outbox age includes intentionally delayed retries, so it must not independently trigger a stalled-work alert. The dispatch alert correlates due-job age with recent publication errors; it is an investigation signal, not proof that every waiting job has an unpublished event. Thresholds are starting operational objectives, not claimed service guarantees. Prometheus evaluates them locally; paging/email/chat delivery requires an operator-configured receiver and is not connected by this repository.

## Private access

```bash
kubectl --context kind-multi-node-cluster -n scheduler-system port-forward service/prometheus 39090:9090 --address=127.0.0.1
kubectl --context kind-multi-node-cluster -n scheduler-system port-forward service/loki 33100:3100 --address=127.0.0.1
```

Open Prometheus at <http://127.0.0.1:39090> for targets, queries and alert state. Monitoring services have no public ingress. Their NetworkPolicy denies workload ingress except Fluent Bit's writes to Loki. Access through kubectl requires operator authorization; do not expose these unauthenticated internal services directly to the Internet.

Prometheus retains seven days or 1 GB, whichever bound is reached first. Loki has a persistent local PVC and a 72-hour retention policy, with compaction/deletion delay. This is bounded operational history, not an audit archive or backup. Watch disk use: retention is age-based and does not guarantee the 2 GiB volume fits every workload.

Fluent Bit reads only the selected scheduler namespace's container logs. Its per-node filesystem retry buffer is bounded to 64 MB and survives collector pod replacement. Extended destination outages can overflow that buffer; log delivery is best effort. It reads host log files through a read-only mount and has no Kubernetes API token. Loki labels stay bounded (namespace and source); job IDs, request IDs and errors remain searchable content instead of high-cardinality labels.

Query a lifecycle event:

```bash
curl --get http://127.0.0.1:33100/loki/api/v1/query_range \
  --data-urlencode 'query={namespace="scheduler-check"} |= "JOB_UUID"' \
  --data-urlencode 'since=1h'
```

Use the job ID to follow acceptance, outbox publication, claim, attempt outcome and recovery; use the notification ID for callback delivery. See [support logging](SUPPORT-LOGGING.md). The existing Grafana dashboard can be connected to Prometheus if desired; the small default addon stack does not install a second full operator/Grafana bundle.

## Failure triage

| Observation | First investigation |
| --- | --- |
| API accepts, publication age rises | Redis readiness, network policy, publication errors |
| Redis lag rises and all slots busy | Receiver latency, rate of incoming work, KEDA metric/limits |
| Redis lag low but durable pending age rises | Due-time guards, reconciliation, missing consumer group |
| Running jobs remain after worker death | Lease expiry, recovery loop and PostgreSQL availability |
| Database connections stay high after worker death | Match client addresses to live pods; check server TCP keepalives and pooler timeouts before increasing max_connections |
| Callback waiting while job completed | Separate webhook state, active signing key and circuit state |
| Store unavailable and pods unready | Dependency recovery; liveness must not repeatedly restart healthy processes |

Keep production identity/token/key material out of logs and artifacts. Test fixtures are stored only under ignored .local/validation; CI uploads the sanitized result files and a logged-in screenshot, never fixture credentials.
