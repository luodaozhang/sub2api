# Company release company-v0.2.29-rc.5

Production incremental release from company-v0.2.29-rc.4 on official v0.2.29 requested on 2026-12-21.

## Source

Official v0.2.29 resolves to b0d97176144fddc6e860a011bb43e10397650165. The currently running production company tag company-v0.2.29-rc.4 resolves to 9a80621b60676c1f1a10415c95e2f98f46d3d6bc on branch codex/upgrade-v0.2.29-company. Its merge base with official v0.2.29 is b0d97176144fddc6e860a011bb43e10397650165.

## Company patch dispositions

All functional company patches from company-v0.2.29-rc.4 remain untouched on codex/upgrade-v0.2.29-company. This release adds one squashed company commit merged from PR #4 (feat/codex-degrade-probe) implementing native OpenAI Codex degradation detection inside Sub2API active connectivity tests, scheduled background tests, passive HTTP /responses traffic capture, Ops error logging, and Ops alert event plus email notification lifecycle. Zero database migrations are added or modified.

| Previous commit | Disposition and target evidence | Tests |
| --- | --- | --- |
| 7046031ca | Retained unchanged from company-v0.2.29-rc.4. Moderation excerpt limit 12000 runes and nonhit retention cap 7 days (default 3 days). | Backend service and frontend suites. |
| 8e4d75c17 | Retained unchanged from company-v0.2.29-rc.4. Redact full content before truncation with 12000-rune excerpt and 960-rune cyber policy caps. | Backend moderation and frontend suites. |
| 14d6566a8 | Retained unchanged from company-v0.2.29-rc.4. Provider traffic metering with async PostgreSQL persistence in company_traffic.events. | Backend providertraffic, handler and service suites. |
| 5fa73c8ee | Retained unchanged from company-v0.2.29-rc.4. Upstream admission middleware preserved ahead of common traffic hook. | Backend server routes and providertraffic tests. |
| eb97f32ae | Retained unchanged from company-v0.2.29-rc.4. Per-turn and actual-retry WebSocket frame byte attribution. | Backend providertraffic WS, handler and service suites. |
| 7669bef11 | Retained unchanged from company-v0.2.29-rc.4. Unused import cleanup in company_ws_traffic.go. | Backend service compilation and tests. |
| 660a66143 | Retained unchanged from company-v0.2.29-rc.4 (PR #1). Global and per-group toggleable strict Codex session routing backed by additive schema company_codex. | Backend codexsessionroute, service, handler, handler/admin and frontend suites. |
| 75968c6e9 | Retained unchanged from company-v0.2.29-rc.4 (PR #2). HTTP 400 non-retryable strict rejects and non-Responses endpoint guard (/v1/chat/completions and /v1/messages). | Backend handler race tests and frontend i18n checks. |
| 037ef912e | Retained unchanged from company-v0.2.29-rc.4 (PR #3). Branch chat and Side chat pinned account inheritance via forked_from_thread_id lineage resolution. | Backend service, handler, and codexsessionroute race tests. |
| f576890d6 | New in company-v0.2.29-rc.5 (PR #4). Native Codex degradation probe mode (`mode = "degrade"`), flagship scheduled test detection, passive HTTP /responses header capture (including passthrough and WS-to-HTTP bridge while excluding WS 101 handshakes, /responses/compact, and compaction turns), scheduler-neutral `accounts.extra` telemetry, `ops_error_logs` recording (`error_type = 'codex_degraded'`, exempted alongside `cyber_policy`), `P0` `ops_alert_events` firing and auto-resolution with DB cold-start hydration, transition/recovery Ops email alerting, and Admin UI badges/verdict cards. | Backend service and repository race tests, frontend i18n, Vitest, vue-tsc, eslint, Vite build, independent two-pass audit, and full six-suite candidate test run. |

## Migration

Diffing backend/migrations and backend/internal/repository/migrations_runner.go between v0.2.29 and company-v0.2.29-rc.5 shows zero new or modified upstream migration files.

Production migration count remains 306 before and after deployment. Company-owned additive schemas (`company_traffic` and `company_codex`) remain unchanged from company-v0.2.29-rc.4. Codex degradation state uses existing JSONB `accounts.extra` keys (`codex_degrade_*`, `codex_safety_buffering_*`) plus existing `ops_error_logs` and `ops_alert_events` tables. Standard application-only rollback to sub2api-company:0.2.29-rc.4 (sha256:9c6c91670cb1a238243a767366084eabbe55b8a7f8446aa5b691bb47534ad6a4) remains fully compatible without database restore.

## Verification

Run all six required candidate test suites via sub2api_ops.py test against the frozen commit before creating the test evidence commit and annotated tag company-v0.2.29-rc.5, covering backend_service (including providertraffic, handler and server routes), migration_repository, real-database integration_migrations, frontend_tests, frontend_typecheck and git_diff_check.

Build the isolated image sub2api-company:0.2.29-rc.5 on 172.16.111.192, take a verified pre-upgrade backup (preserving existing GATEWAY_OPENAI_HTTP2_ENABLED=false in docker-compose.yml), recreate only the application container without restarting PostgreSQL or Redis, and run independent post-deploy verification checking the running image digest, /health endpoint, database read, 306 migrations, unchanged PostgreSQL and Redis container IDs and start timestamps, GATEWAY_OPENAI_HTTP2_ENABLED=false HTTP/1.1 protocol continuity, preserved company_codex routes and policies, and live degradation probe plus Ops error/alert verification.
