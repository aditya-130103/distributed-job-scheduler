# Following a job through the services

The API, worker, and notifier emit JSON to stdout. Set `LOG_LEVEL` to `DEBUG`, `INFO` (default), `WARN`, or `ERROR` before starting a service. A restart is required to change the level. Each record includes an RFC3339 timestamp with timezone, level, event name in `msg`, service, instance, and process ID.

## Correlation and event meanings

Start with `job_id` from the submission response or dashboard. The API also returns `X-Request-ID`, and its `job.accepted` record links that request to the job. Request IDs are server-generated and are not persisted through the queue; job IDs provide the cross-service link.

| Field | Meaning |
|---|---|
| team_id / application_id | Authorized request scope; application_id is empty for a team-wide selector |
| user_id / key_id | Authenticated actor UUID; credentials, cookies and OAuth codes are never logged |
| job_id | Stable job identifier across submission, retries, and callback delivery |
| attempt | Zero-based execution generation: initial attempt is 0 |
| event_id | Execution publication ID or notification delivery ID, according to the event; retries preserve the corresponding ID |
| message_id | Redis delivery identifier; a replay can have a new one |
| execution_token | Ownership identifier for a particular execution claim |
| publish_attempt | Publication retries, separate from job execution retries |
| callback_attempt | Reserved webhook delivery attempt, starting at 1 within each replay |
| replay_count | Operator replay generation; attempt history and notification event ID are preserved |
| duration_ms | Duration of the named operation, not total queue waiting time |
| job_age_ms | Time since original job submission at claim; includes earlier retries |

Normal success:

```text
job.accepted → outbox.published → job.started → job.completed → delivery.acknowledged
```

An exhausted failure:

```text
job.started → job.execution_failed → job.retry_scheduled → delivery.acknowledged
outbox.published → job.started → job.execution_failed → job.failed → delivery.acknowledged
callback.started → callback.outcome_committed (status=delivered, pending, or exhausted)
```

`job.accepted` is logged after the job/outbox transaction commits. `job.completed`, `job.retry_scheduled`, and `job.failed` are logged after the outcome transaction commits. `job.execution_failed` alone does not mean the durable outcome has been stored. `outbox.published` means Redis accepted XADD; SQL confirmation follows and is visible as `outbox.confirmed` at DEBUG. A later `outbox.record_failed` can lead to replay.

Completed and finally failed jobs with a callback URL create webhook_deliveries in their outcome transaction. The notifier polls this table independently of Redis; a callback can appear before a worker log reaches the collector. GET /jobs/{id}/notification exposes persisted state and the latest 20 attempts. POST /jobs/{id}/notification/replay accepts only exhausted deliveries. See [notification operation](WEBHOOK-DELIVERY.md).

The worker can begin before the publisher's log line arrives in a log collector. Cross-process log arrival order is not a causal guarantee; use identifiers, attempts, timestamps, and the database state together.

## Triage

| Observation | Interpretation and next check |
|---|---|
| Accepted, no publication | Inspect unpublished outbox rows, retry_delay_ms, and dispatcher claims; interrupted claims can take 60 seconds to expire |
| Published, no execution start | Inspect unread Redis group lag and worker capacity; published events can wait for a free slot |
| delivery.rearmed | Recovery committed same-attempt redelivery; reason distinguishes missing, abandoned, untracked, identity mismatch, or legacy receipt bootstrap |
| delivery.inspection_degraded | Delivery state could not be established or repair failed; check dependency errors; unknown is not proof of message loss |
| delivery.old_ack_failed | Replacement obligation is committed, but old PEL cleanup failed; publication can continue |
| stream.group_created | Group was created at 0; retained history may replay; workers apply durable attempt guards |
| execution.lease_renewal_failed | Database renewal failed or its result is uncertain; worker retries only within its remaining ownership allowance |
| execution.lease_lost | Local execution is being cancelled; expiry or ownership change prevents old-owner outcome writes |
| execution.recovered | Expired execution became the next pending attempt or terminal failure; its retry/DLQ outbox event is committed even if Redis is down |
| execution.recovery_failed | Recovery database transaction failed; inspect error, constraints, and dependency health |
| execution.policy_loaded | Startup settings accepted; inspect shell_enabled and approved_origins counts |
| job.submission_replayed | An authorized POST retry returned the existing job; no new job/outbox event |
| job.submission_conflict | The same application/key was reused with changed content; return 409 and preserve the original job |
| job.rejected | Admission policy refused a create/edit; inspect reason and authorized scope, with no job/outbox mutation |
| job.execution_blocked | Queued work violates the current policy; inspect reason, then confirm job.failed/outcome commit |
| job.circuit_deferred / callback.circuit_deferred | Work waits for an unhealthy destination or occupied recovery probe; inspect circuit_state and next_attempt_at; no attempt consumed |
| circuit.observed | Committed destination observation; opened/closed/stale identifies state transitions or ignored older owners |
| job.circuit_wait_expired / callback.circuit_wait_expired | Maximum circuit wait elapsed; job failed or callback exhausted without inventing an HTTP attempt |
| job.claim_deferred | Delivery arrived before the durable retry time; no execution/acknowledgement; recovery handles it when due |
| job.retry_scheduled | Failed attempt, next due time and outbox committed together; inspect reason, HTTP status and retry_delay_ms |
| job.claim_skipped / delivery.skipped | Current durable state or attempt is ineligible; inspect current_status and current_attempt |
| job.execution_failed then job.retry_scheduled | The attempt failed, but another execution is durably queued |
| job.failed | Retries are exhausted or a permanent HTTP/payload/policy failure occurred; DLQ history and any configured notification obligation committed |
| job.outcome_commit_failed | Result is uncommitted or uncertain; a remaining running lease can expire and trigger recovery. Check durable state and receiver idempotency before manual replay |
| delivery.ack_failed | Durable outcome handling succeeded; Redis tracking may still show the entry as pending |
| callback.outcome_committed | Delivered, scheduled for retry (pending), or exhausted; inspect HTTP status, reason, and retry_delay_ms |
| callback.claim_recovered | Previous attempt became unknown after expiry; delivery is pending or exhausted according to its budget |
| callback.processing_failed | Claim/outcome persistence failed or ownership was lost; inspect durable state before replaying |
| callback.replay_requested | Exhausted delivery rearmed with the same event ID and an incremented replay_count |
| health.listener_failed / http.listener_failed | A running private/public listener failed; the service starts orderly shutdown. Bind failures instead fail startup; verify METRICS_ADDR/HTTP_ADDR and port ownership |
| service.draining | Readiness disabled and new acquisition stopped; drain_seconds is the active-work budget |
| service.drain_expired | Active work exceeded the budget and was cancelled; inspect recovery and durable job/callback state |
| service.work_shutdown_incomplete / service.background_shutdown_incomplete / service.maintenance_shutdown_incomplete | Cancellation did not settle within its bounded wait; durable claims may still require recovery |
| service.shutdown_deadline | Total shutdown exceeded 35 seconds, including connection cleanup; process exits nonzero before the runtime's 40-second SIGKILL deadline |
| delivery.quarantined | Sanitized evidence committed; inspect stream/message ID, bounded reason, record_created and acknowledged; job state is unchanged |
| delivery.quarantine_failed | Evidence or acknowledgement failed; inspect durable record and pending tracking; uncommitted quarantine is never acknowledged |
| stream.maintenance_degraded | Bounded maintenance pass encountered a dependency error; protected entries remain |
| stream.entry_deleted | DEBUG: an eligible old entry passed terminal/quarantine and consumer-group checks |

Failures intentionally produced by a workload are WARN-level job events. Infrastructure failures such as failed claims, outcome writes, acknowledgements, or metrics listeners are ERROR-level events. Successful GET polling and detailed dispatcher steps are DEBUG to avoid burying lifecycle records. Request duration metrics now use route templates rather than job-specific paths.

Recovery repairs and degraded inspections are WARN; healthy per-entry observations and superseded repairs are DEBUG. API /metrics includes delivery_inspections_total and delivery_repairs_total with bounded outcome/reason labels. Correlate delivery.rearmed → outbox.published → job.started using job_id, event_id, and attempt. See [recovery design](REDIS-RECOVERY-DESIGN.md) for thresholds and exclusions.

These structured events omit job payloads, HTTP destinations, callback URLs, submission keys and request fingerprints. Policy and HTTP transport errors use sanitized reason codes; URLs, query strings and credentials are omitted. Trusted shell jobs still inherit stdout/stderr; their command output is not covered by this redaction or guaranteed to be JSON.

## Reading local logs

For Compose deployments, use `docker compose logs -f api-service worker-service notifier-service`. For Kubernetes, use `kubectl logs` for the relevant pod. Logs are emitted to service stdout; this change does not add a logs API or dashboard Logs page. The [validation guide](DURABLE-DISPATCH.md) includes automated test commands and a manual Redis data-loss experiment.

When worker and notifier share a host, use separate metrics addresses, for example `METRICS_ADDR=127.0.0.1:9091` and `METRICS_ADDR=127.0.0.1:9092`. Each still defaults to `:9091` for separate-container deployments.

For logs saved by service, follow them with `tail -F`. With jq installed, reconstruct one job chronologically:

```bash
jq -s --arg id 'JOB_UUID' \
  'map(select(.job_id == $id)) | sort_by(.time)[]' \
  api.log worker.log notifier.log
```

## Remaining support work

See [lifecycle metrics](LIFECYCLE-METRICS.md) for committed attempt/retry/terminal counters, executor duration, rate units and the limits of process-local observations. Grafana aggregates API and worker observations across replicas. Recent dashboard outcomes explicitly describe their sample; unavailable data does not display as an empty queue. Ready backlog, slot utilization and alerting remain open.

- Add retention and historical pagination for job_attempts. The dashboard now shows the latest 50 durable execution attempts with start/finish and retry timing. A complete publication/event timeline remains separate; old executions are not backfilled.
- Alert on repeated execution recovery/renewal failures and identify legacy unleased running rows. Use the [worker recovery procedure](DURABLE-DISPATCH.md#manual-worker-crash-and-redis-outage-experiment) to reproduce interrupted execution.
- Add alerts for old pending notifications and exhausted deliveries; define retention for persisted callback attempts. Per-destination capacity limits remain pending; callback signing and destination authorization are implemented.
- Add centralized collection, retention/rotation, and alerts for old outbox events, stale running claims, unread lag, and pending-entry age. Local demo log files are not rotated.
- Add readiness endpoints and actual dependency health to the UI. The recent-outcomes card summarizes jobs and does not test dependencies.
- Add a dashboard support Logs page only with authenticated access and a real log/event backend. Team settings and signing-key management are implemented.
- Separate read-path database failures from genuine 404 responses and return stable API error codes. Audit all HTTP rejection logs without recording submitted payloads.
- Measure existing scoped pagination/summary queries at realistic cardinality before using the UI for large histories.

See [durable dispatch limits](DURABLE-DISPATCH.md) and [architecture](ARCHITECTURE.md). Logs do not provide exactly-once external effects; interrupted execution recovery depends on the implemented database leases and durable outbox.

## Callback authentication support

`callback.started` includes `application_id` and `signing_key_id` alongside the durable event/job IDs. `callback.signing_deferred` means the pending callback has no usable active key/root; inspect owner key metadata and API/notifier root configuration. It is not an HTTP failure and consumes no delivery attempt. The notification API exposes `deferred_reason=signing_key_unavailable` and its next check time. Never log root values, signing secrets, full signature headers or receiver key files. See [signing operations](CALLBACK-SIGNING.md).
