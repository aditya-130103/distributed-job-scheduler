#!/usr/bin/env bash
set -euo pipefail

task_root=$(cd -- "$(dirname -- "$0")/.." && pwd)
if [[ "${1:-}" == "--integration" ]]; then
    : "${TEST_DATABASE_URL:?Set TEST_DATABASE_URL to a disposable PostgreSQL instance}"
    : "${TEST_REDIS_ADDR:?Set TEST_REDIS_ADDR to a disposable Redis instance}"
fi

# Run sequentially: Redis fixtures use and clear the application stream names.
# PostgreSQL tests create isolated schemas and remove only those schemas.
for task_module in storeconfig servicehealth webhooks executionpolicy circuitbreaker db api-service worker-service notifier-service; do
    echo "Checking $task_module"
    (
        cd "$task_root/backend/$task_module"
        go test -mod=readonly -race -count=1 -timeout=90s ./...
        go vet -mod=readonly ./...
    )
done
