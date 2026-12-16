# Company release company-v0.2.29-rc.3

Production incremental release from company-v0.2.29-rc.2 on official v0.2.29 requested on 2026-12-16.

## Source

Official v0.2.29 resolves to b0d97176144fddc6e860a011bb43e10397650165. The currently running production company tag company-v0.2.29-rc.2 resolves to 92655945db47a1a3a6cb5526bc425ed131bddd95 on branch codex/upgrade-v0.2.29-company. Its merge base with official v0.2.29 is b0d97176144fddc6e860a011bb43e10397650165.

## Company patch dispositions

All functional company patches from company-v0.2.29-rc.2 remain untouched on codex/upgrade-v0.2.29-company. This release adds one squashed company commit merged from PR #2 (feat/codex-strict-no-retry-and-endpoint-guard) switching deterministic Codex strict-session rejections to HTTP 400 (eliminating Codex CLI/Desktop 5x Reconnecting retries) and rejecting non-Responses endpoints (/v1/chat/completions and /v1/messages) with HTTP 400 when strict Codex session routing is active on an OpenAI group.

| Previous commit | Disposition and target evidence | Tests |
| --- | --- | --- |
| 7046031ca | Retained unchanged from company-v0.2.29-rc.2. Moderation excerpt limit 12000 runes and nonhit retention cap 7 days (default 3 days). | Backend service and frontend suites. |
| 8e4d75c17 | Retained unchanged from company-v0.2.29-rc.2. Redact full content before truncation with 12000-rune excerpt and 960-rune cyber policy caps. | Backend moderation and frontend suites. |
| 14d6566a8 | Retained unchanged from company-v0.2.29-rc.2. Provider traffic metering with async PostgreSQL persistence in company_traffic.events. | Backend providertraffic, handler and service suites. |
| 5fa73c8ee | Retained unchanged from company-v0.2.29-rc.2. Upstream admission middleware preserved ahead of common traffic hook. | Backend server routes and providertraffic tests. |
| eb97f32ae | Retained unchanged from company-v0.2.29-rc.2. Per-turn and actual-retry WebSocket frame byte attribution. | Backend providertraffic WS, handler and service suites. |
| 7669bef11 | Retained unchanged from company-v0.2.29-rc.2. Unused import cleanup in company_ws_traffic.go. | Backend service compilation and tests. |
| 660a66143 | Retained unchanged from company-v0.2.29-rc.2 (PR #1). Global and per-group toggleable strict Codex session routing backed by additive schema company_codex. | Backend codexsessionroute, service, handler, handler/admin and frontend suites. |
| 75968c6e9 | New in company-v0.2.29-rc.3 (PR #2). Return HTTP 400 (both HTTP and WebSocket error.status) for deterministic Codex strict session rejections so openai/codex stops on attempt 1 without 5x Reconnecting backoff, and block /v1/chat/completions and /v1/messages with HTTP 400 (codex_strict_endpoint_unsupported) when strict Codex session routing is active on an OpenAI group. Only 3 lines added each to openai_chat_completions.go and openai_gateway_handler.go with zero extra imports. | Backend handler race tests, API contract tests, frontend i18n and full six-suite candidate test run. |

## Migration

Diffing backend/migrations and backend/internal/repository/migrations_runner.go between v0.2.29 and company-v0.2.29-rc.3 shows zero new or modified upstream migration files.

Production migration count remains 306 before and after deployment. Company-owned additive schema company_codex (tables company_codex.session_routes and company_codex.group_policies) is unchanged from company-v0.2.29-rc.2 and initialized idempotently at startup. Standard application-only rollback to sub2api-company:0.2.29-rc.2 (sha256:4c0fcfedb3b91f93967db0ef222f2f671a7e52d215b6746a2f1e9d4e90008647) remains fully compatible without database restore.

## Verification

Run all six required candidate test suites via sub2api_ops.py test against the frozen commit before creating the test evidence commit and annotated tag company-v0.2.29-rc.3, covering backend_service (including providertraffic, handler and server routes), migration_repository, real-database integration_migrations, frontend_tests, frontend_typecheck and git_diff_check.

Build the isolated image sub2api-company:0.2.29-rc.3 on 172.16.111.192, take a verified pre-upgrade backup (preserving existing GATEWAY_OPENAI_HTTP2_ENABLED=false in docker-compose.yml), recreate only the application container without restarting PostgreSQL or Redis, and run independent post-deploy verification checking the running image digest, /health endpoint, database read, 306 migrations, unchanged PostgreSQL and Redis container IDs and start timestamps, GATEWAY_OPENAI_HTTP2_ENABLED=false HTTP/1.1 protocol continuity, and clean application logs.
