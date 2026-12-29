# Durable dispatch: validation, rollout, and operating limits

Migration 000003 adds job_outbox and jobs.execution_token. The API and worker must be upgraded together. See [architecture](ARCHITECTURE.md) for transaction boundaries and [TODO](../TODO.md) for the remaining recovery work.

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

A separate local process-level smoke test on 2026-12-29 started the API with Redis absent, submitted a job, restarted the API, restored Redis, and started a worker. The accepted job completed. Recovery was allowed to include the dispatcher's 60-second ownership expiry. This smoke check is additional validation; it is not part of make integration. Kubernetes rollout/load behavior has not been validated by these tests. The notifier still has no automated tests.

## Upgrade from the old snapshot-based worker

1. Back up PostgreSQL and inspect existing pending work. Pause submissions and let old workers finish active executions before stopping the old API/workers. Old workers did not implement safe claims or reliable shutdown; do not assume an old running job is safe to replay.
2. Build the updated API, worker, and migration images. Apply migration 000003 before starting the new application binaries. Reapplying all migrations is safe: ErrNoChange is treated as success.
3. Start the updated API and workers together. The new publisher sends identifiers, which old workers cannot execute correctly. Do not perform a mixed old/new rolling deployment for this protocol change.
4. Observe outbox backlog and job transitions. New workers understand legacy retry_count snapshots but load the authoritative PostgreSQL payload. Already-abandoned Redis pending entries are not automatically reclaimed, and old pending database rows are not automatically backfilled into the outbox.

For a stopped development Compose stack, the build/migration commands are:

```bash
docker compose build db api-service worker-service
docker compose run --rm db
docker compose up -d api-service worker-service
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

Dispatch settings are currently code constants, not environment variables. The API still requires PostgreSQL at startup; Redis outages affect dispatch rather than acceptance. Worker startup requires Redis so it can create/join the consumer group.

## Observe dispatch

API metrics include outbox_publications_total, outbox_publication_failures_total, outbox_pending_events, and outbox_oldest_pending_seconds. Backlog gauges represent shared database state on every API replica; aggregate those gauges with max rather than sum. Publication counters include duplicate attempts confirmed by Redis and are not counts of unique completed jobs.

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

Running jobs left by a dead worker or failed outcome write remain visible; the worker-lease/reclaimer milestone will automate recovery. Before resetting or replaying such a job, determine whether its external side effect happened. Likewise, rebuilding delivery after Redis data loss must reconcile durable job state rather than replay every published event blindly.

This milestone does not provide tenant authentication, shell sandboxing, durable callback delivery, exactly-once external effects, or automatic recovery of all accepted work. It establishes atomic acceptance, retryable publication, and guarded execution transitions for the next changes to build on.
