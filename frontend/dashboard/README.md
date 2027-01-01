# Scheduler dashboard

The Next.js dashboard is the human interface for the distributed job scheduler.
It supports OIDC login, team/application scope selection, job submission and
inspection, platform onboarding, team administration and callback-key management.

## Trust boundary

The browser talks to same-origin Next.js routes. Those routes proxy a fixed
allowlist of paths and methods to the Go API configured by `API_URL`. The browser
never receives an application API key or chooses an upstream API address. The Go
API validates the HttpOnly session, current membership, role, CSRF token and
request origin.

## Local development

The recommended full environment is the repository's persistent platform:

```bash
cd ../..
make platform-init
make platform-up
```

For dashboard-only development, install dependencies and point the server-side
proxy at a configured API:

```bash
npm ci
API_URL=http://localhost:3001 npm run dev
```

Open <http://localhost:3000>. A usable authenticated session still requires a
configured OIDC issuer, scheduler migrations and explicit team membership. Use the
[local platform guide](../../docs/LOCAL-PLATFORM.md) for the complete onboarding
flow.

## Checks

```bash
npm run lint
npm run build
```

The production build performs TypeScript checking. Browser login, authorization,
team switching and stale-response behavior are exercised by the release validation
under `test/platform/browser`.

## Important implementation rules

- Keep authenticated responses private and uncached.
- Include team/application scope in client requests and ignore stale responses
  after switching scope or signing out.
- Treat UI role checks as presentation only; the Go API remains authoritative.
- Do not log cookies, CSRF tokens, OIDC codes or application keys.
- Read `AGENTS.md` and the installed Next.js guides before changing framework
  APIs; this repository uses a newer Next.js release with breaking changes.
