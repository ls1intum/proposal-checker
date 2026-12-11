# Changelog

All notable changes are listed here. Versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

## [1.0.0]

### Changed

- The server is now a Go service (Gin) instead of Next.js on Node.js. The web client is a static React app
  built with Vite and served by the Go server. API paths and JSON shapes stay the same.
- Login sessions are stored server-side in PostgreSQL with encrypted tokens; the cookie holds only a random ID.
- Database schema changes run through goose migrations. The first migration matches the former schema, so
  existing databases are taken over unchanged.
- Container image: `ghcr.io/ls1intum/proposal-checker`, runs as a non-root user with a read-only root file
  system in the Helm chart.
- Improvement, revision summary and conflict data are returned only to users who may read the review, and a
  comparison only uses earlier versions of the same document owner and student.
- Logout through a link on another site is refused.
- A review's result reaches the browser only after it is saved. With 50 reviews running at once, new reviews
  get 503 and are not started.
- Sharing answers 409 when a link with weaker settings (no password, later expiry) already exists.
- Logs contain no model output or provider messages, only error kinds and codes.

### Added

- Reviews and their data are deleted `RETENTION_DAYS` (default 365) after their last change.
- Readiness endpoint `/api/ready` (checks the database) and Prometheus metrics on a separate port with a
  bearer token.
- JSON logs, rate limit on the login endpoints, CI with tests, Trivy image scan and SBOM.
- Documentation for users, administrators and maintainers, PII inventory, SECURITY.md, LICENSE (MIT).

### Removed

- Features that were never used in production (no stored data): notifications, pinned reviews, tags,
  comment reactions, deadlines, schedules, peer pairing, prompt snippets, custom prompts, finding patterns,
  finding approvals, severity overrides, SLAs, token usage, review relationships, readiness checklist and
  the related admin dashboards. Their database tables stay untouched.
- Bulk actions (no entry in the audit log) and the workload and student-trends admin endpoints (no page in
  the web client used them).
