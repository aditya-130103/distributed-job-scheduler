# Signed callback receiver

The shared Go package signs and verifies the scheduler's HMAC contract. The example in `cmd/receiver` verifies the raw request first, then commits an inbox record and a small business-result row in one PostgreSQL transaction. Concurrent duplicates return 204 without applying the business change again.

See [the signing design](../../docs/CALLBACK-SIGNING.md) for ownership, rotation, headers and failure handling. This is a receiving application example, not a full scheduler client SDK.

## Run a receiver

1. Use a separate PostgreSQL database owned by the receiving application. Apply `cmd/receiver/schema.sql` once using your normal database migration tooling. For local experimentation, use a disposable database; do not create example tables in the scheduler's presentation database.
2. In the scheduler dashboard, open **Settings → Callbacks**, select your application and **Stage signing key**. Save the one-time key ID and secret to your application's secret store.
3. Create a private JSON file using **Copy receiver configuration**. Its shape is:

   ```json
   {
     "<signing-key-uuid>": {"secret": "<one-time-whsec-secret>"}
   }
   ```

   Set permissions to `0600` and keep it outside Git. Never give the receiver the scheduler's infrastructure root keys or its submission API key for signature verification.
4. Configure and start the receiver from this directory:

   ```sh
   export RECEIVER_APPLICATION_ID='<application-uuid>'
   export RECEIVER_KEYS_FILE='/absolute/private/path/receiver-keys.json'
   # Supply RECEIVER_DATABASE_URL from your private runtime configuration.
   go run ./cmd/receiver
   ```

   By default it listens at `127.0.0.1:8090`, accepting `POST /callbacks`. Use `RECEIVER_ADDR` to change the binding. Hosted receivers need HTTPS through the receiving application's normal ingress.
5. Ask the platform operator to approve this receiver's exact origin and required IP ranges in the execution destination policy. When using containers, choose a hostname/address reachable from the notifier; its `localhost` is not your host's `localhost`.
6. Activate the staged key only after the receiver is ready. Submit a job with `callback_url` pointing to `/callbacks`, using the existing jobs API or dashboard. Inspect `/jobs/{id}/notification` for delivery status. A 204 means the receiver committed the inbox and result, including a previously committed duplicate.

No team, key, job or callback is seeded automatically.

## Rotate keys

Stage the replacement in Settings and merge it into the existing receiver file alongside the old key. Write a new private file, then rename it atomically over the old file. The receiver reloads this bounded file for each request, so no restart is needed. Do not replace the whole key ring with only the copied new entry during overlap.

Activate the new key, then set the old entry's `not_after` to the `retire_at` timestamp displayed by the key metadata API (RFC3339 UTC):

```json
{
  "<old-key-uuid>": {"secret": "<old-secret>", "not_after": "<retire_at>"},
  "<new-key-uuid>": {"secret": "<new-secret>"}
}
```

Remove the old entry after that time. For emergency revocation, remove it immediately and revoke it in the scheduler too. Revocation cannot erase a secret from a receiver, and already claimed sends may still arrive within their HTTP deadline.

## Processing guarantees

| Scenario | Result |
| --- | --- |
| Modified body, wrong application/key, bad timestamp, duplicate signature headers | 401; no business database write |
| Valid new event | Inbox and result committed together; 204 |
| Same event received concurrently or after receiver restart | Existing inbox recognized; 204 without another result |
| Same event ID with different signed content | 409; original result preserved |
| Business write fails | Entire transaction rolls back; 503 allows notifier retry |
| Key file temporarily unavailable | 503; no unauthenticated processing |

The timestamp window limits stale requests but cannot prevent duplicates inside the window. Keep inbox rows as long as event replay is allowed. The scheduler currently permits replay of exhausted notifications without an age cutoff, so this example deliberately does not delete inbox records. External effects such as charging a card or sending an email need downstream idempotency or an outbox; this example does not claim exactly-once external execution.

## Checks

`test/check.sh --integration` at the repository root includes this module. With `TEST_DATABASE_URL` pointing to disposable PostgreSQL, tests create and remove their own receiver schema. They cover concurrent delivery, reconnect, key rotation/removal, content conflict and transaction rollback. Protocol tests cover timestamp boundaries, header/body tampering and application isolation.
