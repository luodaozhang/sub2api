-- Company-owned additive schema for strict Codex session routing.
-- Applied idempotently by codexsessionroute.Start without modifying upstream migrations.
CREATE SCHEMA IF NOT EXISTS company_codex;
CREATE TABLE IF NOT EXISTS company_codex.session_routes (
  group_id bigint NOT NULL,
  session_hash text NOT NULL,
  api_key_id bigint NOT NULL,
  account_id bigint NOT NULL,
  identity_hash text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  expires_at timestamptz NOT NULL,
  PRIMARY KEY (group_id, session_hash)
);
CREATE INDEX IF NOT EXISTS codex_session_routes_expires_idx
  ON company_codex.session_routes (expires_at);
