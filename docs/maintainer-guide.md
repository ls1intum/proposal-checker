# Maintainer Guide

How the Proposal Checker is built, tested and released.

## Components

```mermaid
flowchart LR
  user[Browser: React web client] -- HTTPS, cookie session --> server
  subgraph container[Container image]
    server[Go server<br/>Gin, API, SSE]
    pipeline[Review pipeline<br/>checks + merge]
    retention[Retention job]
    poppler[Poppler<br/>pdftotext, pdftoppm]
    server --> pipeline
    pipeline --> poppler
  end
  server -- OIDC + PKCE --> keycloak[AET Keycloak]
  server -- SQL --> pg[(PostgreSQL)]
  retention --> pg
  server -- PDFs --> volume[(Upload volume)]
  pipeline -- streaming HTTPS --> llm[LLM providers<br/>Logos, Morpheus]
  prometheus[Prometheus] -- bearer token :9090 --> server
```

## Repository layout

| Path | Content |
|---|---|
| `server/cmd/server` | Entry point: config, migrations, HTTP server, metrics server, background jobs |
| `server/internal/api` | HTTP handlers and routes, permission checks |
| `server/internal/auth` | Keycloak login (OIDC, PKCE), server-side sessions, role mapping, dev login (build tag `devlogin`) |
| `server/internal/db` | PostgreSQL access (pgx) and goose migrations in `migrations/` |
| `server/internal/llm` | Streaming client (Chat Completions and Responses API), prompts, JSON validation, checks, merge |
| `server/internal/pipeline` | One review run: PDF text and images, parallel checks, merge, version comparison |
| `server/internal/sessions` | In-memory store of live review events for SSE replay |
| `server/internal/pdf`, `uploads`, `limits`, `sharepw`, `tokens`, `export`, `metrics`, `retention`, `httpx` | Helpers |
| `server/internal/llm/prompts`, `guidelines` | Prompt texts and the chair's writing guidelines (embedded) |
| `web/` | React 19 single-page app (Vite, React Router, Tailwind, shadcn/ui) |
| `docker/`, `helm/` | Image and Kubernetes chart |

## How a review runs

1. `POST /api/review` stores the PDF, creates a review row and an in-memory session, starts the pipeline in
   the background and returns `{ id }` (HTTP 202).
2. The browser opens `GET /api/review/{id}/stream` (Server-Sent Events). Every event is stored, so a reconnect
   replays all past events first.
3. The pipeline extracts text per page (`pdftotext`) and renders page images (`pdftoppm`), then runs one LLM
   call per check group in parallel (proposal: 9 groups, thesis: 11). Each call asks for JSON, which is
   validated; an invalid answer gets one fix retry. Failed calls are retried up to 5 times with backoff.
4. A merge call removes duplicates and ranks the findings (at most 25) and, for a new version, compares them
   with the previous version.
5. The result is written to the review row. A write only applies to the attempt that is still current
   (status `running` and the same `retry_count`), so a cancelled or replaced attempt cannot overwrite it.

## Local development

Needs Go (version in `server/go.mod`), Node.js 24, Poppler and Docker.

```bash
# Database
docker run -d --name pc-dev-pg -e POSTGRES_PASSWORD=dev -p 127.0.0.1:5432:5432 postgres:18-alpine

# Server with test logins (no Keycloak needed)
cd server
DATABASE_URL=postgres://postgres:dev@localhost:5432/postgres?sslmode=disable \
AUTH_SECRET=$(openssl rand -base64 32) AUTH_DEV_MODE=true AUTH_URL=http://localhost:3000 PORT=3100 \
LOGOS_LLM_API_KEY=... go run -tags devlogin ./cmd/server

# Web client with hot reload on http://localhost:3000 (proxies /api to :3100)
cd web && npm ci && npm run dev
```

## Checks and tests

```bash
cd server
gofmt -l .                     # must print nothing
go vet ./... && go vet -tags devlogin ./...
TEST_DATABASE_URL=postgres://...  go test -race ./...   # DB tests create and drop their own database

cd web
npm run lint && npm run typecheck && npm run build
```

CI (`.github/workflows/build.yml`) runs all of these on every pull request, with a PostgreSQL service for the
database tests, then builds the image, scans it with Trivy (fails on fixable critical or high findings) and
creates an SPDX SBOM. Pushes to `main` and version tags publish the image to GHCR.

Notable tests:

- `internal/llm/prompts_test.go`: prompts are byte-identical to the former TypeScript prompts.
- `internal/tokens`: token counts match `js-tiktoken`.
- `internal/sharepw`: share password hashes are compatible with the former server.
- `internal/llm/client_test.go`: request and stream format of every provider type against a fake server.
- `internal/db/db_integration_test.go`: migrations, version chains, the terminal-write guard and retention.

## Changing the database

Add a new file `server/internal/db/migrations/000NN_name.sql` with `-- +goose Up` (and `-- +goose Down` if
possible). Never edit a migration that has been released. Keep changes backward compatible for one release
(add first, remove later) so a rollback keeps working.

## Releases

Versions follow Semantic Versioning.

1. Update `CHANGELOG.md` (move "Unreleased" to the new version) and `appVersion`/`version` in
   `helm/proposal-checker/Chart.yaml`.
2. Merge to `main`, then tag: `git tag v1.2.3 && git push origin v1.2.3`.
3. CI publishes `ghcr.io/ls1intum/proposal-checker:1.2.3` and `:1.2`.
4. Deploy with the new tag (see the administrator guide), roll back with the previous tag.

Dependencies are updated by Renovate (`renovate.json`); GitHub Actions are pinned to commit SHAs.
