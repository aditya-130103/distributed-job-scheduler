# S01 — team access and application authentication plan

Status: **implemented; validation is recorded in [the operations guide](TEAM-ACCESS.md).** Ownership migrations 000007/000008 follow the S07 notification schema. [Requirements](REQUIREMENTS.md) describe the current authenticated API.

The administration extension is [internal platform onboarding](PLATFORM-ONBOARDING.md): platform administrators create teams, and team owners manage applications, memberships and keys through the UI. The original viewer/operator implementation below is the baseline; the extension adds owner and platform-administrator capabilities in migration 000009.

## Agreed product model

- A team is the tenant and primary human access boundary.
- A team owns many applications. An application belongs to exactly one team in the first version; moving it between teams is unsupported.
- A user can belong to several teams. Every member can view jobs across their team's applications.
- The team selector shows only current memberships. The application selector offers All applications or one application belonging to the selected team.
- Applications submit work using their own API keys. A key grants access to its application's jobs, not every application in the team.
- A job records its owning team and application. Ownership is derived and validated server-side, and cannot be changed through the edit-job endpoint.

Example: ten Team A members can view jobs from Billing, Reports, and Notifications. A member of Teams A and B can switch between them. A Billing service key can manage Billing jobs; it cannot read Reports jobs just because both belong to Team A.

```mermaid
erDiagram
    USERS ||--o{ TEAM_MEMBERSHIPS : belongs_through
    TEAMS ||--o{ TEAM_MEMBERSHIPS : has
    TEAMS ||--o{ APPLICATIONS : owns
    APPLICATIONS ||--o{ API_KEYS : authenticates_with
    TEAMS ||--o{ JOBS : owns
    APPLICATIONS ||--o{ JOBS : submits
    JOBS ||--o{ JOB_OUTBOX : dispatches_through
    JOBS ||--o| WEBHOOK_DELIVERIES : notifies_through
    USERS ||--o{ USER_SESSIONS : signs_in_with
```

## Identity and trust boundaries

Two callers use the same authorization layer with different identities:

| Caller | Authentication | Authorized scope |
|---|---|---|
| Person using the dashboard | OIDC login, then an opaque server-managed session cookie | Current team memberships and the selected team's role |
| Backend application | Authorization: Bearer application API key | One application and its owning team |
| Internal worker, dispatcher, notifier | Private service/database access | Trusted execution of persisted work; no application API key in Redis or callback payloads |

**Selected implementation: Go owns OIDC login, session validation, and authorization.** Next.js provides a narrow same-origin proxy to the fixed Go service. The browser sends its HttpOnly session cookie; the proxy preserves it and forwards only approved routes/methods. Go validates the session itself. This replaces the earlier single-application dashboard credential sketch, which cannot represent a person's access to several teams. The dashboard will not keep a map of application keys or send a global privileged API key.

```mermaid
flowchart LR
    Browser[Dashboard browser] -->|Login / HttpOnly cookie| Proxy[Next.js same-origin routes]
    Proxy -->|Forward cookie to fixed backend| API[Go API]
    API <-->|Authorization code with PKCE| OIDC[Configured identity provider]
    Service[Calling application] -->|Application API key over HTTPS| API
    API --> Identity[Authenticate user session or application key]
    Identity --> Scope[Validate membership / application scope]
    Scope --> SQL[Scoped PostgreSQL query or mutation]
```

Use a maintained OIDC implementation with issuer, audience, signature, expiry, state, nonce, and PKCE validation. Identify users by the verified pair (issuer, subject), not a mutable email address. A new successful login creates/updates an identity but grants no team membership. Provision memberships explicitly. Password storage and password-reset flows stay with the identity provider.

The provider is configurable through environment variables; configure its issuer, client registration, and redirect URL before using dashboard login. A local OIDC provider can be an optional development/test fixture. Do not add a production identity service to the core scheduler stack by default.

The Go API stores only hashes of high-entropy session tokens. Cookies use HttpOnly, Secure, SameSite=Lax, and Path=/ in hosted environments, with a bounded lifetime and explicit logout/revocation. Cookie-authenticated mutations require a session-bound CSRF token and exact-Origin checks; protected job GET endpoints have no mutation effects. OIDC callback state/nonce protect login. Local HTTP cookie behavior must be an explicit loopback development setting. Login transactions store short-lived state/nonce/PKCE data server-side and are consumed once.

An identity-provider outage prevents new logins; existing valid scheduler sessions may continue until their expiry or local revocation. Local user disablement and membership changes are checked in PostgreSQL. Provider-side logout alone must not be presented as instant revocation of every scheduler session.

Application keys have a public lookup identifier and a cryptographically random secret. Store a cryptographic secret hash; show the raw secret once at issuance. Support multiple active keys during rotation, expiry, and revocation. Check active key/application/team state on each request initially; defer caching until measured because it introduces a revocation window. Reject ambiguous requests containing both a session cookie and application credentials rather than choosing one identity silently. Database/authentication errors fail closed with a service error, never anonymous access. Do not log keys, cookies, OAuth codes, or tokens.

## Selected initial permissions

Use two fixed roles, with viewer as the default. Team-wide viewing does not implicitly grant mutation rights:

| Action | Team viewer | Team operator | Application key |
|---|---|---|---|
| List/read jobs and notification status | All applications in that team | All applications in that team | Own application only |
| Submit a job | No | Into a selected application in that team | Own application, derived from key |
| Edit eligible pending jobs / cancel pending jobs | No | Within that team | Own application |
| Replay an exhausted notification | No | Within that team | Own application |
| Add members, change roles, create applications, issue/revoke keys | Trusted operator CLI initially | Trusted operator CLI initially | No |

The CLI is an administrative tool with explicit database access, not an unauthenticated HTTP endpoint. No public signup-to-team assignment, invitation service, team administrator UI, or configurable permission engine is included initially. A user may be operator in Team A and viewer in Team B.

Removing membership prevents subsequent authorization for that team, even with an existing login session. Revoking a key prevents subsequent authentication. Already-authorized in-flight operations may complete; revocation does not retroactively undo effects. Disabling an application rejects new submissions, but its historical jobs remain visible to authorized team members. Already queued/running jobs and webhook obligations continue unless explicitly cancelled under existing job rules; credentials are not an execution cancellation mechanism.

## Data changes

| Table / record | Implemented change and invariant |
|---|---|
| teams | Stable ID, unique identifier/slug, name, lifecycle state |
| users | Stable ID, unique (oidc_issuer, oidc_subject), profile fields, enabled state |
| team_memberships | Unique (team_id, user_id), fixed viewer/operator role; no default membership on login |
| applications | ID, team_id foreign key, name/slug unique within a team, enabled state; ownership immutable in v1 |
| api_keys | Public key ID, application_id foreign key, secret hash, expiry, revocation and creation metadata; multiple keys per application |
| user_sessions | Hashed opaque token, user ID, expiry/revocation metadata; no membership claims trusted indefinitely from a cookie |
| oidc_login_transactions | Short-lived state/nonce/PKCE verifier with a fixed dashboard return path, consumed once; expired login/session rows need bounded cleanup |
| jobs | Required team_id and application_id; nullable submitting user/key identifiers for attribution, without fabricating actors for legacy jobs |
| job_outbox / webhook_deliveries / webhook_attempts | Retain existing job references and ownership protocols; external reads/actions authorize through the parent job |

Storing both team_id and application_id on jobs supports efficient team-wide queries. Enforce their consistency with a composite foreign key to applications(id, team_id); two independent foreign keys would allow a job to name Team A with Team B's application. Add indexes supporting (team_id, created_at, id) and (team_id, application_id, created_at, id), then check query plans against representative data. Existing execution/recovery indexes remain necessary.

Submission atomically inserts the scoped job and outbox obligation as before. Human submission takes application_id as a requested destination and resolves its team under authorization. Machine submission derives both IDs from the key. Client-provided actor/owner fields cannot override either identity. Notification replay must not change the job's owner or the stable notification event ID.

## API and query changes

Add a typed principal and access scope to the API. Authenticate first, then resolve requested team/application selectors against current memberships or the key's fixed application. Request headers/query parameters are selectors, not evidence of authority. Reject missing/invalid credentials with 401, denied capabilities within an authorized scope with 403, and foreign/unknown team/application/job identifiers with the same 404 behavior. Dependency errors must remain 503 rather than looking like missing jobs.

| Route / responsibility | Implemented behavior |
|---|---|
| /auth/login, /auth/callback, /auth/logout | OIDC entry/callback and session lifecycle; logout uses a CSRF-protected mutation |
| GET /me | Authenticated human identity and session bootstrap/CSRF support; no application secrets |
| GET /teams | Human's current team memberships and roles only |
| GET /teams/{team_id}/applications | Applications belonging to an authorized selected team, including disabled applications needed to inspect historical jobs |
| Existing /jobs endpoints | Application keys stay scoped to their application; dashboard requests include selected team and optional application filter, which the server validates |
| POST /jobs | Human operators must select an application; All applications is only a read filter. Machine callers cannot override their application's owner |
| GET /jobs/{id} and mutations | Match requested ID plus authorized scope; retain current state/attempt guards |
| Notification status/replay | Join webhook delivery to its job and enforce the same scope; foreign IDs cannot trigger existence or conflict leaks |
| Job list and dashboard summary | Bounded cursor-based results plus a scoped aggregate endpoint, so totals do not incorrectly count only a page of jobs |
| Health and metrics | Minimal health endpoints may be public; metrics remain private/internal and never expose tenant data through a public auth exception |

Perform ownership and applicable membership/capability checks within data queries, including conditional mutations. Remove raw unscoped lookups used by current conflict/exists helpers. Avoid loading a job first and filtering it afterward. All lists, totals, recent activity, running jobs, and error paths must share the authorization scope. No endpoint may fall back to returning all tenants when a scope/filter is missing.

Start with explicit scoped PostgreSQL queries and adversarial integration tests. Row-level security is an optional later defense requiring properly separated database roles and transaction-scoped context; it is not implicitly enabled by this plan. API-level ownership also does not isolate arbitrary shell execution or restrict outgoing network destinations.

Record authenticated actor kind/ID, team_id, application_id, and request_id in relevant lifecycle logs. IDs belong in logs, not unbounded Prometheus labels. No auth secrets enter a job payload, Redis envelope, or webhook body.

## Dashboard changes

1. Add login/logout and a session-loading boundary; an authenticated user with no memberships sees a clear no-access state.
2. Replace browser calls to localhost:3001 in app/lib/api.ts with same-origin requests through explicit server routes. Configure one fixed backend destination; never proxy a caller-supplied URL or identity header. Forward supported cookies/status/Set-Cookie deliberately and apply bounded request handling.
3. Add shared team/application selection to the layout/navigation. List only authorized teams. Default to the first authorized team (or a still-authorized remembered choice) and All applications. Changing teams resets the application filter.
4. Fetch scoped job lists, summaries, running jobs, and recent activity. Include user/session, team, application, and pagination in any client cache keys. Send private/no-store responses; do not use shared server caches for identity-dependent job data.
5. Abort or ignore older requests and clear displayed results when switching teams or signing out. A slow Team A response must never overwrite Team B's view. Handle revocation/expiry by clearing inaccessible data and refreshing membership/login state.
6. Show owning application on team-wide job rows. New-job forms require an application and an operator role. Hide/disable write controls for viewers, while the backend independently rejects denied actions.
7. Direct links carry selected team context; the server validates both context and job ownership. A bookmarked foreign job cannot bypass the dropdown. Test route changes, reloads, and browser back/forward behavior.

The installed dashboard uses Next.js 16.2.12; read its local framework guides before implementing server routes/auth integration. Preserve the existing uncommitted component fixes rather than overwriting them. No UI authentication library is chosen merely from older Next.js conventions.

## Implementation order and review boundaries

Each stage is an independently reviewable change. Intermediate stages stay private and must not be described as a completed auth boundary.

| Stage | Deliverable | Why this order / exit condition |
|---|---|---|
| 0. Preserve S07 baseline | Commit the already-tested notification work separately when authorized; preserve unrelated UI/manual-load changes | Avoid mixing delivery recovery with a schema-wide auth change |
| 1. Ownership schema and provisioning | Migrations after 000006, constraints, legacy mapping procedure, trusted CLI for teams/apps/memberships/keys | Establish trustworthy identities and data ownership before changing request flow |
| 2. Machine auth and scoped backend access | API-key validation, principal/scope helpers, protected job/notification queries, scoped pagination/summary | Prove App A cannot access App B, including applications in the same team; no anonymous job fallback |
| 3. Human login and membership authorization | OIDC provider integration, server sessions, CSRF/logout, role checks, team/application discovery | Prove two team members share visibility and a multi-team user's authority follows their role in each team |
| 4. Dashboard integration | Same-origin proxy, session UI, team/application dropdowns, scoped lists/stats and actions | Prove displayed data and write controls follow backend authorization through switches/reloads/revocation |
| 5. Rollout and operations | Compose/Kubernetes secrets and URLs, migration runbook, scoped smoke tests, key rotation and membership-removal drill | Fresh installs and upgrades work without baked-in/default credentials or public auth bypasses |

Likely code touchpoints: backend/api-service authentication/session/scope modules, handlers.go, models.go, submission.go, notifications.go, and main.go; backend/db migrations and tests; a focused operator command; dashboard app/lib/api.ts, types, navigation/layout, and job pages; Compose/Kubernetes config and deployment documentation. Worker/notifier changes should be limited to ownership metadata/correlation and compatibility tests; execution leases and Redis dispatch do not need redesign.

Use dependency-appropriate integration tests at each stage, then run the backend race/vet suite, dashboard type/build/lint checks, and browser flows once the feature is connected. Verify both direct API calls and requests through the dashboard proxy.

## Existing data and deployment migration

1. Back up the database and inventory existing jobs, outbox entries, and notification deliveries. S07 migration 000006 must be the preserved baseline first.
2. Add the ownership/identity schema and temporarily nullable job ownership columns while access remains private. Do not invent real user attribution or assign old jobs to whichever user logs in first.
3. For the current demo, explicitly map existing jobs to an operator-created legacy-demo team/application. Grant memberships deliberately. For a deployment with actual multiple owners, require an explicit mapping rather than bulk assignment to one tenant.
4. In a coordinated maintenance window, stop submissions and old API producers, drain/stop consumers as needed, apply/verify backfill, and enforce non-null/composite-FK constraints. The job/outbox/notification IDs and retry progress stay unchanged. Verify there are no unmapped or mismatched owners.
5. Provision keys and at least one known user's membership, configure OIDC/session settings, and deploy compatible API/dashboard/service versions. Test login plus machine submission before reopening access. No mixed old unauthenticated API/new protected API deployment is supported.
6. Keep ownership metadata through any rollback. An older binary cannot be assumed compatible with required owner columns, and rollback must not reopen anonymous access. Restore only a reviewed compatible build while the service remains private, or roll forward.

Deployment configuration needs the OIDC issuer/client/redirect details, fixed dashboard origin/backend address, secure session policy, and secrets supplied at runtime. Remove wildcard credentialed CORS assumptions; same-origin browser requests avoid needing a broad CORS policy. Application keys are issued operationally, not committed in manifests or built into browser bundles. Database/Redis and internal metrics access remain restricted independently of HTTP application auth.

## Acceptance matrix

| Scenario | Expected result |
|---|---|
| Missing, malformed, expired, revoked key/session; conflicting identities | Rejected; no job data or mutation |
| Authentication database unavailable | Service error; never anonymous access or a misleading 404 |
| User belongs to Team A with two applications | Both applications' jobs visible; optional application filter narrows the same authorized dataset |
| User belongs to Teams A and B with different roles | Both teams offered; role follows selected team, with no privilege inherited from the other |
| User belongs only to Team A | Team B list, totals, job details, edits, cancellation, notification history/replay all inaccessible, including guessed UUIDs |
| App A key requests App B jobs in the same team | Denied; team membership access is a human capability, not an application-key capability |
| Forged team/application/actor fields, headers or cursor | Cannot widen scope or assign foreign ownership |
| Viewer uses a hidden write endpoint directly | 403 with no mutation |
| Membership removed or key revoked while a session/client remains active | Subsequent authorization rejects access; queued work is not silently cancelled |
| Key rotation with an overlap period | New key works with existing jobs, old key stops after revocation, job ownership stays unchanged |
| Session fixation/forged callback, CSRF, untrusted return URL, expired login transaction | Rejected by the login/session implementation |
| Rapid team switch, slow old response, logout, shared cache | No stale/foreign data appears in the new context; no protected browser bundle contains secrets |
| Backfilled jobs, outbox replay, worker recovery, notifier replay | Ownership is preserved and existing durability behavior still passes |
| Large team history with pagination | List and summary are scoped consistently; totals do not represent only one page |

## Remaining decisions and P0 scope

The user has agreed to team-wide member visibility, multi-team users, multiple applications per team, and application-scoped machine keys. Implementation now includes viewer/operator/owner team roles, Go-owned OIDC sessions and administrator/owner management UI. See [platform onboarding](PLATFORM-ONBOARDING.md) for the extension and [persistent local setup](LOCAL-PLATFORM.md) for PostgreSQL-backed Keycloak. Setup, migration, and revocation procedures are in [TEAM-ACCESS.md](TEAM-ACCESS.md).

This milestone covers authentication and data authorization. The subsequent [execution policy](EXECUTION-POLICY.md) implements shell restrictions and HTTP/callback destination enforcement, including DNS/IP checks and redirect refusal. Workload/network isolation remains S01/P0 work before shared hosting. [Webhook signing and key rotation](CALLBACK-SIGNING.md) are implemented as part of S07. Team invitations, custom roles, application transfers, cross-team sharing, per-team infrastructure, and enterprise account administration are deferred.
