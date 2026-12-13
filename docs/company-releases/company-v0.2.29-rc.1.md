# Company release company-v0.2.29-rc.1

Production upgrade from company-v0.2.28-rc.4 to official v0.2.29 requested on 2026-12-13.

## Source

Official v0.2.29 resolves to b0d97176144fddc6e860a011bb43e10397650165. The currently running production company tag company-v0.2.28-rc.4 resolves to 803ae36e9170dd22f81c597a34215d5d327365a9, built on top of company-v0.2.28-rc.3 at 983004ab427fa47040c8a413442d9557df892b75. Its merge base with official v0.2.29 is official v0.2.28 at aa5d53fe81509314f371d53e3b3aa6495ac88b00.

Because company-v0.2.28-rc.3 and company-v0.2.28-rc.4 had not been pushed to GitHub origin, both tags were verified against the production host build artifacts on 172.16.111.192 before rebasing. The running container image is sub2api-company:0.2.28-rc.4 with digest sha256:2a4ef3945f3c3f273c9df1522e376dc762d2a42a5e0ba7a13fcd587fb57f44b6. Local git archive reproduction from imported host bundles (rc3.bundle sha256 d768ea29a923e8ef28a144bb5b9c5a01ddc4aa1e83a476e23b64ff9282ced36c, rc4-tag.bundle sha256 dd8c1ed0eedca334b2405377c1bb00b2d88087ffb42233f66f698af7de8ed323) matched the host BUILD_RECORD hashes byte-for-byte: rc.3 source archive 0993170f0d2bde871a6226a4d00f86c59f4e8d4f0bb383be0f9b753a72b62aa1, rc.3 Dockerfile 5d9077b33ccb7e89133aa13d596727ac20f64d6212cd7900bd22595c8f48aa72, and rc.4 source archive be77cd8fd9302366c3f41b060e564a7a7cefbc0c379b760fe3a985ac8ef66f0b.

## Company patch dispositions

All six functional company commits from v0.2.28..company-v0.2.28-rc.4 applied cleanly on top of v0.2.29. Five upstream OpenAI gateway and WebSocket files overlapped between v0.2.28..v0.2.29 and the company traffic metering commits (openai_gateway_handler.go, openai_gateway_forward.go, openai_gateway_passthrough.go, openai_ws_forwarder_ingress.go, openai_ws_v2_passthrough_adapter.go). Manual diff review confirmed upstream only added GPT-6.3 request normalization and persistent reasoning effort ceiling checks prior to upstream forwarding and frame relay, leaving all retry and turn traffic hooks intact.

| Previous commit | Disposition and target evidence | Tests |
| --- | --- | --- |
| 93601d619 | Retain in 7046031ca. Moderation excerpt limit stays at 12000 runes and nonhit retention remains capped at seven days with default three days, along with RiskControlView UI limits and locales. | Backend service suite, RiskControlView unit tests and frontend typecheck. |
| ab107408a | Retain in 8e4d75c17. Redact full original content before truncation and preserve the 12000-rune moderation excerpt and 960-rune cyber policy error caps. | Backend moderation redaction, UTF-8, oversize and retention tests, frontend tests. |
| f4edfc670 | Historical company-v0.2.28-rc.2 release ledger remains on the immutable prior tag. Replaced by this release ledger. | Git diff check. |
| 9c6796c10 | Historical company-v0.2.28-rc.2 test evidence remains on the immutable prior tag. Replaced by fresh six-suite evidence for the frozen v0.2.29 candidate. | Build verifies tested commit and record hashes. |
| 3dcca86db | Retain in 14d6566a8. Keep per-attempt and per-second provider traffic metering with bounded async PostgreSQL persistence in company_traffic.events across HTTP and WebSocket upstreams. | Backend providertraffic, handler, service and repository tests. |
| 983004ab4 | Retain in 5fa73c8ee. Keep all upstream admission middleware chains ahead of the common traffic metering hook in gateway route registration. | Backend server routes and providertraffic tests. |
| 257ae846d | Retain in eb97f32ae. Keep per-turn and actual-retry WebSocket frame byte attribution across ingress, forwarder v2 and passthrough adapters. | Backend providertraffic WS turn tests, handler and service suites. |
| 803ae36e9 | Retain in 7669bef11. Keep unused import cleanup in company_ws_traffic.go. | Backend service compilation and tests. |

## Migration

Diffing backend/migrations and backend/internal/repository/migrations_runner.go between v0.2.28 and v0.2.29 shows zero new or modified migration files. The Go toolchain bumps to 1.27.5 (GO-2026-7052) and adds GPT-6.3 Astra support, API key billing tier options, cooldown model aliases, and per-window auto-reset scheduling without schema changes.

Production migration count remains 306 before and after deployment. The company_traffic.events schema initialization (CREATE SCHEMA IF NOT EXISTS / CREATE TABLE IF NOT EXISTS) is unchanged since company-v0.2.28-rc.3. Standard application-only rollback to sub2api-company:0.2.28-rc.4 (sha256:2a4ef3945f3c3f273c9df1522e376dc762d2a42a5e0ba7a13fcd587fb57f44b6) remains fully compatible without database restore.

## Verification

Run all six required candidate test suites against the frozen commit before creating the test evidence commit and annotated tag: backend_service (including providertraffic, handler and server routes), migration_repository, real-database integration_migrations, frontend_tests, frontend_typecheck and git_diff_check.

Build the isolated image sub2api-company:0.2.29-rc.1 on 172.16.111.192, take a verified pre-upgrade backup, recreate only the application container without restarting PostgreSQL or Redis, and run independent post-deploy verification checking the running image digest, /health endpoint, database read, 306 migrations, unchanged PostgreSQL and Redis container IDs and start timestamps, and clean application logs.
