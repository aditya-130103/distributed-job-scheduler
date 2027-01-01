# Team access and application authentication

Status: **implemented and locally validated**. Ownership migrations 000007/000008
follow the durable-notification schema; migration 000009 adds platform
administration, owner roles and access audit. [Requirements](REQUIREMENTS.md)
describe the current authenticated API.

[Internal platform onboarding](PLATFORM-ONBOARDING.md) uses this model: platform
administrators create teams, and team owners manage applications, memberships,
keys and callback signing through the UI.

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

## Permissions

Team roles are fixed and viewer is the default. Team-wide viewing does not
implicitly grant mutation or administration rights:

| Action | Viewer | Operator | Owner | Application key |
| --- | --- | --- | --- | --- |
| Read jobs and notification status | Team | Team | Team | Own application |
| Submit/edit/cancel eligible jobs | No | Team | Team | Own application |
| Replay an exhausted notification | No | Team | Team | Own application |
| Manage applications, members and keys | No | No | Team | No |
| Create teams / assign first owner | Platform admin only | Platform admin only | Platform admin only | No |

The trusted CLI remains available for bootstrap and repair, but routine management
uses the authenticated UI. There is no public signup-to-team assignment, invitation
service or configurable permission engine. A user may be owner in Team A, operator
in Team B and viewer in Team C.

Removing membership prevents subsequent authorization for that team, even with an existing login session. Revoking a key prevents subsequent authentication. Already-authorized in-flight operations may complete; revocation does not retroactively undo effects. Disabling an application rejects new submissions, but its historical jobs remain visible to authorized team members. Already queued/running jobs and webhook obligations continue unless explicitly cancelled under existing job rules; credentials are not an execution cancellation mechanism.

## Data changes

| Table / record | Implemented change and invariant |
|---|---|
| teams | Stable ID, unique identifier/slug, name, lifecycle state |
| users | Stable ID, unique (oidc_issuer, oidc_subject), profile fields, enabled state |
| team_memberships | Unique (team_id, user_id), fixed viewer/operator/owner role; no default membership on login |
| applications | ID, team_id foreign key, name/slug unique within a team, enabled state; ownership immutable in v1 |
| api_keys | Public key ID, application_id foreign key, secret hash, expiry, revocation and creation metadata; multiple keys per application |
| user_sessions | Hashed opaque token, user ID, expiry/revocation metadata; no membership claims trusted indefinitely from a cookie |
| oidc_login_transactions | Short-lived state/nonce/PKCE verifier with a fixed dashboard return path, consumed once; expired login/session rows need bounded cleanup |
| jobs | Required team_id and application_id; nullable submitting user/key identifiers for attribution, without fabricating actors for legacy jobs |
| job_outbox / webhook_deliveries / webhook_attempts | Retain existing job references and ownership protocols; external reads/actions authorize through the parent job |

Storing both team_id and application_id on jobs supports efficient team-wide queries. Enforce their consistency with a composite foreign key to applications(id, team_id); two independent foreign keys would allow a job to name Team A with Team B's application. Add indexes supporting (team_id, created_at, id) and (team_id, application_id, created_at, id), then check query plans against representative data. Existing execution/recovery indexes remain necessary.

Submission atomically inserts the scoped job and outbox obligation as before. Human submission takes application_id as a requested destination and resolves its team under authorization. Machine submission derives both IDs from the key. Client-provided actor/owner fields cannot override either identity. Notification replay must not change the job's owner or the stable notification event ID.

## API and query boundaries

The API creates a typed principal and access scope. It authenticates first, then
resolves requested team/application selectors against current memberships or the
key's fixed application. Request headers/query parameters are selectors, not
evidence of authority. Missing/invalid credentials return 401, denied capabilities
within an authorized scope return 403, and foreign/unknown resources share 404
behavior. Dependency errors remain 503 rather than looking like missing jobs.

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

Ownership and applicable membership/capability checks happen within data queries,
including conditional mutations. Lists, totals, recent activity, running jobs and
error paths share the authorization scope. No endpoint falls back to all tenants
when a selector is missing.

The implementation uses explicit scoped PostgreSQL queries and adversarial
integration tests. Row-level security is an optional later defense requiring
separated database roles and transaction-scoped context; it is not enabled.
API-level ownership also does not replace execution policy or network isolation.

Record authenticated actor kind/ID, team_id, application_id, and request_id in relevant lifecycle logs. IDs belong in logs, not unbounded Prometheus labels. No auth secrets enter a job payload, Redis envelope, or webhook body.

## Dashboard behavior

1. Login/logout and the session boundary show a clear no-access state for users with
   no memberships.
2. Same-origin routes forward only supported methods, cookies and headers to one
   fixed API destination.
3. Team/application selectors list only authorized scope and reset incompatible
   filters during a team switch.
4. Job lists, summaries, running work and recent activity use scoped, private,
   no-store requests.
5. Older requests are aborted or ignored so a slow response from Team A cannot
   overwrite Team B after a switch.
6. Job rows show their application; viewers do not receive write controls, while
   backend authorization independently enforces the role.
7. Direct links carry selected-team context and cannot bypass server ownership
   checks.

The installed dashboard uses Next.js 16.5.3. Read its local framework guides before
changing server routes or authentication integration.

## Implemented boundaries

| Boundary | Current enforcement |
| --- | --- |
| Human identity | OIDC code flow with state, nonce, PKCE and server-side sessions |
| Machine identity | Hashed, expiring, revocable application keys |
| Tenant scope | Team membership for people; one application for keys |
| Mutations | Role/capability checks plus scoped conditional SQL |
| Browser | Same-origin proxy, HttpOnly cookie, CSRF and exact-Origin checks |
| Management | Platform administrator and owner APIs with atomic access audit |
| Regression evidence | Adversarial integration tests and real browser OIDC flows |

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

## Remaining scope

The user has agreed to team-wide member visibility, multi-team users, multiple applications per team, and application-scoped machine keys. Implementation now includes viewer/operator/owner team roles, Go-owned OIDC sessions and administrator/owner management UI. See [platform onboarding](PLATFORM-ONBOARDING.md) for the extension and [persistent local setup](LOCAL-PLATFORM.md) for PostgreSQL-backed Keycloak. Setup, migration, and revocation procedures are in [TEAM-ACCESS.md](TEAM-ACCESS.md).

Authentication and data authorization are implemented. The
[execution policy](EXECUTION-POLICY.md) enforces shell restrictions and checked
HTTP/callback destinations; the Kubernetes profile adds tested namespace and
network isolation. [Webhook signing and key rotation](CALLBACK-SIGNING.md) are also
implemented. Hosted-provider validation, custom-code sandboxing, team invitations,
custom roles, application transfers, cross-team sharing and enterprise account
administration remain deferred.
