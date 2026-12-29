#!/usr/bin/env bash
set -euo pipefail
platform_root=$(cd -- "$(dirname -- "$0")/.." && pwd)
platform_env="$platform_root/.local/platform.env"
compose() {
  if docker compose version >/dev/null 2>&1; then
    docker compose --env-file "$platform_env" -f "$platform_root/compose.platform.yaml" "$@"
  else
    docker-compose --env-file "$platform_env" -f "$platform_root/compose.platform.yaml" "$@"
  fi
}
case "${1:-help}" in
 init)
  if [[ -f "$platform_env" ]]; then echo "Existing settings preserved: $platform_env"; exit 0; fi
  umask 077
  mkdir -p "$platform_root/.local"
  {
    printf 'PLATFORM_DB_PASSWORD=%s\n' "$(openssl rand -hex 32)"
    printf 'IDENTITY_DB_PASSWORD=%s\n' "$(openssl rand -hex 32)"
    printf 'IDENTITY_BOOTSTRAP_PASSWORD=%s\n' "$(openssl rand -hex 24)"
  } > "$platform_env"
  echo "Infrastructure secrets created in $platform_env (not tracked by Git)."
  echo "No employee passwords, teams or application keys were created."
  ;;
 up)
  [[ -f "$platform_env" ]] || { echo "Run dev/platform.sh init first"; exit 1; }
  compose up --build -d
  echo "Waiting for dashboard and identity provider…"
  python3 - <<'PY'
import time, urllib.request
deadline = time.monotonic() + 120
for endpoint in ["http://localhost:18083/realms/scheduler/.well-known/openid-configuration", "http://localhost:3100"]:
 while True:
  try:
   with urllib.request.urlopen(endpoint, timeout=3) as response:
    if response.status == 200: break
  except Exception:
   pass
  if time.monotonic() >= deadline:
   raise SystemExit("Startup timed out. Inspect dev/platform.sh status and logs; data is preserved.")
  time.sleep(1)
PY
  echo "Dashboard: http://localhost:3100 | Identity administration: http://localhost:18083"
  echo "Follow docs/LOCAL-PLATFORM.md to create your identity and first team."
  ;;
 down) compose down ;;
 status) compose ps ;;
 logs) shift; compose logs -f --tail=50 "$@" ;;
 bootstrap-admin)
  shift
  compose exec -T api-service ./access-admin bootstrap-admin --issuer http://localhost:18083/realms/scheduler "$@"
  ;;
 admin-password)
  python3 - "$platform_env" <<'PY'
import pathlib,sys
for line in pathlib.Path(sys.argv[1]).read_text().splitlines():
 if line.startswith('IDENTITY_BOOTSTRAP_PASSWORD='):print(line.split('=',1)[1])
PY
  ;;
 *) echo "Usage: dev/platform.sh init|up|down|status|logs [service]|admin-password|bootstrap-admin --subject PROVIDER_USER_ID" ;;
esac
