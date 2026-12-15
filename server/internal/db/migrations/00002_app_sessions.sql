-- +goose Up
-- Server-side login sessions of the Go server. The browser only holds a random
-- session id; this table stores its SHA-256 hash. Keycloak tokens are stored
-- encrypted (AES-GCM, key derived from AUTH_SECRET), never in plaintext.
CREATE TABLE IF NOT EXISTS app_sessions (
  id_hash TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  user_name TEXT NOT NULL DEFAULT '',
  user_email TEXT NOT NULL DEFAULT '',
  role TEXT,
  id_token_enc BYTEA,
  refresh_token_enc BYTEA,
  access_expires_at TIMESTAMPTZ NOT NULL,
  expires_at TIMESTAMPTZ NOT NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_app_sessions_expires ON app_sessions(expires_at);
CREATE INDEX IF NOT EXISTS idx_app_sessions_user ON app_sessions(user_id);

-- +goose Down
DROP TABLE IF EXISTS app_sessions;
