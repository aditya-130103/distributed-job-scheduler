# Destination circuit breakers

Status: implemented and validated locally. Retries protect one execution; circuit breakers coordinate traffic from many executions to an unhealthy receiver.

| Decision | Reason |
|---|---|
| PostgreSQL circuit per canonical origin and traffic kind (job or callback) | Pods share state and commit claims/deferrals/outcomes with the same durable store |
| Paths share an origin; jobs and callbacks have separate circuits | Bounded state and callback/job isolation; independent paths sharing a circuit is a documented tradeoff |
| Gate before recording an attempt | Skipping HTTP consumes no attempt |
| Five outage failures within one minute, reset by a successful response | Small initial policy; tune from measurements |
| Open for 30 seconds, then lease one probe | Prevent simultaneous recovery probes across pods |
| Fence observations by generation and probe token | Older requests cannot close a newer circuit |
| One-hour limit since first deferral per job/callback replay | Terminal circuit_wait_expired prevents indefinite waiting |

Connection failures, request timeouts, HTTP 408 and 5xx except 501/505 count as outages. HTTP 429/425, other permanent errors, policy denials, local cancellation and expired worker leases do not trip circuits. Existing retry/Retry-After policies still apply. A 2xx probe closes the circuit; a neutral probe returns it to cooldown without adding a failure. Already admitted requests can remain in flight after opening. Probe expiry permits another probe but cannot prove an old external request stopped; receivers still need idempotency.

~~~mermaid
flowchart TD
 Due[Due job or callback] --> Gate{Circuit gate in claim transaction}
 Gate -->|Closed| Claim[Record attempt and claim]
 Gate -->|Cooldown elapsed| Probe[Lease one probe and claim]
 Gate -->|Open or live probe| Defer[Persist due time and reason without an attempt]
 Defer --> Wait[Wait in PostgreSQL]
 Wait --> Due
 Claim --> HTTP[Send HTTP outside transaction]
 Probe --> HTTP
 HTTP --> Finish[Commit outcome and fenced circuit observation]
~~~

Deferred jobs update due time and rearm the same outbox event atomically before Redis acknowledgement. Old publisher tokens are invalidated. Callback deferral changes due time without incrementing attempt_count. Database failure authorizes neither sending nor acknowledgement of uncommitted deferral. Rows are locked job/delivery first, then circuit; never hold locks during HTTP. A hot origin adds coordination contention that must be measured.

Waiting expires without inventing execution history: a job becomes failed with DLQ and any terminal callback; a callback becomes exhausted. Explicit callback replay resets deferral timing. Pending cancellation remains supported.

Responses and the dashboard distinguish circuit waiting from retries. Logs include origin/traffic/state/due time without full URLs; metrics use bounded outcomes, not destination labels. Validate classification, isolation, concurrent probes, stale/expired owners, rollback, zero attempt consumption, wait expiry, cancellation, replay, restarts and real receiver recovery.

## Rollout

Build images, drain workers/notifier and stop API dispatch/recovery. Back up PostgreSQL, apply migration 000012, then start updated API/workers/notifier/dashboard together. Preserve existing stores. Circuits start closed. Old executors bypass gates and must not coexist with the new protocol. Prefer forward fixes; retaining schema does not make old binaries compatible.


## Validation results

| Check | Result |
|---|---|
| Six Go modules: integration, race detector and vet | Passed, including transactional rollback and scoped cancellation/replay |
| Concurrent admission | One recovery probe across competing claimers; other origins and traffic kinds stay independent |
| Stale/expired probe | Old observations cannot close a newer circuit; an expired probe can be replaced |
| Worker and notifier deferral | Persists due time/reason without an HTTP attempt; maximum wait terminates visibly |
| Two workers and two notifiers with a controlled receiver | Shared cooldown survived restarts; one probe ran and accepted work drained after recovery |
| Probe-owner pod killed | Execution recovery preserved the retry; another worker waited for probe expiry and completed it |
| Browser and production build | Open/probe waiting differs from retries; history/error states remain usable; no page errors |

The container checks used a disposable project and explicit receiver approval. Some fixture due times were advanced to exercise transitions quickly; the probe-owner crash check waited for actual lease expiry. This verifies recovery behavior, not sustained-load capacity. Thresholds are initial defaults in the shared module; configurable policies and tuning under measured load remain follow-up work. No presentation identities or jobs were seeded.
