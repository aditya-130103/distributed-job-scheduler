# Durable job notifications

S07 design: send callbacks for completed and finally failed jobs. Execution retries and notification retries have independent ownership, budgets, and state. A notification retry never runs the job again. Callbacks are authenticated using [per-application signing keys](CALLBACK-SIGNING.md); destination authorization follows the [execution policy](EXECUTION-POLICY.md). Cancellation notifications remain a follow-up.

## Problem and chosen design

The old notifier read jobs:dlq, retried three times in memory, and acknowledged even when every HTTP send failed. Crashes stranded pending deliveries; slow destinations could create unlimited goroutines. Completed jobs generated no callback.

| Choice | Reason / tradeoff |
|---|---|
| Insert webhook_deliveries in the same transaction as the terminal job transition | The job outcome and obligation to notify commit together. Both worker completion and expired-execution exhaustion must do this. No callback is created for an intermediate execution retry or absent callback_url. |
| Let the notifier poll indexed due rows in PostgreSQL | Persistent retry timing and ownership use one authoritative store. Redis remains the execution queue; callback delivery no longer depends on DLQ receipts or acknowledgement. This adds bounded database polling and is not a claim of benchmarked callback throughput. |
| Keep jobs:dlq as job-failure history | Job failure and webhook exhaustion are different events. The new notifier does not consume this stream. Retention remains separate work. |
| Fixed worker slots; one short claim per free slot | Multiple notifier replicas share work with FOR UPDATE SKIP LOCKED. No network request occurs while holding a row lock, and no claimed batch waits behind busy slots. |
| Token and expiring claim | A crashed notifier's attempt becomes unknown and can be retried. An expired sender cannot overwrite a newer attempt. HTTP timeout is shorter than the claim lease. |
| Persist attempt history and next_attempt_at | Restarting preserves backoff and diagnostics. A crash consumes the reserved attempt because the receiver may already have acted. |
| Stable event ID, frozen URL/payload, at-least-once attempts | Retries and manual replay use the same ID and body. Receivers must durably deduplicate; a received callback with a lost response may be sent again. |

```mermaid
flowchart TD
    A[Worker completes or finally fails a job] --> T[One PostgreSQL transaction]
    R[Execution recovery exhausts retries] --> T
    T --> J[Persist terminal job outcome]
    T --> D[Insert notification when callback configured]
    D --> C[Free notifier slot claims a due row]
    C --> H[HTTP POST outside transaction]
    H --> S{Outcome}
    S -- 2xx --> OK[Persist delivered]
    S -- Temporary failure --> B[Persist retry time with backoff]
    B --> C
    S -- Permanent error or budget exhausted --> E[Persist exhausted for inspection/replay]
    C -- Process disappears --> L[Claim expires; record unknown attempt]
    L --> B
```

## Delivery contract

- Status: pending → in_flight → delivered, pending (retry), or exhausted. Job status stays completed/failed throughout notification processing.
- Eight reserved attempts per delivery/replay. Retry delay uses jitter between half and all of a capped exponential delay: 5 seconds initially, capped at 5 minutes. HTTP 408/425/429/5xx and transport failures retry; other non-2xx responses terminate delivery. Redirects are not followed. A valid Retry-After on retryable responses is respected up to 24 hours, persisted as a delay, and never shortens ordinary backoff.
- Default eight notifier slots, one-second idle polling, ten-second HTTP deadline. Lease length is the HTTP deadline plus 15 seconds. Database operations have bounded deadlines. Shutdown cancels sends and waits for slots to persist outcomes or leave recoverable claims.
- The payload preserves job_id, type, status, error, and string retry_count. failed_at is supplied on failures; occurred_at and event_id are present on both outcomes. Idempotency-Key and X-Scheduler-Event-ID headers contain event_id. A 2xx is receiver acceptance, not proof of downstream business processing.
- Attempt history records reservation time, completion time, HTTP status, and a bounded error category. Receiver bodies, URLs with credentials, and payloads are not logged. Claimed-but-unconfirmed attempts become unknown after lease expiry.

GET /jobs/{id}/notification returns delivery status and the latest 20 attempt records (404 if no notification exists). POST /jobs/{id}/notification/replay accepts only exhausted records, resets their per-replay attempt budget, increments replay_count, and preserves event ID/history. Concurrent replay requests cannot both succeed. Delivered or active deliveries return 409. These endpoints authorize through the owning job. Team viewers can inspect; operators and the owning application's key can replay. See [team access](TEAM-ACCESS.md). The historical rollout below covers S07; current binaries also require the ownership migration through 000008.

## Upgrade and rollback

1. Stop submissions, drain/stop workers, stop API recovery, and stop every old notifier. Mixing the old Redis notifier with the new sender can duplicate callbacks outside the new delivery tracking.
2. Apply migration 000006. It creates delivery and attempt tables without automatically notifying historical jobs. Existing terminal jobs have unknown notification history, so replaying them requires an explicit operator decision; old DLQ entries are not automatically imported.
3. Deploy the API and worker together so both terminal-transition paths create notifications. Deploy the notifier with PostgreSQL configuration; it no longer needs Redis. Start all services after migration.
4. Inspect notification state/attempts and monitor callback logs/metrics. Existing pending/running jobs produce notifications when updated services transition them to terminal states.

Before rollback, stop producers and notifiers, export pending/exhausted notification records, and decide their disposition. Migration downgrade removes delivery history and obligations. Keep 000006 while running any binary that references these tables.

## Configuration and use

| Setting | Default | Accepted range |
|---|---|---|
| NOTIFIER_CONCURRENCY | 8 | 1–64 slots per process |
| NOTIFIER_POLL_INTERVAL_SECONDS | 1 | 1–60 seconds, plus idle jitter |
| WEBHOOK_TIMEOUT_SECONDS | 10 | 1–60 seconds; claim lease is timeout + 15 seconds |

The notifier now needs DB_HOST, DB_PORT, DB_USER, DB_PASSWORD, and DB_NAME. Both Compose definitions and its Kubernetes Deployment supply these. Like the current other services, this development connection uses sslmode=disable; hosted TLS configuration remains a follow-up. METRICS_ADDR and LOG_LEVEL retain their existing meanings. Attempt budget (8) is persisted per delivery; backoff constants are not environment settings.

```bash
curl http://localhost:3001/jobs/JOB_UUID/notification
curl -X POST http://localhost:3001/jobs/JOB_UUID/notification/replay
```

Status reports the latest 20 attempt records, with newest replay/attempt first. Full history remains in webhook_attempts. A replay only changes notification state; the API never edits the associated job. Delivery counters are process-local operational signals; PostgreSQL contains the durable record. No dashboard notification page was added.

## Acceptance checks and results

Automated coverage tests completion and final failure (including execution-lease exhaustion), no callback for intermediate retries, and atomic rollback if notification insertion fails. It also tests concurrent claims, delayed retry across notifier reconstruction, HTTP timeouts/status policy, expired claims and stale finalization, maximum-attempt exhaustion, stable duplicate identity, bounded slots/shutdown, and controlled replay. All four backend modules passed test/check.sh --integration with race detection and go vet using disposable PostgreSQL/Redis. Both Compose configs and the notifier Kubernetes schema validate. Kubernetes rollout and callback throughput have not been tested.

Additional loopback process experiments used actual API, worker, and notifier binaries with a disposable database and receiver:

| Fault / scenario | Observed result |
|---|---|
| Receiver returns 503; stop notifier, stop Redis, restore receiver, restart notifier | Persisted notification resumed at attempt 2; event ID and body stayed unchanged; delivery completed with Redis still down |
| HTTP job exhausts its execution retries | Final failed callback delivered with retry_count and failed_at; notification status/history visible through the API |
| SIGKILL notifier after receiver acceptance but before outcome persistence | Claim expired naturally; previous attempt became unknown; replacement delivered attempt 2 with the same ID/body; receiver recorded one deduplicated effect |

For a development reproduction, use a controlled receiver that can switch between 503 and 204, submit a noop job with its callback URL, inspect notification status, restart only the notifier, switch the receiver to 204, and watch the same event become delivered. For the uncertain-delivery case, pause the receiver response after applying its deduplicated effect, kill the notifier, then allow responses and restart it. Expect lease expiry plus polling/backoff before retry. Use disposable data; do not send these drills to real customer callback endpoints.

Per-destination limits, scheduled retention, and callback throughput benchmarks remain future work. [Callback signing and rotation](CALLBACK-SIGNING.md) require migration 000014, a shared API/notifier root ring and owner-configured receiver keys; callbacks are never sent unsigned. The [execution policy](EXECUTION-POLICY.md) now requires operator-approved callback origins, validates all resolved IPs and refuses redirects/proxies. Private/local callbacks need explicit CIDR approval. Policy denial exhausts the delivery without sending; it does not retry a forbidden destination. A database outage pauses claiming/persistence; it does not authorize sending unclaimed work. Persistence failure after HTTP acceptance leaves an uncertain attempt that can later be repeated.
