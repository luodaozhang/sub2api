# Company release company-v0.2.29-rc.2

Production incremental release from company-v0.2.29-rc.1 on official v0.2.29 requested on 2026-12-16.

## Source

Official v0.2.29 resolves to b0d97176144fddc6e860a011bb43e10397650165. The currently running production company tag company-v0.2.29-rc.1 resolves to 072e6dc9e240f053c02a5169f62b6a8f3c68fcbc on branch codex/upgrade-v0.2.29-company. Its merge base with official v0.2.29 is b0d97176144fddc6e860a011bb43e10397650165.

## Company patch dispositions

All functional company patches from company-v0.2.29-rc.1 remain untouched on codex/upgrade-v0.2.29-company. This release adds one squashed company feature commit merged from PR #1 (feat/codex-strict-session-routing) implementing toggleable strict Codex session routing at both global and per-group scope, isolated behind minimal hooks in upstream files to simplify future upstream merges.

| Previous commit | Disposition and target evidence | Tests |
| --- | --- | --- |
| 7046031ca | Retained unchanged from company-v0.2.29-rc.1. Moderation excerpt limit 12000 runes and nonhit retention cap 7 days (default 3 days). | Backend service and frontend suites. |
| 8e4d75c17 | Retained unchanged from company-v0.2.29-rc.1. Redact full content before truncation with 12000-rune excerpt and 960-rune cyber policy caps. | Backend moderation and frontend suites. |
| 14d6566a8 | Retained unchanged from company-v0.2.29-rc.1. Provider traffic metering with async PostgreSQL persistence in company_traffic.events. | Backend providertraffic, handler and service suites. |
| 5fa73c8ee | Retained unchanged from company-v0.2.29-rc.1. Upstream admission middleware preserved ahead of common traffic hook. | Backend server routes and providertraffic tests. |
| eb97f32ae | Retained unchanged from company-v0.2.29-rc.1. Per-turn and actual-retry WebSocket frame byte attribution. | Backend providertraffic WS, handler and service suites. |
| 7669bef11 | Retained unchanged from company-v0.2.29-rc.1. Unused import cleanup in company_ws_traffic.go. | Backend service compilation and tests. |
| 660a66143 | New in company-v0.2.29-rc.2 (PR #1). Add default-off global (openai_codex_strict_session_routing_enabled) and per-OpenAI-group (codex_strict_session_routing_enabled) strict Codex session routing backed by additive schema company_codex (session_routes and group_policies), atomic Turn-1 CAS binding, hard-pinned scheduling across HTTP and WebSocket /v1/responses, unbound legacy continuation rejection (409), cross-key and cross-installation guards (409), and subagent parent thread inheritance. | Backend codexsessionroute, service, handler, handler/admin, server API contracts, frontend Vitest/typecheck/lint/i18n, and live local PostgreSQL/Redis/Chromium 12-scenario UAT. |

## Migration

Diffing backend/migrations and backend/internal/repository/migrations_runner.go between v0.2.29 and company-v0.2.29-rc.2 shows zero new or modified upstream migration files.

Production migration count remains 306 before and after deployment. Company-owned additive schema company_codex (tables company_codex.session_routes and company_codex.group_policies) is initialized idempotently at startup via CREATE SCHEMA IF NOT EXISTS and CREATE TABLE IF NOT EXISTS under a 3-second lock_timeout without modifying any upstream table or migration history. Standard application-only rollback to sub2api-company:0.2.29-rc.1 (sha256:795b3b6ad2c16dbc39252e12c5aa7cb3f4e0a16e8e73e30d91a73a0a518e1a87) remains fully compatible without database restore.

## Verification

Run all six required candidate test suites via sub2api_ops.py test against the frozen commit before creating the test evidence commit and annotated tag company-v0.2.29-rc.2, covering backend_service (including providertraffic, handler and server routes), migration_repository, real-database integration_migrations, frontend_tests, frontend_typecheck and git_diff_check.

Build the isolated image sub2api-company:0.2.29-rc.2 on 172.16.111.192, take a verified pre-upgrade backup, recreate only the application container without restarting PostgreSQL or Redis, and run independent post-deploy verification checking the running image digest, /health endpoint, database read, 306 migrations, unchanged PostgreSQL and Redis container IDs and start timestamps, company_codex schema bootstrap, and clean application logs.
