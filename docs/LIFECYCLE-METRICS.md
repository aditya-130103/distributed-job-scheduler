# Lifecycle metrics and dashboard meaning

One job can have several execution attempts. Operational charts must distinguish those attempts from the job's final outcome. PostgreSQL remains the authoritative record; Prometheus counters describe transitions observed by a service and are not an accounting ledger.

## Metric contract

| Metric | Meaning | Recorded by |
|---|---|---|
| `job_attempt_outcomes_total{job_type,outcome}` | Committed attempt outcomes: `completed`, `failed`, or `interrupted` when an execution lease expires | Worker / API recovery |
| `job_retries_scheduled_total{job_type}` | Committed next execution and its outbox obligation | Worker / API recovery |
| `job_outcomes_total{job_type,status}` | Committed terminal jobs: `completed`, `failed`, `cancelled` | Worker / API |
| `job_execution_duration_seconds{job_type}` | Time inside the executor for calls that return, including errors or cancellation; excludes claim, outcome persistence, acknowledgement and scheduled waits | Worker |

A circuit deferral or duplicate delivery does not finish an attempt or schedule an execution retry. Circuit-wait expiry finishes a job without inventing an attempt. Recovery records an interrupted attempt because its external result is unknown. Cancellation of a pending job records only a terminal cancellation.

Counters advance only after confirmed database commit. Rollbacks and rejected stale owners produce no outcome counters. A crash between commit and increment, an uncertain commit response, or a restart before a scrape can omit observations. Abrupt process termination can also omit a duration sample. Use stored jobs and attempt history to reconcile exact results.

The old `jobs_failed_total`, `jobs_processed_total` and `job_duration_seconds` are replaced, not reinterpreted: historical failed-attempt samples cannot become terminal-job failures. Update external dashboards when deploying the API and worker together. No database migration is needed.

## Reading Grafana

Rates are per second, matching Prometheus `rate()`. Sum rates across replicas before display, and sum histogram buckets by `le` and the intended dimensions before calculating percentiles. Both the API and worker must be scraped: recovery and cancellation happen in the API. Job types are bounded to `noop`, `http_call`, `shell`, and `other`; IDs, destinations and error text do not become labels.

Callback panels show delivered and exhausted delivery outcomes, not individual failed sends. Worker replica counts are inventory, not a health verdict. Existing outbox age includes intentionally scheduled waits and must not be treated as ready-work delay.

## Application dashboard

Summary counts cover stored jobs in the selected team/application. The recent-outcome card covers only the latest 50 jobs; its pending count includes intentional waits and is not Redis queue length. Turnaround measures submission to finish, including waiting, and is not execution duration. Missing data must display as unavailable rather than zero jobs or a healthy empty queue.

## Validation and remaining work

Validation covers:

- Six-module PostgreSQL/Redis integration tests with race detection and vet. Metric assertions cover committed outcomes, duplicate deliveries, rollback, stale ownership, circuit waiting/expiry, expired execution recovery and cancellation. A blocked outcome transaction verifies execution duration is recorded independently of persistence.
- Frontend lint and production build, plus browser fixtures for sample counts, more than 50 running jobs, unavailable refreshes, automatic recovery and empty results. Browser fixtures do not create presentation jobs or identities.
- Prometheus query parsing and synthetic multi-replica rate/percentile results. The Grafana JSON matches the provisioned ConfigMap. This does not validate a live Kubernetes monitoring installation.

Ready backlog/overdue age, active slots, callback backlog, trace propagation and alerts remain separate S14 work. These corrections do not establish heavy-load capacity or Kubernetes readiness.
