# Personal Data Inventory

This list covers every place where the Proposal Checker stores or sends personal data
(AET Service Development Guidelines, section 12).

## Who is affected

- **Students** who upload a proposal or thesis.
- **Supervisors** (PhD researchers) and **administrators** who read reviews, comment or change settings.

## Stored data

| Data | Where | Purpose | Deleted when |
|---|---|---|---|
| Keycloak user ID, name, email, app role | PostgreSQL `users` | Show names, assign supervisors, permission checks | The user deletes their account (Privacy page → "Delete all my data") |
| Login session: user ID, name, email, role, encrypted ID and refresh token | PostgreSQL `app_sessions` | Keep the user signed in; tokens are encrypted with AES-GCM | Sign-out, or at most one day after the 8-hour session expires (daily cleanup) |
| Uploaded PDF and rendered page images | Persistent volume (`UPLOAD_DIR`) | Run the checks; retry a failed review | 24 hours after upload (hourly cleanup), or earlier with its review |
| Review: owner ID, name, email, file name, chosen supervisor/student, results (with quotes from the document), comments and finding status with author names | PostgreSQL `reviews`, `review_versions`, `revision_summaries`, `annotation_history` | Show feedback, track revisions, let supervisors comment | `RETENTION_DAYS` (default 365) after the last change, or at once when the user deletes the account. A single review deleted by the user is hidden at once and removed by the retention job |
| Audit log: user ID, email, action | PostgreSQL `review_audit_log` | Trace who did what on a review | With its review |
| Check statistics (durations, token counts, no document text) | PostgreSQL `check_performance` | Admin analytics | With its review |
| Request logs: time, route, status, duration, request ID (no user data, no document text) | Container stdout | Operations | Log retention of the cluster |

Share links store a random token and, if set, a PBKDF2 hash of the share password; no extra personal data.

## External services

| Service | Data sent | Why | Notes |
|---|---|---|---|
| AET Keycloak (OIDC) | Login flow; returns ID, name, email, roles | Sign-in | Operated by AET |
| Logos LLM gateway (AET) | Document text and page images, check instructions | Create the review | Operated by AET. Self-hosted open-weight models; the "cloud" models are proxied by Logos to Azure OpenAI |
| Morpheus (TUM) | Document text and page images, check instructions | Optional open-weight model | Off by default; an admin can enable it per role |

No other external service receives data. The web client loads no third-party scripts or fonts.

## Rights of users

- **Export**: Privacy page → "Export all my data" (JSON with the user record and all reviews).
- **Delete**: Privacy page → "Delete all my data" removes the account, all reviews and their PDFs.
