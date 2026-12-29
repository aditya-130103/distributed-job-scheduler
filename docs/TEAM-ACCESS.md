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

Copy `.env.example` to `.env` and supply database credentials. With no OIDC issuer/client configured, machine API keys work; dashboard login returns 503 until a provider is configured.

For a local provider, set `KEYCLOAK_ADMIN_PASSWORD` in your shell or untracked .env, then:

```sh
docker compose -f docker-compose.yaml -f compose.oidc.yaml up --build -d
```

The optional overlay starts Keycloak at http://localhost:18081, bound to loopback. It imports the scheduler realm and scheduler-dashboard public client with PKCE. It has **no built-in user password or application key**. Keycloak uses its local development store in a named volume. This start-dev setup is for local development only.

1. Open Keycloak's admin console; sign in with admin and the password you supplied.
2. Select the scheduler realm, create a user, and set a password under Credentials. Complete any required profile fields.
3. Copy that user's ID from Keycloak. This is the OIDC subject for provisioning below.
4. Create a team, applications, and membership using access-admin.
5. Open http://localhost:3000, choose Sign in, and log in as that user.

The browser issuer is http://localhost:18081/realms/scheduler; the API container connects through http://keycloak:8080. `OIDC_BACKCHANNEL_URL` changes only server-side transport to the issuer origin; token verification stays enabled. Keycloak may need a short startup interval before login is available.

## Provisioning

`access-admin` is a trusted command with database access, not a public API. The API image includes /app/access-admin. Commands emit JSON; copy returned UUIDs into your local variables:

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

4. Verify zero rows from `SELECT id FROM jobs WHERE team_id IS NULL OR application_id IS NULL`. Run migrations with MIGRATION_TARGET empty to apply 000008. It requires ownership; the composite foreign key checks application/team consistency. Assigned owners cannot be changed.
5. Provision memberships/keys and configure login. Start compatible API/dashboard/worker/notifier images. Verify anonymous denial, authorized submission, and cross-application denial before reopening access.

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
| Rotate key | Issue second key; switch client; verify it reads the same jobs; revoke-key --key UUID; old key gets 401 |
| Remove membership | remove-member --team UUID --issuer URL --subject ID; next authorization fails even with an existing session |
| Change role | Repeat member with viewer/operator; next mutation uses the current role |
| Disable application | Trusted SQL UPDATE applications SET enabled=false WHERE id=...; keys stop and new submissions fail; team members can read historical jobs |
| Disable user | Trusted SQL UPDATE users SET enabled=false WHERE id=...; sessions/login fail until explicitly enabled |
| Sign out | CSRF-protected POST deletes current session and clears cookie; provider session is independent |

Already-authorized requests may finish during revocation. Queued work continues; key revocation is not cancellation. Workers/notifiers use private database access and carry no API keys through Redis or callbacks.

## Validation and limits

Run `test/check.sh --integration` with disposable PostgreSQL/Redis settings from test/compose.yaml. Auth tests cover same-team cross-application access, foreign teams, list/detail/summary/mutation/notification routes, viewer writes, forged scope, pagination, revocation, expiry, and database errors. A signed mock issuer tests state/browser binding, PKCE, nonce, signature, issuer, audience, expiry, callback replay, disabled users, and no automatic membership. Existing recovery tests run against the new schema.

Dashboard checks: npm run lint and npm run build. Browser validation also needs a configured issuer and test memberships. These tests do not perform a hosted-provider rollout, real-data migration, or live Kubernetes deployment.

Authentication does not sandbox shell execution or restrict HTTP/callback destinations. Those remain P0 before shared hosting. This change establishes who may access which jobs; it does not claim production load capacity, database HA, or complete execution isolation.

Validation on 2026-12-30: all four Go modules passed integration tests with the race detector and vet; dashboard lint, type checking, and production build passed. A real local Keycloak 26.4.7 + headless Chrome run passed login, application filtering, viewer write denial, operator submission/cancellation, direct links, slow team switching, and logout with no browser errors. CLI provisioning and fresh migration were exercised against isolated stores. Both Compose configurations validate; Kubernetes schema validation passed 26 standard resources (five custom resources skipped because their CRD schemas were unavailable). No live cluster rollout was performed.
