# Run the internal platform locally

This environment runs the built scheduler containers with persistent PostgreSQL, Redis AOF, and PostgreSQL-backed Keycloak. Application accounts, teams and keys are created through normal administration workflows. See [onboarding design](PLATFORM-ONBOARDING.md).

## Start

Requires Docker with Compose v2 (or a compatible engine), Python 3, and OpenSSL. Keycloak has a 512 MiB maximum Java heap and a 1 GiB container memory limit; allow capacity for the remaining services and any existing cluster.

From the repository root:

```sh
dev/platform.sh init
dev/platform.sh up
```

The initialization command generates only infrastructure secrets in ignored `.local/platform.env` (mode 600). Repeating it preserves existing values. Keep this file with your local environment: changing database passwords in it does not rotate passwords in an existing database volume.

| Address | Service |
|---|---|
| <http://localhost:3100> | Scheduler dashboard |
| <http://localhost:3101> | Authenticated application API |
| <http://localhost:18083> | Identity provider administration and login |

Ports differ from the earlier temporary demos so they can coexist. Stores have no host port bindings. API metrics are internal on 9090; worker/notifier metrics are internal on 9091.

## Upgrade stream maintenance

For an existing installation upgrading stream maintenance, apply migration 000013 before restarting updated workers. See [cleanup rollout and settings](STREAM-CLEANUP.md). The migration adds diagnostic metadata only; Redis entries become eligible according to retention and consumer progress. Keep the existing volumes and infrastructure secrets.

## First installation: establish the administrator

An installation needs one trusted operator before it can administer itself. This is an explicit, one-time bootstrap, not automatic promotion of the first person to visit the site.

1. Read the generated Keycloak bootstrap password with `dev/platform.sh admin-password`. Sign into <http://localhost:18083> as `admin`. This is an identity-provider administrator, separate from scheduler team roles.
2. Select the `scheduler` realm. In Users, create your employee identity, provide its email/profile, and mark the email verified for this local provider. In a company, email verification and employee provisioning belong to the corporate identity provider.
3. Set a **temporary** password under that user's Credentials. Keycloak requires the person to choose their own replacement on first login. Copy the provider user ID shown on the user's details page.
4. Open <http://localhost:3100> and sign in as that employee. Complete the required password/profile steps. The scheduler initially shows “No team access yet.” This creates its issuer/subject identity, with no privileges guessed from login order.
5. In the operator terminal, appoint that existing identity once:

   ```sh
   dev/platform.sh bootstrap-admin --subject PROVIDER_USER_ID
   ```

6. Refresh the dashboard. **Platform** is now available. Create a team, choose yourself or another registered employee as its first owner, and open the team.

The bootstrap command refuses to run once a platform administrator exists. Recovery or replacement of a disabled installation administrator requires trusted operational access and review; it is not a public recovery endpoint. Do not grant platform administration to a shared service account or expose database credentials through the dashboard.

## Everyday team onboarding

After installation, use the scheduler UI:

| Task | Where / behavior |
|---|---|
| Create a team | Platform page, available to platform administrators; select first owner |
| Register an application | Team Settings → Applications; choose name and slug |
| Add a person | They sign in once; owner uses Team Settings → Members, searches exact verified email, selects identity and role |
| Grant viewer/operator/owner | Owner changes role in Members; confirmation and server-side authorization apply |
| Issue a key | Team Settings → Keys; select application, name and expiry; copy the secret once |
| Rotate a key | Create replacement, update client, verify, then revoke old key |
| Disable an application | Applications tab; keys and new submissions stop; existing work/history remain |
| Investigate an access change | Access history shows actor, action, resource and timestamp |

Email lookup is restricted to administrators and team owners. Membership stores the selected stable user ID; a user-entered email alone does not establish identity. Automatic employee-directory synchronization and invitation emails are not part of this increment.

Owners can grant the owner role to another enabled employee before stepping down. The API serializes membership changes and rejects removal of the last enabled owner. Platform administrators do not automatically receive access to every team's job data.

## Integrate an application

Store the one-time key in the application environment or its normal secret store:

```sh
export SCHEDULER_API_URL=http://localhost:3101
# Set SCHEDULER_API_KEY securely to the key you generated in the dashboard.
curl -H "Authorization: Bearer $SCHEDULER_API_KEY" \
  -H 'Content-Type: application/json' \
  -d '{"type":"noop"}' "$SCHEDULER_API_URL/jobs"

curl -H "Authorization: Bearer $SCHEDULER_API_KEY" "$SCHEDULER_API_URL/jobs?limit=20"
```

The key chooses the application's ownership automatically. It cannot create teams, manage memberships, mint keys, or access another application's jobs. Humans use their OIDC session and team role.

## Approve task and callback destinations

The default profile permits no-op jobs. Shell is disabled, and HTTP jobs/callbacks require a platform operator to configure approved origins. Follow [execution policy configuration](EXECUTION-POLICY.md#apply-an-approved-destination-locally), preserve the secrets already in `.local/platform.env`, then run `dev/platform.sh up` and refresh the dashboard. Team/application registration does not grant outbound destination access.

## Upgrade submission idempotency

Run `dev/platform.sh up` to build the updated migration/API/dashboard images and apply migration 000010 before the new API starts. Existing jobs and identities are preserved. The new migration adds nullable submission hashes and an application/key unique index; it does not guess keys for old jobs. Keep the columns if reverting application binaries, because dropping them removes deduplication history. See [the submission guide](SUBMISSION-IDEMPOTENCY.md) for retry examples and rollout limits.

## Upgrade durable job retries

Migration 000011 requires a coordinated API/worker upgrade. Build the migration, API, worker and dashboard images first. Stop workers to drain active tasks, then stop the API's dispatcher/recovery loops. Run the migration container against the existing database, then start the updated API/workers/dashboard. Keep PostgreSQL, Redis and identity services running. The [retry rollout guide](JOB-RETRIES.md#rollout-and-validation) explains why older workers must not coexist with delayed retries. Make a database backup first; do not remove volumes.

## Upgrade destination circuit breakers

Build migration/API/worker/notifier/dashboard images. Back up PostgreSQL, drain workers and notifier, and stop the API before applying migration 000012. Start all updated services together; keep PostgreSQL, Redis and identity services running. Older executors bypass circuit admission. See the [rollout guide](CIRCUIT-BREAKERS.md#rollout).

## Observe and restart

```sh
dev/platform.sh status
dev/platform.sh logs api-service worker-service notifier-service
# Stop containers while retaining the named volumes:
dev/platform.sh down
# Rebuild/start with the same persistent state:
dev/platform.sh up
```

Every management mutation and its audit record commit together. Raw credentials never enter audit history. A job's UUID correlates its API acceptance, outbox publication, worker result and callback logs. UI “Access history” is administrative history, not a raw log viewer.

The environment starts with no sample traffic. Submit jobs through the UI or API during the interview; show a key rotation, a denied cross-application read, and persistence after a restart. Do not erase volumes as part of routine restarts.

## Existing scheduler installations

Apply migration 000009 after the existing ownership migration. Existing users are not automatically promoted and existing teams are not assigned guessed owners. Bootstrap a verified platform administrator, then use Platform → Assign first owner for teams with no enabled owner. Assigning that first owner is audited. Existing jobs retain their team/application ownership.

The normal CLI remains a trusted operational tool, including migration backfill and emergency access repair. Routine team/app/key management belongs in the product so authorization and audit records are exercised.

## What matches hosting and what differs

| Area | Same behavior | Environment difference |
|---|---|---|
| Authentication | OIDC verification, sessions, CSRF, current membership checks | Local Keycloak versus corporate provider |
| Administration | Platform and owner APIs/UI, one-time keys, audit transaction | Initial administrator chosen by installation operator |
| Execution | Built API/worker/notifier images, migrations, durable dispatch/recovery | Local capacity versus measured production sizing |
| Persistence | PostgreSQL and Redis AOF; Keycloak in PostgreSQL | Local named volumes versus managed/HA storage |
| Application containers | Non-root users, runtime configuration | Local profile adds read-only roots and dropped capabilities |
| Transport | Same public-origin configuration contract | Local loopback HTTP; hosted deployment requires TLS and secure cookies |

The profile deliberately uses local HTTP to avoid changing the host's trusted certificate store. It is not an internet deployment manifest. Kubernetes continues to use the same application images and environment contract; update auth settings, signing roots, TLS and apply migrations through 000014 before rollout. Production HA, network isolation and hosted validation of execution restrictions remain deployment work.

## Callback signing setup

Run `dev/platform.sh init` again when upgrading an existing local platform. It appends missing signing infrastructure settings, preserves database/identity credentials and existing roots, and keeps the private env file at mode 0600. Do not print, commit or discard that file; a database backup alone cannot reconstruct signing keys.

After migration 000014 and updated API/notifier/dashboard deployment, team owners use **Settings → Callbacks** to stage a key, install it in their receiver and activate it. Existing applications deliberately start without application signing keys. The root is platform infrastructure; it is never handed to a team or receiver.

For an upgrade, stop old notifiers before migration/redeployment so they cannot send unsigned callbacks. Existing pending deliveries wait for application signing setup without consuming their retry budget. Follow [callback signing](CALLBACK-SIGNING.md) for root rotation, emergency revocation and validation, and [the receiver guide](../backend/webhooks/README.md) for a consuming application.
