# Build context: repository root (docker build -f docker/Dockerfile .)

# 1. Web client (Node.js only at build time)
FROM node:24-slim AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
# The guidelines page imports the guideline markdown from the server tree.
COPY server/internal/llm/guidelines/ /src/server/internal/llm/guidelines/
RUN npm run build

# 2. Go server
FROM golang:1.27-trixie AS server
WORKDIR /src/server
COPY server/go.mod server/go.sum ./
RUN go mod download
COPY server/ ./
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/proposal-checker ./cmd/server

# 3. Runtime: Debian slim with Poppler (pdftotext, pdftoppm, pdfinfo)
FROM debian:trixie-slim
RUN apt-get update \
    && apt-get upgrade -y \
    && apt-get install -y --no-install-recommends poppler-utils ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --system --gid 1001 app \
    && useradd --system --uid 1001 --gid app --home-dir /app --shell /usr/sbin/nologin app \
    && mkdir -p /data/uploads /app \
    && chown app:app /data/uploads

WORKDIR /app
COPY --from=server /out/proposal-checker /app/proposal-checker
COPY --from=web /src/web/dist /app/web

ENV PORT=3000 \
    WEB_DIR=/app/web \
    UPLOAD_DIR=/data/uploads \
    XDG_CACHE_HOME=/tmp/.cache

USER 1001:1001
EXPOSE 3000 9090

HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
  CMD ["/app/proposal-checker", "healthcheck"]

ENTRYPOINT ["/app/proposal-checker"]
