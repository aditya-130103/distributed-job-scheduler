# Team access: setup and operation

Every job and notification endpoint now requires authentication. Read [the design](TEAM-ACCESS-DESIGN.md) for the ownership model and tradeoffs.

## What OIDC means here

OpenID Connect (OIDC) is a standard login handshake. Keycloak, Google, or Microsoft verifies the person; the scheduler receives a verified identity and creates its own session. The scheduler stores no passwords. It still controls team membership and permissions in PostgreSQL.

| Concept | Purpose |
|---|---|
| Issuer | Provider/realm that verified the identity |
| Subject | Stable person identifier within that issuer; email is not the access key |
| Client ID | Scheduler's registered login application |
| Redirect URI | Exact callback: dashboard origin + /api/auth/callback |
| Session | Random cookie whose hash is stored in PostgreSQL; expires after eight hours |
| Application key | Machine credential for exactly one application's jobs |

```mermaid
sequenceDiagram
    participant B as Browser
    participant N as Next.js
    participant G as Go API
    participant I as Identity provider
    participant P as PostgreSQL
    B->>N: Sign in
    N->>G: GET /auth/login
    G->>P: Save state, browser binding, nonce, PKCE verifier
    G-->>B: Redirect to provider + HttpOnly login cookie
    B->>I: Login using provider page
    I-->>B: Redirect with code + state
    B->>N: /api/auth/callback
    N->>G: Forward callback and cookie
    G->>P: Consume matching login transaction once
    G->>I: Exchange code + PKCE verifier
    I-->>G: Signed identity token
    G->>G: Verify issuer, audience, signature, expiry, nonce
    G->>P: Upsert identity; save hashed session
    G-->>B: HttpOnly session cookie; redirect to dashboard
    B->>G: /me and /teams through Next.js
    G->>P: Check session and current memberships
```

Successful login grants no membership. Users without memberships see a no-access page. Provider logout does not instantly revoke scheduler sessions; remove membership, disable the local user, or delete that user's sessions for immediate local revocation.

## Fresh local setup

Use the [persistent local platform guide](LOCAL-PLATFORM.md). It runs PostgreSQL-backed Keycloak with the application containers and starts with no employees, teams or keys. An installation operator bootstraps the first administrator after login; routine provisioning happens in Platform and Team Settings. Read [the onboarding design](PLATFORM-ONBOARDING.md) for the role boundaries.

The older compose.oidc.yaml overlay remains a lightweight start-dev fixture using Keycloak's development store. It is not the recommended presentation setup. Without OIDC issuer/client settings, machine keys work but dashboard login returns 503.

## Trusted operational provisioning

`access-admin` is a trusted command with database access, not a public API. The API image includes /app/access-admin. Routine onboarding uses the UI; this CLI is for bootstrap, legacy migration and trusted repair. It bypasses product audit and last-owner safeguards, so restrict its database credentials to installation operators. Commands emit JSON; copy returned UUIDs into your local variables:

```sh
docker compose exec api-service ./access-admin team --name 'Team A' --slug team-a
# Set team_id to the returned UUID.
docker compose exec api-service ./access-admin application --team "$team_id" --name Billing --slug billing
# Set application_id to the returned UUID.
docker compose exec api-service ./access-admin member --team "$team_id" \
  --issuer http://localhost:18081/realms/scheduler --subject "$oidc_subject" --role operator
docker compose exec api-service ./access-admin key --application "$application_id" --days 90
```

For native execution, run `go run ./cmd/access-admin ...` from backend/api-service with DATABASE_URL or DB_* variables exported. The CLI doesn't load .env itself. Use a TLS-enabled DATABASE_URL for remote PostgreSQL.

The key response contains key_id and api_key. The raw key is shown once; retain it in the calling application's secret store. Default membership role is viewer. Repeat member for another team with its own role; repeating it changes an existing role. Identity is (issuer, subject), never an email match.

```sh
curl -H "Authorization: Bearer $SCHEDULER_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"type":"noop"}' http://localhost:3001/jobs
curl -H "Authorization: Bearer $SCHEDULER_API_KEY" \
  'http://localhost:3001/jobs?limit=20&status=pending'
```

List responses changed from an array to `{"jobs": [...], "next_cursor": "..."}`. Limits are 1–200, default 50. Send cursor on the next request with the same scope and filters. /jobs/summary returns full-scope counts. Cursors are selectors, not credentials; changing one cannot widen access. Human calls require team_id; submission also requires an application. Machine ownership comes from the key.

## Existing installation: staged migration

Use maintenance; never run old unauthenticated API replicas beside the new API. Back up PostgreSQL first. This is a procedure to review for your deployment, not an automatic migration of your data.

1. Stop API producers and dashboard; drain/stop workers/notifier as appropriate. Preserve database and Redis volumes.
2. Build the new images and apply through migration 000007 only:

   ```sh
   docker compose build db api-service
   docker compose run --rm -e MIGRATION_TARGET=7 db
   ```

3. Run provisioning in a one-off container, because the API refuses startup before required ownership:

   ```sh
   docker compose run --rm --no-deps api-service ./access-admin team --name 'Legacy demo' --slug legacy-demo
   docker compose run --rm --no-deps api-service ./access-admin application --team "$team_id" --name Legacy --slug legacy
   docker compose run --rm --no-deps api-service ./access-admin map-legacy --application "$application_id" --all-legacy
   ```

   Use --all-legacy only when every historical job has the same owner. Otherwise map inventoried jobs with --job to their actual applications. No owner is guessed from the first login. Mapping changes only unowned jobs; IDs, attempts, outbox entries, and notifications stay intact.

4. Verify zero rows from `SELECT id FROM jobs WHERE team_id IS NULL OR application_id IS NULL`. Run migrations with MIGRATION_TARGET empty to apply 000008 and 000009. Migration 000008 requires ownership; the composite foreign key checks application/team consistency. Assigned owners cannot be changed.
5. Configure login, sign in once, and bootstrap an administrator. Use Platform to explicitly assign first owners for existing teams. Start compatible API/dashboard/worker/notifier images. Verify anonymous denial, authorized submission, and cross-application denial before reopening access.

The runner refuses unstaged upgrades over unmapped jobs before making migration 000008 dirty. MIGRATION_TARGET=7 refuses to downgrade an upgraded schema. Do not remove ownership columns or run an unauthenticated old binary for rollback. Keep access private and roll forward or restore a reviewed compatible build.

## Hosted configuration and Kubernetes

| Setting | Requirement |
|---|---|
| AUTH_PUBLIC_URL | Exact HTTPS dashboard origin; no path |
| AUTH_ALLOW_HTTP | false for hosting; true permits only a loopback HTTP dashboard |
| OIDC_ISSUER_URL / OIDC_CLIENT_ID | Provider registration; exact callback is dashboard origin + /api/auth/callback |
| OIDC_CLIENT_SECRET | Runtime secret for confidential clients; public PKCE clients leave empty |
| OIDC_BACKCHANNEL_URL | Normally empty; operator-controlled issuer-origin transport mapping |
| Dashboard API_URL | Fixed internal API origin; never browser configuration or caller input |
| METRICS_ADDR | Private API metrics listener, default :9090; excluded from dashboard proxy/ingress |

Set the actual origin/issuer/client in k8s/config/configmap.yaml. Supply a scheduler-auth Secret containing OIDC_CLIENT_SECRET when needed; no secret is committed. Supply scheduler-dashboard-tls before using the HTTPS ingress. Browser routes go to Next.js; its proxy forwards only allowed paths/methods and selected headers. There is no global privileged dashboard key or wildcard CORS exemption.

Run migrations to 000008 before API startup. Existing clusters use the same 7 → explicit mapping → 8 maintenance procedure with separate migration Jobs (Job pod specs are immutable). ServiceMonitor targets the metrics port 9090. Keep stores and metrics internal; NetworkPolicy and database role separation remain separate hardening work.

## Rotation and removal drills

| Action | Procedure and effect |
|---|---|
| Rotate key | Issue second key; switch client; verify it reads the same jobs; revoke the old key in Team Settings; old key gets 401 |
| Remove membership | Owner removes member in Team Settings; next authorization fails even with an existing session |
| Change role | Owner selects viewer/operator/owner in Members; last enabled owner is protected |
| Disable application | Owner disables it in Applications; keys stop and new submissions fail; team members can read historical jobs |
| Disable user | Trusted SQL UPDATE users SET enabled=false WHERE id=...; sessions/login fail until explicitly enabled |
| Sign out | CSRF-protected POST deletes current session and clears cookie; provider session is independent |

Already-authorized requests may finish during revocation. Queued work continues; key revocation is not cancellation. Workers/notifiers use private database access and carry no API keys through Redis or callbacks.

## Validation and limits

Run `test/check.sh --integration` with disposable PostgreSQL/Redis settings from test/compose.yaml. Auth tests cover same-team cross-application access, foreign teams, list/detail/summary/mutation/notification routes, viewer writes, forged scope, pagination, revocation, expiry, and database errors. A signed mock issuer tests state/browser binding, PKCE, nonce, signature, issuer, audience, expiry, callback replay, disabled users, and no automatic membership. Existing recovery tests run against the new schema.

Dashboard checks: npm run lint and npm run build. Browser validation also needs a configured issuer and test memberships. These tests do not perform a hosted-provider rollout, real-data migration, or live Kubernetes deployment.

Authentication does not sandbox shell execution or restrict HTTP/callback destinations by itself. The [execution policy](EXECUTION-POLICY.md) now disables shell by default and validates approved destinations at admission and connection time. Workload/network isolation remains P0 before shared hosting. This change establishes who may access which jobs; it does not claim production load capacity, database HA, or complete execution isolation.

Validation on 2026-12-30: all four Go modules passed integration tests with the race detector and vet; dashboard lint, type checking, and production build passed. A real local Keycloak 26.4.7 + headless Chrome run passed login, application filtering, viewer write denial, operator submission/cancellation, direct links, slow team switching, and logout with no browser errors. CLI provisioning and fresh migration were exercised against isolated stores. Both Compose configurations validate; Kubernetes schema validation passed 26 standard resources (five custom resources skipped because their CRD schemas were unavailable). No live cluster rollout was performed.

The subsequent management/UI and persistent local-profile validation is recorded in [platform onboarding](PLATFORM-ONBOARDING.md#validation-recorded-on-2026-12-30). Current startup requires migration 000009.
