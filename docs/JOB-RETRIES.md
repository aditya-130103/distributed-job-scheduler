# Durable job retries

Status: implemented and validated locally on 2026-12-30. This increment adds retry classification, delayed execution retries and persisted attempt history. Destination circuit breakers for jobs and callbacks are the agreed next increment and are not implemented yet; track their design and validation in [TODO](../TODO.md#next-increment--destination-circuit-breakers-s07s08s14).

## Problem and decisions

Immediate retries can exhaust a job's budget before its receiver recovers and amplify an outage. A sleeping worker goroutine would lose timing on restart and occupy an execution slot. Instead, record due times in PostgreSQL and reuse the transactional outbox.

| Decision | Reason |
|---|---|
| Keep waiting jobs pending with next_attempt_at | Existing status filters and cancellation remain compatible; the timestamp distinguishes a scheduled retry |
| Record job_attempts on claim and outcome | Operators can see actual starts, finishes, reasons and the scheduled next attempt |
| Commit outcome, next due time and outbox together | A crash cannot leave a retry without its publication obligation |
| Use the same PostgreSQL delay function for worker failures and expired leases | Recovery follows the same durable schedule without duplicated algorithms |
| Dispatcher waits for available_at; worker rechecks next_attempt_at | Delayed publication and duplicate/early deliveries cannot authorize early execution |
| Preserve submission defaults and fingerprints | Existing Idempotency-Key requests retain their meaning; explicit zero-on-create semantics remain a separate API compatibility change |

## Retry policy

| Outcome | Action |
|---|---|
| HTTP 2xx | Complete |
| HTTP 408, 425, 429; 5xx except 501 and 505 | Retry within max_retries |
| HTTP redirects, other 4xx, 501, 505, unexpected status | Permanent failure |
| Network error, request timeout, interrupted execution lease | Retry within budget |
| Invalid payload/type, denied execution destination or shell policy | Permanent failure |
| Trusted shell nonzero exit | Retry within budget; shell remains disabled by default |

The first retry waits 1–2 seconds, then 2–4, 4–8, and so on, with the exponential ceiling capped at 60 seconds. Equal jitter selects a delay between half the ceiling and the ceiling. Retry-After seconds or HTTP dates are honored for retryable HTTP failures as a minimum delay, capped at 15 minutes; malformed/past values are ignored. The selected delay is stored once and is not recalculated after restart. This is an earliest execution time, not a promise of exact wall-clock execution.

max_retries counts retries after attempt 0. Permanent failures stop even with budget remaining. Current creation defaults remain unchanged: omitted/zero max_retries selects three; stored zero budgets (for example, edited before execution) mean no retries. Callback delivery retains its own retry policy and never reruns the job.

```mermaid
flowchart TD
    Claim[Claim due PostgreSQL attempt and record start] --> Execute[Execute under lease and deadline]
    Execute --> Result{Outcome}
    Result -->|Success| Complete[Commit completed attempt and terminal notification]
    Result -->|Permanent or budget exhausted| Failed[Commit failed attempt, DLQ and terminal notification]
    Result -->|Temporary with budget| Retry[Commit attempt failure, next_attempt_at and outbox available_at]
    Retry --> Wait[Wait durably in PostgreSQL]
    Wait --> Due[Dispatcher publishes when due]
    Due --> Claim
```

## State and recovery

Migration 000011 adds next_attempt_at, job_attempts, and job_retry_delay_ms. Attempt numbers are zero-based in storage; the UI displays attempt 1 for stored attempt 0. Claim and history insertion are atomic. Outcome updates are fenced by execution token, current attempt and live lease; history and outbox/notification changes share that transaction. Recovery records execution_lease_expired for the old attempt and schedules the next using the same function. When recovering an execution started before this migration, its unknown start time remains null rather than fabricated.

Redis publication failures retry the existing outbox event and do not consume an execution retry. Delivery reconciliation only repairs due attempts and never moves publication ahead of next_attempt_at. An early delivery is left unacknowledged for reconciliation after the due time; it executes nothing and consumes no retry. Normal publication already waits for the due time. Cancelling a pending retry clears its due time; any later delivery fails the normal state guard.

Attempt history describes executions, not publication attempts. The latest 50 executions are exposed through GET /jobs/{id}/attempts under the same team/application authorization as the job. Old history is not backfilled. Retention remains future work; responses explicitly indicate when older attempts exist.

## Visibility

The dashboard shows the next retry time, the latest error while waiting, and attempt outcomes with start/finish, HTTP status, failure reason, retryability and scheduled retry time. Empty history and load failures have distinct messages. Logs include job/attempt identity, retryability, HTTP status, next_attempt_at and delay without full destination URLs or payloads. A terminal callback is created only on completion or final failure.

## Rollout and validation

Drain/stop older workers and stop old API dispatch/recovery processes before migration 000011. Apply the migration, then upgrade API, workers and dashboard together; older workers do not enforce due times or write attempt history. The notifier needs no behavior change. Keep the migration if reverting binaries: dropping history and due times loses information. Older API/workers must remain stopped while delayed retries exist; retaining the schema alone does not make old executors compatible. Prefer a forward fix.

Test failure classification, bounded jitter and Retry-After, atomic claim/history, rollback of outcomes/history/events, stale ownership, due-time guards, cancellation, scoped history and unchanged idempotency. Exercise a failing receiver that later recovers; restart services while waiting, lose Redis while scheduling, kill a worker, and verify one recorded attempt per claim plus terminal callback behavior. Use disposable fixtures and preserve presentation data. These checks do not claim measured heavy-load capacity.

### Validation evidence — 2026-12-30

| Check | Result |
|---|---|
| Five Go modules: integration tests, race detection and vet | Passed against disposable PostgreSQL and Redis; included atomic rollback, ownership, early delivery, cancellation and scoped history |
| Frontend lint, TypeScript and production image build | Passed; migration/API/worker images also built |
| Receiver returns 503 with Retry-After, then succeeds | Retry time persisted across API/worker restart, execution began after the stored due time, and one success callback arrived |
| HTTP 400 with retries remaining | One execution, permanent failure and a failure callback |
| Repeated HTTP 503 | Stopped when the retry budget was exhausted |
| Redis unavailable when an execution fails | Pending retry and outbox obligation persisted; restoring Redis delivered the retry without consuming an extra execution attempt |
| Worker killed during execution | Expired lease recorded the interrupted attempt and scheduled a delayed retry; replacement worker completed it |
| Logs | Retry decisions and due times were present; fixture API key was absent |
| Chrome with mocked API responses | Due time, temporary/permanent outcomes, attempt history, empty history and unavailable history rendered correctly without page errors |

Backend checks can be rerun with `TEST_DATABASE_URL=... TEST_REDIS_ADDR=... bash test/check.sh --integration` against disposable stores. The container fault scenarios used a separate Compose project and a controlled receiver; the browser scenarios used disposable display fixtures. They did not create jobs, identities or destinations in the presentation environment.

The local presentation stack was backed up and upgraded to clean schema version 11. User, team, application, job and audit counts stayed unchanged. API/dashboard returned HTTP 200 and updated service startup logs contained no errors.
