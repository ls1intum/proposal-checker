# Administrator Guide

How to run, configure and operate the Proposal Checker.

## What runs

One container image (`ghcr.io/ls1intum/proposal-checker:<version>`) with:

- the Go server (JSON API, login, review pipeline, retention job),
- the built web client (static files served by the same server),
- Poppler (`pdftotext`, `pdftoppm`, `pdfinfo`) for reading and rendering PDFs.

It needs a PostgreSQL database (14 or newer) and a volume for uploaded PDFs. The container runs as user 1001 and
needs no write access outside `/data/uploads` and `/tmp`.

| Port | Use | Exposed |
|---|---|---|
| 3000 | Web client and API | Through the ingress |
| 9090 | Prometheus metrics (`/metrics`) | Cluster-internal only, bearer token required |

Run **one replica**. Live review progress is held in memory; a second replica would not see it. The Helm chart
uses the `Recreate` strategy for this reason.

## Install with Helm

The chart is in `helm/proposal-checker`. Put secrets in a values file that is not committed (see
`helm/values-secrets.example.yaml`):

```bash
helm upgrade --install proposal-checker helm/proposal-checker \
  -n proposal-checker -f helm/values-secrets.yaml --set image.tag=1.0.0
kubectl rollout status deployment/proposal-checker -n proposal-checker
```

Before an upgrade, compare the rendered manifest with the live one and check that only the expected parts change:

```bash
helm get values proposal-checker -n proposal-checker -o yaml   # compare with your values file
helm template proposal-checker helm/proposal-checker -n proposal-checker -f helm/values-secrets.yaml > /tmp/new.yaml
helm get manifest proposal-checker -n proposal-checker | diff - /tmp/new.yaml
```

Database migrations run automatically at start (goose, embedded in the binary). They only add tables, columns
and indexes; the first migration is the schema of the former Node.js server, so an existing database is
taken over unchanged.

## Configuration

Plain settings (`env` in the chart):

| Variable | Default | Meaning |
|---|---|---|
| `AUTH_URL` | none, required | Public base URL, for example `https://proposal.example.org`. Login callback and secure cookies use it |
| `AUTH_KEYCLOAK_ID` | none, required | Keycloak client ID |
| `AUTH_KEYCLOAK_ISSUER` | none, required | Keycloak realm URL |
| `AUTH_ROLE_ADMIN`, `AUTH_ROLE_PHD`, `AUTH_ROLE_STUDENT` | `admin`, `phd`, `student` | Comma-separated Keycloak roles that map to each app role |
| `UPLOAD_DIR` | `/tmp/proposal-checker-uploads` (chart: `/data/uploads`) | Where PDFs are stored |
| `RETENTION_DAYS` | `365` | Reviews and their data are deleted this many days after their last change |
| `MAX_PDF_SIZE_MB` | `10` | Upload size limit |
| `MAX_PDF_PAGES`, `MAX_PDF_PAGES_THESIS` | `20`, `100` | Page limits per review mode |
| `RATE_LIMIT_MAX`, `RATE_LIMIT_WINDOW_MS` | `10`, `3600000` | Reviews per user per window (admins are exempt) |
| `PORT`, `METRICS_PORT` | `3000`, `9090` | Listen ports |
| `DATABASE_SSL` | off | `true` adds `sslmode=verify-full` to `DATABASE_URL` when it has no `sslmode` |

Secrets (`secrets` in the chart, stored in a Kubernetes Secret):

| Variable | Meaning |
|---|---|
| `AUTH_SECRET` | At least 32 characters; encrypts session tokens and login cookies. Generate with `openssl rand -base64 32` |
| `AUTH_KEYCLOAK_SECRET` | Keycloak client secret |
| `DATABASE_URL` | PostgreSQL connection string (when the bundled database is off) |
| `PGPASSWORD` | Optional: the database password, when `DATABASE_URL` has none (the bundled database uses this) |
| `METRICS_TOKEN` | Bearer token for `/metrics`. Empty disables the metrics port |
| `CLOUD_LLM_API_KEY`, `CLOUD_LLM_BASE_URL`, `CLOUD_LLM_INSTRUCTOR_MODEL`, `CLOUD_LLM_STUDENT_MODEL`, `CLOUD_LLM_API_VERSION` | Cloud provider (Logos gateway or an Azure OpenAI endpoint) |
| `LOGOS_LLM_API_KEY`, `LOGOS_LLM_BASE_URL`, `LOGOS_LLM_MODEL` | Logos open-weight model |
| `MORPHEUS_LLM_API_KEY`, `MORPHEUS_LLM_BASE_URL`, `MORPHEUS_LLM_MODEL` | Morpheus open-weight model |

A provider without an API key is shown as unavailable. Which roles may use which provider is set in the app
(Admin → Role configuration).

`AUTH_DEV_MODE=true` enables test logins without Keycloak. Release images refuse to start with it; it works only
in a binary built with `-tags devlogin` for local development.

## Public endpoints

Everything else needs a signed-in user and a role check.

| Path | Purpose | Personal data |
|---|---|---|
| `/api/health` | Liveness (process is up) | No |
| `/api/ready` | Readiness (database reachable) | No |
| `/api/auth/signin`, `/api/auth/callback/keycloak`, `/api/auth/federated-signout` | Keycloak login and logout | No (redirects only) |
| `/api/auth/session`, `/api/auth/providers` | Current session (empty for guests), login options | Only the caller's own session |
| `/`, `/privacy`, `/guidelines` and the static web client | Start page, privacy statement and imprint links, writing guidelines | No |

`/api/auth/*` is limited to 120 requests per minute per client IP.

## Security settings in the server

- Response headers: `Strict-Transport-Security` (1 year, includeSubDomains), `Content-Security-Policy`,
  `X-Content-Type-Options: nosniff`, `Referrer-Policy`, `X-Frame-Options: SAMEORIGIN`.
- No CORS headers: other origins cannot call the API. State-changing API calls from other sites are refused
  (`Origin`/`Sec-Fetch-Site` check).
- Sessions: an opaque cookie (`HttpOnly`, `Secure`, `SameSite=Lax`); the session row in PostgreSQL holds the
  Keycloak tokens encrypted with AES-GCM. Sessions last at most 8 hours; tokens are refreshed through Keycloak.
- Login uses OIDC with PKCE, state and nonce; ID tokens are verified (signature, issuer, audience, expiry).
- Review submissions are rate limited per user; share-link passwords allow 5 attempts per 15 minutes.

## Monitoring

- **Logs**: JSON lines on stdout, one per request (method, route, status, duration, request ID) and per event.
  They contain no document text, tokens or passwords.
- **Metrics** on port 9090, path `/metrics`, header `Authorization: Bearer <METRICS_TOKEN>`. Besides the Go
  runtime metrics:
  - `proposal_checker_reviews_started_total`
  - `proposal_checker_reviews_finished_total{result="done|error"}`
  - `proposal_checker_retention_deleted_reviews_total`
  - `http_requests_total{route,method,status}`, `http_request_duration_seconds{route,method}`
- **Alerts** go to the service owner (see `COMPLIANCE.yaml`). Suggested alerts: readiness failing for 5 minutes,
  `reviews_finished_total{result="error"}` rising faster than `result="done"`.

## Data retention

A job runs one minute after start and then every 24 hours. It deletes:

- reviews whose last change is older than `RETENTION_DAYS`, with their versions, revision summaries, comments
  history, audit log and statistics (batches of 200; running reviews are skipped),
- expired login sessions,
- uploaded PDFs and rendered pages older than 24 hours (an hourly job also does this).

Users can export or delete all their data on the Privacy page.

## Backups

The application data is in PostgreSQL; back it up with the database's own backup. PDFs live at most 24 hours
and are not backed up.

## Upgrade and rollback

1. Note the running version: `kubectl get deploy proposal-checker -n proposal-checker -o jsonpath='{..image}'`.
2. Upgrade with `--set image.tag=<new version>` (see above).
3. To roll back, run `helm rollback proposal-checker <revision> -n proposal-checker` (list revisions with
   `helm history`), or upgrade again with the old tag.

Take a database backup before every upgrade. Migrations in 1.0.0 only add tables (`app_sessions` and
goose's version table). If a later release notes a migration that is not backward compatible, restore the
backup taken before the upgrade when you roll back.
