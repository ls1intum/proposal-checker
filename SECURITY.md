# Security Policy

## Supported Versions

Only the latest release is supported. Fixes go into `main` and the next release.

## Reporting a Vulnerability

**Please do not report security vulnerabilities in public GitHub issues.**

Use one of these channels:

- **GitHub Security Advisories**: [report a vulnerability privately](https://github.com/ls1intum/proposal-checker/security/advisories/new)
- **Email**: [bassner@tum.de](mailto:bassner@tum.de)

Please include:

- what the problem is and what an attacker could do with it
- steps to reproduce or a proof of concept
- the affected part (server, web client, login, deployment)

We confirm a report within 10 business days and send a first assessment within 15 business days.

## In Scope

- bypassing login or permission checks (for example reading another user's review)
- injection (SQL, XSS, CSRF, prompt injection that leaks other users' data)
- exposure of personal data or secrets
- server-side request forgery
- unsafe default settings of the Helm chart or Docker image

## Out of Scope

- problems in third-party services (Keycloak, the LLM providers): report them to their owners
- denial of service and social engineering
- the local development setup (dev login mode)
