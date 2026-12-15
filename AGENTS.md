# AGENTS.md

Guidance for coding agents (and humans) working in this repository.

## What this is

An AI-assisted reviewer for thesis proposals and theses of a CS research group. A user uploads a PDF; the
server runs one LLM check per check group in parallel, merges the findings and streams progress to the
browser over Server-Sent Events. See `docs/maintainer-guide.md` for the architecture and a component diagram.

## Layout

- `server/`: Go 1.27 module (Gin, pgx, goose). Entry point `server/cmd/server`.
- `web/`: React 19 single-page app (Vite, React Router 8, Tailwind CSS 4, shadcn/ui). Path alias `@/*` → `web/src/*`.
- `docker/`, `helm/`: image and Kubernetes chart. `docs/`: user, administrator and maintainer guides, PII inventory.

## Commands

```bash
cd server && gofmt -l . && go vet ./... && go test ./...        # TEST_DATABASE_URL enables DB tests
cd server && go run -tags devlogin ./cmd/server                 # needs DATABASE_URL, AUTH_SECRET, AUTH_URL, AUTH_DEV_MODE=true
cd web && npm ci && npm run dev                                 # http://localhost:3000, proxies /api to :3100
cd web && npm run lint && npm run typecheck && npm run build
docker build -f docker/Dockerfile .                             # from the repo root
```

## Rules

- Every API route checks the session and the role (`requireAuth`, `requireRole`, `canAccess` in
  `server/internal/api/server.go`). Public routes are only `/api/health`, `/api/ready` and `/api/auth/*`.
  If you add a public route, list it in `docs/admin-guide.md`.
- Review access: owner, the student or supervisor named on the review, or an admin (`canAccess`). Never return
  another user's review without it.
- Keep JSON field names and shapes stable; the web client depends on them.
- Schema changes only as new goose migrations in `server/internal/db/migrations/`; never edit a released one.
- Prompts live in `server/internal/llm/prompts/`; `prompts_test.go` pins their exact text against
  `testdata/expected-prompts.json`. Update that file on purpose when you change a prompt.
- Do not log document text, tokens, passwords or API keys.
- The dev login exists only with the `devlogin` build tag; release images must not have it.
- Do not commit secrets. `.env*` (except `.env.example`) and `helm/values-secrets.yaml` are ignored.
- Paid LLM providers cost money: use the `logos-local` provider for manual tests.
