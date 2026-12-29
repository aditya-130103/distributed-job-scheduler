# Durable dispatch: validation, rollout, and operating limits

Migration 000003 adds job_outbox and jobs.execution_token. Migration 000004 adds delivery receipts and inspection ownership/scheduling. See [architecture](ARCHITECTURE.md) for transaction boundaries and [TODO](../TODO.md) for remaining work.

The [Redis recovery design](REDIS-RECOVERY-DESIGN.md) explains the implemented inspection loop, fair scheduling, conditional repair, compatibility, and tradeoffs.

## Tests

The backend contains separate Go modules. From the repository root:

```bash
make test
```

This runs race tests and vet in each module. PostgreSQL/Redis tests skip when their fixture variables are absent. To require those tests, use disposable local services:

```bash
docker compose -f test/compose.yaml up -d --wait
export TEST_DATABASE_URL='postgres://scheduler_test:scheduler_test@127.0.0.1:55432/scheduler_test?sslmode=disable'
export TEST_REDIS_ADDR='127.0.0.1:56379'
make integration
docker compose -f test/compose.yaml down
```

The fixtures use loopback ports separate from the application stack and ephemeral database storage. PostgreSQL tests create/drop unique schemas; Redis tests clear the jobs and jobs:dlq keys. Do not point them at application data. Tests run sequentially across modules because they share those stream names. When fixture variables are supplied, unreachable dependencies fail the tests instead of silently skipping them. GitHub Actions runs this required-fixture target on pushes and pull requests.

Coverage includes:

- Migration reapplication/rollback, outbox constraints, and rollback of a job plus event.
- Submission without a usable Redis client, publication retry, and dispatcher restart after a successful but unconfirmed publish.
- Concurrent dispatcher claims and fencing of stale dispatcher confirmation.
- Duplicate worker deliveries, old attempts, cancelled/terminal work, and current database payloads in place of legacy snapshots.
- Atomic retry/DLQ events, failure to persist an outcome without acknowledging it, and stale execution-token rejection.
- Cancellation versus claim arbitration, HTTP status/deadline handling, bounded worker slots, and graceful draining of active work.
- Published entry/stream loss, healthy backlog beyond the inspection batch, recent/abandoned/untracked deliveries, unknown Redis state, legacy receipt bootstrap, and reused message IDs.
- Ineligible-state exclusions, stale inspections after claim/cancellation/new publication, concurrent reservations, and expired-inspector fencing.
- Runtime worker/notifier recovery after stream/group deletion without restarting the consumer; notifier coverage is consumption recovery, not callback durability.

A previous local smoke test on 2026-12-29 verified acceptance with Redis absent and publication after API restart and Redis restoration, including dispatcher claim expiry. The new data-loss experiment below verifies recovery after confirmed publication. Both are additional process checks, outside make integration. Kubernetes rollout/load behavior has not been validated.

## Manual Redis data-loss experiment

Run this only against a disposable development deployment. Use a dedicated Redis with persistence disabled, a separate database, and a local HTTP counting endpoint. Keep logs outside application source code.

1. Apply all migrations; start the API with RECONCILE_AFTER_SECONDS=5 and RECONCILE_INTERVAL_SECONDS=1. Start one worker, and verify a warm-up job completes.
2. Pause the owned worker process with SIGSTOP (or use docker compose pause worker-service on the disposable stack).
3. Disconnect the paused worker's Redis connection before publishing. On a dedicated disposable Redis, CLIENT KILL TYPE normal SKIPME yes disconnects existing clients. This matters: pausing execution alone leaves an outstanding XREADGROUP socket which could buffer a delivery even after Redis restarts.
4. Submit an http_call job to the counting endpoint. Record job_outbox.id, redis_message_id, publish_attempts, and jobs.retry_count. Wait until published_at is set while the job is pending.
5. Restart only that disposable Redis with no saved state. Resume the same worker process; keep the API running.
6. Verify delivery.rearmed with reason=missing, a new outbox.published receipt, then job.completed. Confirm the same event ID, unchanged execution attempt, increased publication count, and one target invocation in this scenario.
7. Stop the owned processes and remove the disposable database/fixtures.

Recorded local result, 2026-12-29: **completed in 5.42 seconds after Redis restart**, same API/worker PIDs, publication count 1 → 2, execution attempt 0 → 0, same event ID, changed receipt, and one HTTP target invocation. This used short test settings; it is not a default recovery-latency SLA or an exactly-once guarantee.

For a simpler stream-loss check, pause/disconnect the worker as above, wait for publication, then DEL jobs on the disposable Redis and resume. Automated integration tests cover this case and group-only loss separately.

## Upgrade from the old snapshot-based worker

1. Back up PostgreSQL and inspect existing pending work. Pause submissions and let old workers finish active executions before stopping the old API/workers. Old workers did not implement safe claims or reliable shutdown; do not assume an old running job is safe to replay.
2. Build the updated API, worker, notifier, and migration images. Apply migrations through 000004 before starting new application binaries. Reapplying all migrations is safe: ErrNoChange is treated as success.
3. Start the updated API and workers together. The new publisher sends identifiers, which old workers cannot execute correctly. Do not perform a mixed old/new rolling deployment for this protocol change.
4. Observe outbox backlog, recovery metrics, and job transitions. New workers understand legacy retry_count snapshots but load PostgreSQL payloads. Published current pending attempts without a receipt receive a guarded bootstrap replay after grace; existing duplicates are subject to normal claims. Jobs without a matching outbox event are not backfilled automatically. Running jobs and terminal/malformed PEL remnants are outside this recovery mechanism.

For an existing 000003 deployment, apply the additive 000004 migration first, then update API/worker/notifier binaries. The message envelope is unchanged. Upgrade all publishers to establish receipts; mixed older publishers may leave NULL receipts that require bootstrap replay. Before rolling back 000004, stop all API binaries that reference its columns. The index is created normally, so plan a migration window for a large active jobs table rather than assuming an online index build.

For a stopped development Compose stack, the build/migration commands are:

```bash
docker compose build db api-service worker-service notifier-service
docker compose run --rm db
docker compose up -d api-service worker-service notifier-service
```

These commands are not a backup or an automatic reconciliation procedure. Existing deployments still need durable data volumes and restore testing. Do not downgrade the database while updated producers/workers are active; dropping the outbox removes publication history and pending obligations.

## Runtime settings

| Setting | Default | Meaning |
|---|---|---|
| HTTP_ADDR | :3001 | API listener; a loopback address can be used for local process tests |
| WORKER_CONCURRENCY | 8 | Execution slots per worker process; allowed range 1–128 |
| timeout_seconds | 30 | Job deadline; creation value 0 selects the default, maximum 3600 |
| Dispatch batch | 16 | Maximum events claimed per polling iteration |
| Dispatch claim | 60 seconds | Time before another dispatcher may reclaim unfinished publication |
| Dispatch retry | Jittered, capped at 60 seconds | Backoff after failed/uncertain Redis publication |
| Worker drain | 20 seconds, then short cancellation wait | Bound for active jobs during SIGTERM |
| RECONCILE_AFTER_SECONDS | 60 | Publication grace, PEL idle threshold, and normal recheck delay; range 5–86400 |
| RECONCILE_INTERVAL_SECONDS | 10 | Delay after a recovery pass plus 0–20% jitter; range 1–300 |
| RECONCILE_BATCH_SIZE | 64 | Maximum inspection candidates per pass; range 1–256 |
| Inspection reservation / pass deadline | 30 / 10 seconds | Expiry for interrupted inspectors / maximum pass duration |

Publication batch/lease settings remain code constants. Recovery settings are parsed at startup, validated, and passed through both Compose definitions. The API requires PostgreSQL at startup; Redis outages affect dispatch/inspection rather than acceptance. Worker/notifier startup requires Redis; running consumers recreate missing groups at 0 and retry reads with backoff.

## Observe dispatch

API metrics include outbox_publications_total, outbox_publication_failures_total, outbox_pending_events, and outbox_oldest_pending_seconds. Backlog gauges represent shared database state on every API replica; aggregate those gauges with max rather than sum. Publication counters include duplicate attempts confirmed by Redis and are not counts of unique completed jobs.

delivery_inspections_total{outcome} separates healthy, unknown, missing, abandoned, legacy, and stale observations. delivery_repairs_total{reason} counts committed repairs. These have bounded labels; job/event IDs appear in logs. The unpublished backlog gauge does not include published-but-pending jobs waiting for inspection. Healthy inspection logs are DEBUG; repairs and degraded checks are visible at WARN.

Inspect durable publication state with:

```sql
SELECT id, job_id, attempt, topic, publish_attempts,
       available_at, claim_until, last_error
FROM job_outbox
WHERE published_at IS NULL
ORDER BY available_at, created_at;
```

During a Redis outage, backlog is expected to grow. After recovery, eligible events should publish automatically; claims from stopped dispatchers can take up to 60 seconds to expire. Persistent database/encoding errors remain visible in logs and last_error. Published events are retained and stream trimming is disabled until a safe retention policy is added, so storage must be monitored.

The KEDA Redis Streams trigger uses consumer-group lag (lagCount) instead of pendingEntriesCount: bounded workers leave unread jobs in the stream rather than pulling them all into pending. This requires Redis 7 and is supported by the repository's KEDA 2.16 setup. Configuration compatibility was checked against the official KEDA 2.16 Redis Streams documentation; live scaling remains untested. Install one autoscaling owner for the worker Deployment.

## What still needs manual investigation

Running jobs left by a dead worker or failed outcome write remain visible; the worker-lease milestone will automate recovery. Before resetting one, determine whether its external side effect happened. Current pending attempts with matching outbox events now have delivery recovery. Missing outbox obligations, lost callbacks, and safe cleanup of old stream/PEL history still require separate policies.

This milestone does not provide tenant authentication, shell sandboxing, durable callback delivery, exactly-once external effects, or automatic recovery of all accepted work. It establishes atomic acceptance, retryable publication, and guarded execution transitions for the next changes to build on.
