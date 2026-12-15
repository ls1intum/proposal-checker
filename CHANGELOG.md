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
- Retry: one at a time per review (a second request gets 409). A review interrupted by a restart can be retried
  at once; the review response has a new field `interrupted`. `canRetry` is true only for the uploader or an
  admin, also in the live error view.
- Versions: a comparison uses only an earlier review of the same person that every reader of the newer one may
  read. Linking reviews of different students gets 409. The version list leaves out reviews the caller cannot
  read.
- Account deletion stops the user's running reviews. A review created for a person while that person's account
  is being deleted gets 409.
- Sharing also answers 409 when an existing link does not accept the requested password.
- All models run through the Logos gateway with one key: the "Cloud" provider now uses `LOGOS_LLM_API_KEY`
  and `LOGOS_LLM_BASE_URL`. `CLOUD_LLM_API_KEY`, `CLOUD_LLM_BASE_URL` and `CLOUD_LLM_API_VERSION` are no
  longer read; `CLOUD_LLM_INSTRUCTOR_MODEL` and `CLOUD_LLM_STUDENT_MODEL` stay.
- Deleting a review stops it if it still runs, and its live stream ends: the stream answers 404 for a deleted
  review or for a user who may no longer read it.
- A new version of a review without an assigned student can only be uploaded by its uploader (others get 403),
  so the version stays with the same person.
- After a review finishes, the page loads the saved review (marks, added findings, owner) before it allows
  edits. When another account signs in in the same browser, open pages reload for that account.
- With dev mode off, sessions from the dev login are no longer accepted.
- Uploads send the account the page was opened with; when another account has signed in since, the server
  answers 409 (optional form field `expectedUserId`). A batch upload stops when its page closes.
- When a supervisor deletes their account, a review that a third person (an admin) uploaded for their student
  moves to the student.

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
- The Morpheus provider (never used in production) and direct Azure OpenAI endpoints. The database still
  accepts the value `morpheus` in old rows.
- Bulk actions (no entry in the audit log) and the workload and student-trends admin endpoints (no page in
  the web client used them).
