-- Company-owned additive schema, installed separately from upstream migrations.
BEGIN;
SET LOCAL lock_timeout='3s';
CREATE SCHEMA IF NOT EXISTS company_traffic;
CREATE TABLE IF NOT EXISTS company_traffic.events (
  instance uuid NOT NULL, seq bigint NOT NULL, at_utc timestamptz NOT NULL,
  kind text NOT NULL, request_id uuid, attempt_id uuid, user_id bigint NOT NULL,
  up_bytes bigint NOT NULL, down_bytes bigint NOT NULL, decoded_bytes bigint NOT NULL,
  meta jsonb, PRIMARY KEY(instance,seq)
);
CREATE INDEX IF NOT EXISTS traffic_time ON company_traffic.events(kind,at_utc);
CREATE INDEX IF NOT EXISTS traffic_retention ON company_traffic.events(at_utc);
CREATE INDEX IF NOT EXISTS traffic_attempt ON company_traffic.events(attempt_id,kind) WHERE attempt_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS traffic_request ON company_traffic.events(request_id) WHERE kind='request';
REVOKE ALL ON SCHEMA company_traffic FROM PUBLIC;
COMMIT;
