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
  umask 077
  mkdir -p "$platform_root/.local"
  if [[ ! -f "$platform_env" ]]; then
    {
      printf 'PLATFORM_DB_PASSWORD=%s\n' "$(openssl rand -hex 32)"
      printf 'IDENTITY_DB_PASSWORD=%s\n' "$(openssl rand -hex 32)"
      printf 'IDENTITY_BOOTSTRAP_PASSWORD=%s\n' "$(openssl rand -hex 24)"
    } > "$platform_env"
  fi
  python3 - "$platform_env" <<'PYINIT'
import base64, json, os, pathlib, secrets, sys
path = pathlib.Path(sys.argv[1])
settings = {line.split('=', 1)[0] for line in path.read_text().splitlines() if '=' in line and not line.startswith('#')}
required = {'WEBHOOK_SIGNING_ROOT_KEYS', 'WEBHOOK_ACTIVE_SIGNING_ROOT_ID'}
if settings & required and not required <= settings:
    raise SystemExit("Signing settings are incomplete; repair them without replacing existing roots.")
if not required <= settings:
    ring = json.dumps({'local-v1': base64.b64encode(secrets.token_bytes(32)).decode()}, separators=(',', ':'))
    with path.open('a') as stream:
        stream.write("\nWEBHOOK_SIGNING_ROOT_KEYS='" + ring + "'\nWEBHOOK_ACTIVE_SIGNING_ROOT_ID=local-v1\n")
os.chmod(path, 0o600)
PYINIT
  echo "Infrastructure settings ready in $platform_env; existing credentials preserved."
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
