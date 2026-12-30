# Job execution and outbound destination policy

Status: implemented and validated locally on 2026-12-30. This completes the next S01 application-level boundary after team authentication. Network isolation and trusted custom-code sandboxing remain separate deployment work.

## Why this change

An application key proves who submitted a job. It does not make arbitrary commands or destinations safe. Workers have database access, and both workers and notifiers can reach internal services. We therefore validate requested work at admission and again at execution using one shared policy package.

| Decision | Reason |
|---|---|
| Shell disabled by default in API and worker | A queued job cannot bypass the current policy; team credentials never enable shell execution |
| Exact origin allowlist | Approval means one scheme, host and effective port; paths cannot change the destination authority |
| Explicit CIDRs for private/local services | Internal integration remains possible without granting every job access to the private network |
| Resolve, validate all answers, dial a validated IP | DNS changes cannot move a connection outside the approved address set between checking and dialing |
| No redirects or environment proxies | Prevent secondary destinations and proxy settings from bypassing the checked connection |
| Permanent policy failures | Denied jobs/notifications reach a visible terminal outcome without repeatedly attempting prohibited work |
| Shared Go policy module | API, worker and notifier use the same parsing, error codes and destination rules |

## Configuration

Configure the same values on API, worker and notifier:

```dotenv
ALLOW_SHELL_JOBS=false
EXECUTION_ALLOWED_DESTINATIONS=[]
```

No destinations means HTTP jobs and callbacks are disabled; noop jobs remain usable. Platform operators configure an exact origin per approved receiver:

```json
[
  {"origin":"https://tasks.example.com"},
  {"origin":"http://billing-service:8080","cidrs":["10.20.30.40/32"]}
]
```

Without CIDRs, an approved origin may resolve only to public addresses. When CIDRs are supplied, every resolved address must match one of them. Prefer host prefixes (/32 for IPv4, /128 for IPv6); an approved subnet explicitly trusts all addresses in it. Loopback is permitted only when explicitly pinned for a local test receiver. Unspecified, multicast, link-local, known metadata and address-translation ranges remain blocked even with a CIDR exception. IPv4-mapped IPv6 addresses are checked as IPv4.

These are platform-wide destination approvals, not per-team destination credentials. Receivers must still authenticate/authorize callers as appropriate. Per-application approval workflows are outside this increment. Do not approve scheduler databases, Redis, identity administration or metadata services as task destinations.

Configuration is loaded once at startup; invalid JSON, unknown fields, malformed origins/CIDRs or invalid booleans stop startup. Apply configuration consistently and restart services. A policy change cannot undo already completed external effects. Existing pooled connections remain tied to the validated destination; restarting closes them.

### Apply an approved destination locally

Edit the existing ignored `.local/platform.env` file, preserving its infrastructure secrets. Add or update these two entries (do not replace the file):

```dotenv
ALLOW_SHELL_JOBS=false
EXECUTION_ALLOWED_DESTINATIONS='[{"origin":"https://tasks.example.com"}]'
```

Replace the example origin with your actual receiver. Approve only destinations the platform should contact. For a private receiver, add its expected CIDRs as shown above; a container's localhost refers to that container, not your laptop. Docker-assigned addresses may change, so configure a stable receiver address or a deliberately approved service subnet. A changed address outside that range is rejected.

Run `dev/platform.sh up` to recreate services with consistent settings, then refresh the dashboard. Submit Job shows approved origins; no destination approval is inferred from creating a team or an application. This increment uses operator configuration, not a destination-management UI. Keep the list empty until a receiver is chosen.

For Kubernetes, update the two entries in `k8s/config/configmap.yaml`, apply the ConfigMap, and roll API, worker and notifier deployments together. Environment variables already loaded by running pods do not refresh automatically. Build Go service images from the backend root as documented in [Kubernetes setup](KUBERNETES.md).

## Request and execution flow

```mermaid
flowchart TD
    Submit[Application submits or edits job] --> Auth[Authenticate and authorize application/team]
    Auth --> Validate[Validate type, HTTP destination and callback]
    Validate -->|Denied| Reject[Return clear 400/403; persist no job/outbox change]
    Validate -->|Allowed| Commit[Commit job and outbox together]
    Commit --> Redis[Dispatcher publishes identifiers to Redis]
    Redis --> Claim[Worker claims current PostgreSQL attempt]
    Claim --> Policy[Check current execution policy]
    Policy --> Resolve[Resolve destination and validate all IPs]
    Resolve --> Dial[Connect directly to an approved IP]
    Dial --> Outcome[Commit outcome and notification obligation]
    Outcome --> Notifier[Notifier independently enforces current destination policy]
```

Admission validates syntax, exact origin and literal addresses without making DNS a dependency of the database transaction. DNS is checked by the process making the connection, including for jobs admitted before a policy change. TLS continues to verify the original hostname. API errors and lifecycle logs report stable reason codes and job/request scope; they do not include full URLs, credentials or query parameters.

A blocked queued job is failed through the normal fenced outcome transaction, with DLQ and optional notification obligations. Its notification is separately evaluated; a prohibited callback is exhausted without sending. Redis acknowledgement still follows durable outcome commit.

## Shell opt-in

ALLOW_SHELL_JOBS=true is only for a separately trusted installation. It does not create a sandbox, isolate tenants or make arbitrary shell commands safe. The shared local and Kubernetes profiles default to false. Shared deployments should use approved HTTP handlers or a future isolated custom-worker interface.

## Validation and rollout

Test default denial, API create/edit rejection, already-queued shell rejection, exact ports/hosts, IPv4/IPv6, private address exceptions, mixed DNS answers, DNS changes, direct-IP dialing, redirect refusal, proxy bypass prevention, deadlines and sanitized errors. Preserve recovery/outbox/notification tests. Run all Go modules with race detection and vet, frontend checks, Compose validation and container smoke tests.

No database migration is required. Upgrade API, workers and notifier together; review already-pending HTTP/shell work and callback destinations before enabling the new policy. Update the dashboard to show available job types and approved destinations. This change does not implement submission idempotency, delayed job retries, admission quotas, network policies or a custom-code sandbox.

### Verified behavior

| Check | Result |
|---|---|
| All five Go modules, including PostgreSQL/Redis integration, race detector and vet | Passed |
| Dashboard lint, TypeScript and production image build | Passed |
| API/worker/notifier image builds | Passed |
| Isolated containers: approved HTTP job and callback | Completed and delivered |
| API submission with shell, forbidden URL or forbidden callback | Rejected before persistence |
| Approved URL redirects to a blocked receiver | Failed with `redirect_not_allowed`, zero execution retries |
| Previously queued shell job | Failed durably with `shell_jobs_disabled`, command did not execute |
| Previously queued forbidden callback | Exhausted after one policy check; blocked receiver received no requests |
| Browser display fixtures | Default denial, approved origin/payload and explicit trusted-shell visibility passed; no live records changed |
| Compose and Kubernetes schemas | Three Compose configs passed; 26 Kubernetes resources validated, four CRDs skipped without schemas |
| Lifecycle logs | Policy decisions present; test API key absent |

The container scenario used disposable PostgreSQL/Redis and receivers. No test jobs or identities were added to the presentation environment. These checks establish behavior, not heavy-load capacity.

For repeatable backend validation, run `make integration` with disposable `TEST_DATABASE_URL` and `TEST_REDIS_ADDR` fixtures; it includes the policy, API, worker and notifier regression tests. See [validation guide](DURABLE-DISPATCH.md) for fixture setup.
