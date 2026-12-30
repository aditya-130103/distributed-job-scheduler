# Callback signing

Callback retries already survive process failures. The missing trust boundary is at the receiver: knowing an event ID does not prove that the scheduler sent the request. Sign every delivery with an application-specific HMAC-SHA256 key, and verify the exact received bytes before processing them.

## Ownership and key storage

| Decision | Reason | Tradeoff |
| --- | --- | --- |
| Separate signing keys for each application | A receiver gets no job-submission privileges or access to another application's events | Owners configure their receiver before enabling callbacks |
| Owner session required to manage keys | Reuse team ownership, CSRF protection and atomic access audit | Application API keys cannot rotate signing keys |
| Derive 32-byte keys with HKDF-SHA256 | PostgreSQL stores identifiers and lifecycle metadata, never signing secrets | Root material is sensitive: compromise affects keys derived from that root |
| Versioned root ring in API/notifier secrets | API can reveal a new key once; notifier derives it when claiming work | Both services must receive the same ring before changing the active root |
| Stage, install, then activate | Receiver is ready before the first event uses the new key | Installation is confirmed by the owner, not automatically tested |
| Durable receiver inbox | Valid retries can arrive more than once | Inbox and business database changes must share a transaction |

Infrastructure configuration uses `WEBHOOK_SIGNING_ROOT_KEYS` (JSON object of root ID to base64-encoded 32-byte root) and `WEBHOOK_ACTIVE_SIGNING_ROOT_ID`. Only the API and notifier need them. Local initialization generates root material without creating application keys or replacing existing infrastructure credentials. Missing or malformed configuration prevents startup. Back up the ring separately from PostgreSQL, with restricted access.

The HKDF salt is `scheduler-webhook-signing-v1`; info is `application:<application UUID>\nkey:<key UUID>`. UUIDs are canonical lowercase strings. The owner receives `whsec_` followed by unpadded base64url of the derived bytes, once when staging. The list endpoint, database, audit and logs never include this secret. If that response is lost, revoke the pending key and stage another.

## Rotation flow

```mermaid
sequenceDiagram
    participant Owner
    participant API
    participant DB as PostgreSQL
    participant Receiver
    participant Notifier
    Owner->>API: Stage application signing key
    API->>DB: Pending key metadata + audit, one transaction
    API-->>Owner: Key ID and one-time secret
    Owner->>Receiver: Install new key alongside old key
    Owner->>API: Activate new key with overlap period
    API->>DB: Old active → retiring; pending → active; audit
    Notifier->>DB: Claim due callback and resolve active key
    Notifier->>Receiver: Signed raw body, fresh timestamp, stable event ID
    Receiver->>Receiver: Verify signature and timestamp
    Receiver->>Receiver: Insert inbox event + business change atomically
    Receiver-->>Notifier: 2xx, including already processed events
    Owner->>Receiver: Remove old key when overlap ends
```

At most one pending and one active key exist per application. Activation retires the previous active key with a default 60-minute overlap (allowed 5–1440 minutes). The notifier immediately uses the active key for new claims; overlap allows already claimed deliveries and receiver rollout. The receiver enforces the old key's `not_after` or removes it. The scheduler cannot remotely delete a receiver's secret.

Revocation stops new claims using a key. A claim already holding the key can send until its bounded HTTP deadline (at most 60 seconds). For emergency revocation, also remove the key from the receiver immediately. Revoking the only active key pauses callbacks until another is activated.

For infrastructure-root rotation: deploy the expanded ring to all API/notifier replicas first, change the active root, rotate each application's key through the same workflow, then remove the old root only after no pending/active keys reference it and retirement windows have elapsed. A removed root cannot be recovered from a database backup.

## Wire contract

| Header | Value |
| --- | --- |
| `X-Scheduler-Application-ID` | Owning application's UUID |
| `X-Scheduler-Key-ID` | Active signing-key UUID |
| `X-Scheduler-Timestamp` | Unix time in seconds, refreshed on every send |
| `X-Scheduler-Event-ID` | Durable notification UUID, stable across retry/replay |
| `X-Scheduler-Signature` | `v1=` plus lowercase hex HMAC-SHA256 |
| `Idempotency-Key` | Same notification UUID |

The signed bytes are `v1\n<application_id>\n<key_id>\n<timestamp>\n<event_id>\n<raw body>`. Do not parse and reserialize JSON before checking the signature. A receiver must check its expected application, reject duplicate/malformed headers and unknown versions/keys, compare MACs in constant time, and enforce a five-minute timestamp tolerance in both directions. The payload's `event_id` must match the signed header. HTTPS is still required for confidentiality on hosted deployments; HMAC is authentication, not encryption or nonrepudiation.

A valid signature does not prevent replay inside the tolerance window. Keep a durable inbox keyed by application and event ID for at least as long as the application permits notification replay. Never delete inbox records while old events can be replayed. The example receiver commits its inbox and example business result together; arbitrary external side effects still need their own idempotency or transactional outbox.

## Failure handling

| Situation | Behavior |
| --- | --- |
| New job or edit specifies callback without usable active key | Reject with actionable configuration error |
| Idempotent replay of previously accepted submission | Return original job before applying new admission checks |
| Existing due callback has no active key or required root | Keep pending, set `signing_key_unavailable`, check again in 30 seconds, spend no delivery attempt |
| Key becomes available | Next claim signs and sends normally |
| Receiver rejects bad signature | HTTP 4xx is permanent under existing retry classification; inspect setup then replay exhausted callback |
| Response lost after receiver committed | Retry same event ID; receiver returns 2xx without applying the change again |

Signing configuration wait has no independent expiry, so operators must watch pending callback age and repair configuration. An existing circuit-wait deadline still applies; waiting for a key never resets that deadline. The notification inspection API exposes `deferred_reason` and `next_attempt_at`; structured logs include event/application/key identifiers, never signatures, roots or secrets.

## Management API

Owner-session routes under `/teams/{team_id}/applications/{application_id}/webhook-keys`:

| Method/path | Purpose |
| --- | --- |
| `GET /` | List key metadata |
| `POST /` | Stage a pending key; return secret once |
| `POST /{key_id}/activate` | Activate with JSON `overlap_minutes` (default 60) |
| `DELETE /{key_id}` | Revoke pending, active or retiring key |

The dashboard's team settings → Callbacks provides the same workflow. Business applications still use their existing submission API keys. Destination approval remains an independent platform policy.

## Deployment and verification

Stop old notifiers before migration 000014 and roll out API/notifier with matching roots, so old replicas cannot continue unsigned sends. Existing applications start unconfigured; do not generate their keys automatically. Configure receivers and activate keys before resuming callback-producing traffic.

For the local platform, rerun `dev/platform.sh init`; it preserves existing credentials and roots. The generic Compose profiles require the same two signing variables in their private environment file. Kubernetes API/notifier deployments reference the `scheduler-webhooks` Secret. On first installation, generate a private env file without printing its values:

```sh
python3 - <<'PY'
import base64, json, os, pathlib, secrets
path = pathlib.Path('.local/webhooks.env')
path.parent.mkdir(exist_ok=True)
ring = json.dumps({'root-v1': base64.b64encode(secrets.token_bytes(32)).decode()})
fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
with os.fdopen(fd, 'w') as stream:
    stream.write('WEBHOOK_SIGNING_ROOT_KEYS=' + ring + '\nWEBHOOK_ACTIVE_SIGNING_ROOT_ID=root-v1\n')
PY
kubectl create secret generic scheduler-webhooks --from-env-file=.local/webhooks.env
```

Use the deployment's namespace. Preserve this file and back it up securely; do not generate replacement roots for an existing database. Hosted installations should provision the equivalent Secret through their secret manager, restrict RBAC and encrypt Kubernetes Secrets at rest. Root-ring expansion and removal require coordinated rollout as described above. These manifests configure the dependency; live Kubernetes signing rollout remains to be validated.

Tests cover body/header tampering, timestamp windows, application/key isolation, duplicate headers, durable duplicate processing, rollback, owner authorization, staged rotation, revoked/missing keys, attempt-free deferral and signed retries. Use disposable PostgreSQL/Redis fixtures, never the presentation platform's identities or jobs. Receiver setup and commands live in [the receiver example](../backend/webhooks/README.md).

## Completed local validation

- All seven Go modules passed PostgreSQL/Redis integration tests, race checks and vet; migration 000014 rolled back and reapplied without changing jobs.
- Dashboard lint and production build passed. Browser checks used a disposable authenticated API through the real dashboard proxy: staging, one-time display, activation, revocation, readable audit, application changes, delayed responses and unavailable-state handling.
- A disposable API, worker, two notifiers and the example receiver processed real jobs and signed callbacks. Missing signing keys spent no attempts. Receiver/notifier restarts preserved duplicate protection. Rotation accepted both installed keys during overlap and rejected the old key after removal.
- Runtime logs contained correlation identifiers and omitted signing roots, secrets and session material. These checks establish functional behavior, not sustained-load capacity or live Kubernetes rollout.
