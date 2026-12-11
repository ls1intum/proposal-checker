# Proposal Checker

AI-assisted review of thesis proposals and theses for computer science students. Upload a PDF and get
structured, actionable feedback based on the chair's writing guidelines: structure, problem and objectives,
bibliography, figures, writing style, formatting, AI transparency and schedule (theses also: related work,
methodology, evaluation).

## How It Works

1. Upload a PDF proposal or thesis.
2. The server extracts the text per page and renders page images.
3. One LLM check per check group runs in parallel (9 for proposals, 11 for theses).
4. A final LLM call merges, deduplicates and ranks the findings; for a new version it also compares them with
   the previous one.
5. Progress streams to the browser in real time (Server-Sent Events).

## Documentation

- [User guide](docs/user-guide.md)
- [Administrator guide](docs/admin-guide.md): deployment, configuration, secrets, public endpoints, monitoring, rollback
- [Maintainer guide](docs/maintainer-guide.md): architecture, component diagram, development, tests, releases
- [Personal data inventory](docs/pii-inventory.md)
- [AGENTS.md](AGENTS.md): rules for coding agents
- [Security policy](SECURITY.md), [Changelog](CHANGELOG.md), [AET compliance record](COMPLIANCE.yaml)

## Quick Start (local)

Needs Docker, or Go, Node.js 24 and Poppler for development (see the maintainer guide).

```bash
cp .env.example .env.local   # fill in AUTH_SECRET, Keycloak, POSTGRES_PASSWORD and one LLM provider
docker compose --env-file .env.local -f docker/docker-compose.yml up --build
```

Open [http://localhost:3000](http://localhost:3000).

## LLM Providers

Admins choose per role which providers are enabled (Admin → Role configuration).

- **Cloud** (OpenAI models via the Responses API): an OpenAI-compatible gateway such as Logos, or an Azure
  OpenAI endpoint (`api-version` and the `api-key` header are added automatically). Admins and PhD researchers
  can choose the instructor or the student model; students get the student model.
- **Logos**: self-hosted open-weight model, OpenAI-compatible.
- **Morpheus**: self-hosted open-weight model (Open WebUI API), off by default.

## Tech Stack

- **Server**: Go, Gin, pgx, goose migrations, go-oidc, Prometheus client; Poppler for PDFs
- **Web client**: React 19, Vite, React Router, Tailwind CSS 4, shadcn/ui
- **Database**: PostgreSQL
- **Deployment**: container image on GHCR, Helm chart for Kubernetes

## License

[MIT](LICENSE)
