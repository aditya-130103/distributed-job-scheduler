# Persistent storage and recovery

This is a single-instance development deployment, with persistent storage configured for PostgreSQL and Redis. It is not a highly available database installation.

## Why this change comes next

The outbox, delivery inspection, and worker leases recover work only while PostgreSQL retains the job and its publication obligations. Previously, Kubernetes pod replacement could erase that authoritative state. Storage durability belongs underneath the recovery logic.

| Decision | Reason and limit |
|---|---|
| Compose named volumes for both stores | Container replacement and ordinary `docker compose down` retain data. `down --volumes` / `make clean` deliberately delete it. |
| Single-replica Kubernetes StatefulSets with PVCs | Replacement pods reuse the same claim. PostgreSQL requests 5 GiB and Redis 1 GiB; these are development starting sizes, not measured capacity. |
| Retain claims on StatefulSet deletion or scale-down | Avoid deleting storage as a side effect of replacing a workload. Explicit PVC deletion and the PV reclaim policy remain destructive. |
| Existing `postgres` / `redis` ClusterIP services plus governing headless services | Application DNS stays unchanged; StatefulSets get stable pod identity. |
| Redis AOF with `appendfsync everysec`; automatic RDB snapshots disabled | Persist streams, groups, and acknowledgements across replacement. A crash can lose roughly the last second of writes under normal storage conditions; delivery reconciliation is still required. |
| Startup and readiness checks on both Kubernetes stores | Wait for the database/server to accept connections before routing traffic. These checks do not prove schema correctness, backups, or available capacity. |

```mermaid
flowchart LR
    API -->|Commit job and outbox| PG[PostgreSQL pod]
    PG --> PGV[(Retained PostgreSQL PVC)]
    API -->|Dispatch identifiers| Redis[Redis pod]
    Redis --> RV[(Retained Redis PVC / AOF)]
    Redis --> Worker
    Worker -->|Lease and outcome| PG
    PG -->|Logical backup| Backup[(Separate backup storage)]
```

Pods can be replaced; their claims must remain attached to the same data. Neither a PVC nor AOF protects against deleted volumes, corruption, or losing the underlying storage host. kind's local storage is tied to its node containers: deleting the cluster can lose the data. A failed node may leave a local-volume pod Pending. Production needs an appropriate storage/managed-database strategy, off-host backups, restore drills, capacity alerts, and agreed recovery objectives. Do not increase these StatefulSets' replicas to obtain HA: each replica would have its own independent database.

## Fresh installations

Compose: use the root `docker-compose.yaml` for the full stack or `backend/docker-compose.yaml` for backend-only development. Both define `postgres-data` and `redis-data`. Volume names are scoped to the Compose project; retain the same project name and entry point across restarts. Switching between the two defaults can select different volumes. PostgreSQL uses a `pgdata` subdirectory under its mount to avoid filesystem-root initialization problems. Changing initialization credentials does not change an existing database's users.

Kubernetes: check `kubectl get storageclass` for a working default provisioner before following [the deployment guide](KUBERNETES.md). If there is no default, set `storageClassName` in both claim templates to your provisioner's class before first apply. A PVC stuck Pending needs storage provisioning, not application restarts. Claim-template changes on an existing StatefulSet usually require a planned migration; they are not a general volume-resize mechanism.

```bash
kubectl apply -f k8s/storage/postgres-service.yaml -f k8s/storage/redis-service.yaml
kubectl apply -f k8s/storage/postgres.yaml -f k8s/storage/redis.yaml
kubectl rollout status statefulset/postgres --timeout=300s
kubectl rollout status statefulset/redis --timeout=300s
kubectl get pvc data-postgres-0 data-redis-0
```

Run database migrations before starting the application. Keep backups outside the repository, data volumes, and kind nodes. Restrict access: backups include task payloads and database contents.

## Upgrade an existing installation first

**Applying a new volume does not migrate old data.** Changing Kubernetes kind from Deployment to StatefulSet also leaves the old Deployment running. Never leave both controllers behind the same service selector.

1. Schedule a maintenance window. Stop submissions and the API (which also runs dispatch/recovery), drain then stop workers, and stop the notifier. Record replica counts and pause KEDA/HPA reconciliation before scaling workers down; otherwise autoscaling can restart writers. Resolve unknown in-flight external effects before replaying work.
2. While the old stores are still running, export PostgreSQL using the commands below and record job/outbox counts. For Redis, with every client writer stopped, run `redis-cli SAVE` and copy `/data/dump.rdb` out of the old container/pod. Record stream lengths and group state. Retain originals and verify the backups before removing anything. Redis snapshotting needs available disk space; check that `SAVE` succeeds.
3. Restore the PostgreSQL dump into a disposable database and compare the recorded rows/counts. Do not start the API/workers against this verification database.
4. Compose: stop the old stores, then recreate only PostgreSQL and Redis with the updated config under the original project name. Preserve old anonymous volumes until verification finishes; do not run `down --volumes` or prune them. The new named volumes begin empty and require restore.
5. Kubernetes: scale the old PostgreSQL/Redis Deployments to zero, wait for their pods to terminate, then delete those two Deployment objects. Keep the ClusterIP Services. Apply the new services and StatefulSets, and wait for readiness and Bound claims. The old PostgreSQL container filesystem may be gone after termination, so the verified backup is required before this step.
6. Restore PostgreSQL into the empty target database, with application writers still stopped. The initialization database has no scheduler schema yet. For example, pipe the dump to `pg_restore --exit-on-error --no-owner --no-privileges -U "$POSTGRES_USER" -d "$POSTGRES_DB"` inside the new PostgreSQL container. Restore the complete database, including migration metadata, then run the normal migration job. Do not blindly restore over populated tables.
7. Import the saved Redis snapshot using the procedure below. Confirm job/outbox counts, sample IDs, streams, and groups. Resume application services and the original autoscaler settings only after validation. Keep backups until the cutover is accepted.

If the installation has no data worth retaining, an explicit development reset can skip backup/restore. That is data deletion, not a migration.

### Import an old Redis RDB snapshot into AOF storage

Copying `dump.rdb` next to an existing AOF does not restore it: Redis prefers AOF when enabled. With all clients still stopped:

1. Temporarily start the new Redis with `--appendonly no --save ""` using a local Compose override or temporary StatefulSet args. Keep the same `/data` volume.
2. Copy the saved file to `/data/dump.rdb`, ensure the Redis user can read it, and restart that Redis container/pod with AOF still disabled. It loads the RDB. Verify `XLEN jobs`, `XLEN jobs:dlq`, and `XINFO GROUPS jobs` against the old snapshot (a stream may legitimately be absent).
3. Run `redis-cli CONFIG SET appendonly yes`. Wait until `INFO persistence` reports `aof_enabled:1`, `aof_rewrite_in_progress:0`, `aof_rewrite_scheduled:0`, `aof_last_bgrewrite_status:ok`, and `aof_last_write_status:ok`. Check Redis logs for errors.
4. Restore the committed startup args (`appendonly yes`, `appendfsync everysec`, `save ""`) and restart again. Recheck streams/groups before resuming clients. Do not leave the temporary persistence override in use.

Redis 7 AOF can span multiple files under `/data/appendonlydir`. An offline AOF backup must preserve the complete directory and manifest from a stopped Redis; copying one active AOF file is not a safe backup. An intentional empty-Redis restart relies on pending-job reconciliation and execution leases. New notifications recover from PostgreSQL delivery records independently of Redis; historical terminal/DLQ callbacks without such records still need manual handling. See [notification rollout](WEBHOOK-DELIVERY.md).

## PostgreSQL backup and restore drill

Run from the selected Compose project directory. Choose a new backup directory outside the repo, set restrictive permissions, and check command exit status. `pg_dump` takes a consistent database snapshot without stopping PostgreSQL; planned cutovers additionally stop writers so later changes are not omitted. These logical dumps do not include cluster-wide roles; provision the target role through the same secret/init configuration.

```bash
(
set -eu
umask 077
backup_dir=$(mktemp -d "${TMPDIR:-/tmp}/scheduler-backup.XXXXXX")
docker compose exec -T postgres sh -c \
  'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > "$backup_dir/scheduler.dump"
# After checking success, copy the dump to your separate retained backup storage.

# A NEW database for validation; createdb must fail if this name already exists.
docker compose exec -T postgres sh -c \
  'createdb -U "$POSTGRES_USER" scheduler_restore_check'
docker compose exec -T postgres sh -c \
  'pg_restore --exit-on-error --no-owner --no-privileges -U "$POSTGRES_USER" -d scheduler_restore_check' \
  < "$backup_dir/scheduler.dump"
docker compose exec -T postgres sh -c \
  'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d scheduler_restore_check -c "SELECT status, count(*) FROM jobs GROUP BY status; SELECT count(*) FROM job_outbox;"'
echo "Backup retained at $backup_dir/scheduler.dump"
)
```

Stop on any failure. Compare against the source snapshot's expected counts and sample job/outbox pairs, not just a successful `pg_restore` exit code. Never point live workers at the restore-check database. Remove only that verification database when finished. A stale backup can resurrect jobs whose external effects already happened; receiver idempotency and post-restore reconciliation are required. Restoring Redis and PostgreSQL from different times can replay messages; database claims help but do not provide exactly-once callbacks or effects.

The Kubernetes equivalent uses the same tools inside the PostgreSQL pod:

```bash
(
set -eu
umask 077
backup_dir=$(mktemp -d "${TMPDIR:-/tmp}/scheduler-backup.XXXXXX")
kubectl exec postgres-0 -- sh -c \
  'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc' > "$backup_dir/scheduler.dump"
kubectl exec postgres-0 -- sh -c \
  'createdb -U "$POSTGRES_USER" scheduler_restore_check'
kubectl exec -i postgres-0 -- sh -c \
  'pg_restore --exit-on-error --no-owner --no-privileges -U "$POSTGRES_USER" -d scheduler_restore_check' \
  < "$backup_dir/scheduler.dump"
echo "Backup retained at $backup_dir/scheduler.dump"
)
```

For the old Kubernetes installation, use `deployment/postgres` instead of `postgres-0` for the backup command. Add the correct namespace/context in a non-default installation.

## Validation and remaining work

Validation used PostgreSQL 16 / Redis 7 Alpine containers through Docker Compose 5.7.0 on the local Podman engine, in an isolated project with no published ports. All five SQL migrations were applied before inserting a job/outbox pair. Redis held two stream entries, a worker group, one delivered pending entry, and one unread entry. No application or user database was migrated.

| Check | Result |
|---|---|
| Root and backend Compose config validation | Passed |
| Strict Kubernetes 1.31 schema validation | All six changed resources passed |
| Forced container recreation with named volumes | Exact PostgreSQL job/outbox rows and Redis stream/group state retained |
| SIGKILL of both stores, then replacement | Same recorded data retained; this does not establish survival of the newest unflushed writes or host power loss |
| Ordinary Compose down/up | Volumes reused and recorded data retained |
| PostgreSQL custom-format dump into a fresh database | Restored job/outbox records matched the source |
| Redis RDB import, AOF rewrite, and AOF-enabled recreation | Stream entries, group progress, and pending-entry state matched the snapshot |
| Live Kubernetes pod/PVC replacement | Passed in scheduler-check on the existing four-node kind cluster: both stores received new pod UIDs, PVC UIDs stayed unchanged, PostgreSQL jobs and Redis marker/stream/group pending state survived |

Use disposable stores for destructive drills, not a running demo or shared deployment. Validate the Compose configs, Kubernetes resource schemas, database dump/restore, and persistence across replacement. On a disposable Kubernetes install, insert a known job/outbox pair and Redis stream entry/group, record PVC UIDs, delete only `postgres-0` and `redis-0`, wait for replacement readiness, and confirm the same PVC UIDs and records. Do not delete PVCs to test pod replacement.

Storage configuration is not evidence of heavy-load capacity or zero data loss. Pod replacement is validated; node loss, restore time/data-loss objectives, scheduled off-host backups and production HA remain separate work. Operational alerts are described in [operations](OPERATIONS.md). [Redis stream cleanup](STREAM-CLEANUP.md) removes eligible old entries; protected backlog can still fill Redis. PostgreSQL outbox/history/quarantine retention remains open.
