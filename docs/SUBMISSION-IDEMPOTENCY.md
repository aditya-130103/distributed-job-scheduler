# Idempotent job submission

Status: implemented and validated locally on 2026-12-30. This increment protects POST /jobs retries; delayed execution retries and quotas remain separate work.

## Problem

The API can commit a job and its outbox event, then lose the response before the application receives it. Retrying POST /jobs currently creates a new job ID. Worker claim fencing cannot deduplicate two different jobs.

The client supplies one Idempotency-Key per intended submission and reuses it after a timeout or uncertain result. The application scope comes from the authenticated request; rotating an application API key does not reset submission identity.

| Request | Result |
|---|---|
| First valid request with a key | 201; create one job and one initial outbox event |
| Same application, key and normalized request | 200; return the original job's current state, Idempotency-Replayed: true |
| Same application/key, different normalized request | 409 idempotency_key_conflict; no change |
| Same key in another application | Independent submission |
| No key | Existing behaviour: each request creates a new job |
| Invalid or multiple key headers | 400; no records created |

Keys are case-sensitive, 1–128 ASCII letters, digits, dots, underscores, colons or hyphens. UUIDs are recommended. Never reuse a key for different work or generate a fresh key on each network retry. The key is not an authentication credential.

## Storage and concurrency

Add nullable submission_key_hash and submission_request_hash columns to jobs. Store SHA-256 hashes, never the raw key. A unique partial index on (application_id, submission_key_hash) is the authority across all API replicas. Existing jobs have neither hash. A constraint requires both hashes together and a trigger keeps them immutable.

```mermaid
flowchart TD
    Request[POST /jobs with stable key] --> Auth[Authenticate and authorize application]
    Auth --> Normalize[Apply defaults and fingerprint original request]
    Normalize --> Existing{Matching application and key?}
    Existing -->|Yes| Compare{Same fingerprint?}
    Compare -->|Yes| Replay[Return original job's current state]
    Compare -->|No| Conflict[409 Conflict]
    Existing -->|No| Validate[Validate current execution policy]
    Validate --> Insert[Insert job under unique index]
    Insert -->|Created| Outbox[Insert initial outbox event]
    Outbox --> Commit[Commit both together]
    Insert -->|Concurrent request won| Compare
```

The initial lookup is only an optimization; INSERT ON CONFLICT and PostgreSQL uniqueness resolve races. A loser reads the committed winner in a subsequent statement. If the winner rolls back, another insert can succeed. No Redis lock, process-local mutex or separate idempotency table is required. The existing request deadline bounds waiting; after an uncertain result the client retries with the same key.

Job creation, identity hashes and initial outbox insertion share one transaction. Outbox failure rolls everything back. A replay creates no event, consumes no execution retry and does not reset a completed/cancelled/failed job. Only new jobs increment submission metrics.

## Fingerprint and authorization

Fingerprint version 1 covers job type, payload, max_retries, timeout_seconds and callback_url after current creation defaults. Canonical JSON sorts object keys and ignores whitespace, while preserving array order and exact number spellings without float conversion. For example, 1 and 1.0 are deliberately distinct; changed URLs are not silently normalized into the same request. The resolved application ID scopes the key independently of how it was selected in the request.

The fingerprint represents the original submission and never changes when a job is edited or executed. A matching replay returns current job state, not a cached initial response. Authentication and current submission authorization apply to every replay. A matching existing job can be returned after an execution-policy change: it creates no new work, and workers/notifiers still enforce current policy. An unapproved new submission is rejected and reserves no key.

Protection lasts while the job record exists. There is no automatic expiry in this increment. Future retention must explicitly account for this boundary; deleting a record removes its deduplication protection. Clients should use globally unique operation keys and never intentionally recycle them. Old jobs cannot be retroactively deduplicated.

## Dashboard and application clients

The dashboard creates a UUID for a submission, retains it when retrying unchanged form content, and sends it through the same-origin proxy. Changed content receives a new key. An in-flight guard prevents overlapping button submissions. Keys are held in memory for the mounted form; reload/navigation starts a new submission. Applications needing recovery across restarts must persist their operation key themselves.

```sh
curl -H "Authorization: Bearer $SCHEDULER_API_KEY" \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: invoice-order-123' \
  -d '{"type":"noop","payload":{"order_id":"123"}}' \
  http://localhost:3101/jobs
```

Repeat the same command to retrieve the original job. Changing order_id while retaining the key returns 409. A new intended job requires a new key. This submission key is separate from the outbound HTTP Idempotency-Key (job ID) and callback Idempotency-Key (notification event ID). External receivers must still deduplicate side effects.

## Migration, logs and validation

Apply migration 000010 before deploying the updated API and dashboard. The migration is additive and existing jobs remain valid. Upgrade all API replicas before claiming idempotency support; older binaries ignore the header. Worker/notifier behaviour does not change. Keep the additive columns if rolling binaries back; dropping this migration permanently loses stored submission identities.

job.accepted logs new durable work. job.submission_replayed links a retry's request ID to the original job. job.submission_conflict reports key reuse with changed content. Never log raw keys, fingerprints, payloads or URLs.

Validate concurrent identical and conflicting requests, rollback/retry, application isolation, key rotation/revocation, membership changes, defaults/JSON normalization, edits/terminal states, Redis outage, restart recovery and dashboard/proxy header forwarding. Use disposable PostgreSQL/Redis and test identities; preserve the presentation environment's data.

### Validation results

| Check | Result |
|---|---|
| Five Go modules: integration, race detection and vet | Passed; final API changes rechecked separately |
| Concurrent identical submissions in integration suite | Twenty requests produced one job and one initial outbox event |
| Conflicting requests, rollback, immutable identity and migration down/up | Passed |
| Scope, API-key rotation/revocation, disabled application and membership changes | Passed |
| Real containers with two API processes | Sixteen concurrent requests produced one job and one initial event |
| Discarded response followed by API restarts | Retry returned the original job with replay header |
| Redis outage | New submission and replay succeeded; one durable unpublished outbox event remained |
| Real Next proxy | Request/replay headers preserved; empty key rejected |
| Browser fixtures | Overlapping submits blocked, unchanged retry reused its key, changed content received a new key, replay navigated to original job |
| Dashboard lint/types/production build and migration/API images | Passed |
| Local rollout | Backup saved, migration 10 clean, existing user/team/application/job/audit counts unchanged |

Runtime experiments used disposable containers and fixtures. They establish correctness under these scenarios, not measured production throughput. No test jobs or identities were added to the presentation environment.
