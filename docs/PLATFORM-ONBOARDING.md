# Internal platform onboarding

Status: implemented; validation details follow below. This extends [team access](TEAM-ACCESS-DESIGN.md) with administration through the product. Local and hosted installations use the same authorization and onboarding paths. Infrastructure addresses, credentials, TLS termination and capacity differ by environment.

## Why this change

Previously, the scheduler authenticated OIDC users and scoped job access, but teams, memberships and keys were provisioned only through a trusted CLI. An interview walkthrough should demonstrate a real team's complete integration, from onboarding to key rotation and access removal. A seeded dashboard alone does not demonstrate that workflow.

## Selected model

| Actor | Capabilities |
|---|---|
| Platform administrator | Create teams, select their first owner, inspect the team directory; explicit bootstrap grants this capability |
| Team owner | Existing operator capabilities plus application, member and key administration within that team |
| Team operator | Submit and manage eligible jobs; inspect team jobs |
| Team viewer | Inspect team jobs and notifications |
| Application key | Submit/manage only its application's jobs; no user/team/key administration |

Platform administration does not automatically grant access to every team's job payloads. Team data requires membership. Owner is a team role, separate from the platform administrator flag. Prevent removal or demotion of the last enabled owner; serialize membership changes on the team row to avoid concurrent last-owner removal.

```mermaid
flowchart TD
    Install[Install services and identity provider] --> Identity[Employee signs in once with OIDC]
    Identity --> Bootstrap[Operator explicitly appoints first platform administrator]
    Bootstrap --> Team[Create team and assign first owner]
    Team --> Owner[Owner opens Team settings]
    Owner --> Apps[Register an application]
    Owner --> Members[Add existing employee identities and choose roles]
    Apps --> Key[Issue expiring application key - show secret once]
    Key --> Client[Application submits jobs using Bearer key]
    Client --> Observe[Team views scoped job state and operational metrics]
    Owner --> Rotate[Issue replacement key then revoke old key]
```

## Identity onboarding

Passwords, password reset and identity verification remain with the OIDC provider. For a company this is its employee identity system. The local installation provides Keycloak with its normal administration and account flows. Accounts should be created through those flows; a generated JSON file containing a preselected employee password is not the product onboarding mechanism.

Employees sign in once so the scheduler knows their verified issuer/subject identity. Until assigned a membership, they see a no-access page. A platform administrator or team owner can look up an existing identity by its exact email and select that identity explicitly. This is an internal-directory capability, restricted to authorized administrators. An email selector does not replace the stable user ID used for membership. Only identities with verified email from the configured provider are eligible for email lookup.

Initial scope uses existing-identity membership assignment. Automated employee-directory sync and invitation email delivery are separate features; do not present them as implemented. The first administrator is explicitly assigned by an installation operator through a bootstrap command after a real login. No first visitor, email domain, or request header grants administrator privileges.

## Management API and UI

| Feature | Required behavior |
|---|---|
| Platform teams page | Only administrators can create a team; team and first-owner membership commit atomically |
| Team applications | Owners create/disable applications; disabling stops new submissions and keys, preserves history |
| Team members | Owners add/remove existing users and change viewer/operator/owner roles; preserve last owner |
| Application keys | Owners create named, expiring keys, see metadata, and revoke; reveal a raw secret only at creation |
| Rotation | Two valid keys may overlap; new key sees the same owned jobs, old key fails after revocation |
| Audit history | Persist actor, action, resource, team and timestamp with each management mutation; no secrets |
| Navigation | Display only implemented routes and allowed management actions; backend enforces all permissions |

Management endpoints require a human session, current administrator/owner capability and existing CSRF/Origin checks. Authenticate and authorize again inside management transactions. API keys cannot administer themselves or mint other keys. Bound directory, audit, team, member and key responses. Validate identifiers/names, use parameterized SQL and return consistent foreign-resource errors.

## Reading access history

Team Settings → Access history shows a sentence for each change, with the actor, affected team/member/application/key, category and local timestamp. Role changes show the previous and new roles. For example: **rohaw indo created the Billing team**, followed by its first owner's name.

The **Technical details** disclosure keeps the event ID, actor ID, resource ID, action code and original recorded fields available for investigation. Raw JSON and UUIDs do not dominate the default view. Loading, unavailable and empty states are distinct.

The API resolves missing member/application/key names for existing records without rewriting the audit table. Stored event names take precedence; names resolved from directory/application records are current display labels, not historical name snapshots. Removed members and revoked keys can still be identified. Application and key lookups are scoped to the audited team; ownership checks, the newest-100 limit and secret exclusion still apply. No schema migration is needed for this presentation change.

## Reproducible local operation

Replace the temporary native-process setup with a repository-owned container profile: API, workers, notifier, dashboard, PostgreSQL, Redis and Keycloak. The dashboard proxies browser API requests to Go. Keep data in named volumes. Keycloak uses PostgreSQL instead of its embedded development database. Environment secrets stay in ignored runtime files or mounted secrets and are not checked into source.

Infrastructure bootstrap may create empty databases, the identity-provider realm/client registration and a temporary provider administrator. It must not grant arbitrary users scheduler membership, seed team/application records as a startup side effect, or create reusable application keys silently. Sample traffic is a separate opt-in action through the authenticated API.

The application code paths remain identical for local/hosted environments. Local loopback HTTP is an explicitly documented development setting; a hosted deployment requires HTTPS and secure cookies. Kubernetes manifests use the same images, configuration contract and migration procedure. Production scale/HA claims require separate measurements and live validation.

## Walkthrough and validation

1. Start the empty persistent stack; configure the provider and create employee identities through its UI.
2. Sign in, explicitly bootstrap the installation administrator, then create a team and first owner through the scheduler UI.
3. Owner registers Billing and Reports, adds an operator/viewer, and generates a Billing key.
4. Submit real work with that key, observe dispatch/execution/callback logs and show team/application filters.
5. Demonstrate viewer write denial and Billing-key denial for Reports jobs.
6. Rotate/revoke the Billing key; verify old credentials fail while job ownership and history remain.
7. Show who changed access in the audit history; verify the last owner cannot be removed.
8. Restart services and show retained teams/jobs/keys; stop only the owned local environment.

Test concurrent last-owner changes, cross-team administration, key-as-admin rejection, revoked membership, one-time key reveal, audit atomicity, legacy-schema migration, and browser management flows. Keep the existing durability/race tests. The [execution policy](EXECUTION-POLICY.md) adds default shell denial and checked outbound destinations. Workload/network isolation remains P0 work; administration UI does not provide it.


## Validation recorded on 2026-12-30

| Check | Result |
|---|---|
| Backend integration, race detector and vet | Passed for db, API, worker and notifier modules, including concurrent last-owner changes and audit rollback |
| Frontend | ESLint, TypeScript and production container build passed |
| Real Keycloak + Chrome | Temporary-password change, first login without access, explicit bootstrap and repeat-bootstrap denial passed |
| Product onboarding | Team/first owner, two applications and viewer membership created through the UI |
| Authorization | Viewer write/manage denial, machine-key admin denial, foreign-application denial and platform-admin foreign-team denial passed |
| Credentials and audit | One-time key reveal, rotation, immediate revocation and secret-free access history passed |
| Team switching | Different roles in two teams changed available controls correctly |
| Persistence | Restarted application services, both PostgreSQL stores, Redis and Keycloak; identities, sessions, teams, keys and completed job survived |
| Runtime/logs | Application containers run non-root with read-only roots; management and job events are logged without raw application keys |
| Deployment schemas | Compose configuration passed; 26 standard Kubernetes resources passed, four resources without available schemas skipped |

Browser validation used a disposable Compose project with separate volumes, provider identities and ports. It was removed after testing. The presentation environment remains empty for onboarding through the documented steps. Kubernetes validation was schema-only; no live cluster rollout, high-traffic benchmark or HA claim is implied.
