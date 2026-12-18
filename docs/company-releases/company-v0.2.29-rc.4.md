# Company release company-v0.2.29-rc.4

Production incremental release from company-v0.2.29-rc.3 on official v0.2.29 requested on 2026-12-18.

## Source

Official v0.2.29 resolves to b0d97176144fddc6e860a011bb43e10397650165. The currently running production company tag company-v0.2.29-rc.3 resolves to e76565244b93bb8078bdde62b84dcbeaa4a185d3 on branch codex/upgrade-v0.2.29-company. Its merge base with official v0.2.29 is b0d97176144fddc6e860a011bb43e10397650165.

## Company patch dispositions

All functional company patches from company-v0.2.29-rc.3 remain untouched on codex/upgrade-v0.2.29-company. This release adds one squashed company commit merged from PR #3 (feat/codex-strict-branch-sidechat-inherit) enabling Codex Branch chat and Side chat forked from an authorized bound conversation to inherit the exact same pinned upstream account via forked_from_thread_id lineage resolution. Zero upstream files are modified.

| Previous commit | Disposition and target evidence | Tests |
| --- | --- | --- |
| 7046031ca | Retained unchanged from company-v0.2.29-rc.3. Moderation excerpt limit 12000 runes and nonhit retention cap 7 days (default 3 days). | Backend service and frontend suites. |
| 8e4d75c17 | Retained unchanged from company-v0.2.29-rc.3. Redact full content before truncation with 12000-rune excerpt and 960-rune cyber policy caps. | Backend moderation and frontend suites. |
| 14d6566a8 | Retained unchanged from company-v0.2.29-rc.3. Provider traffic metering with async PostgreSQL persistence in company_traffic.events. | Backend providertraffic, handler and service suites. |
| 5fa73c8ee | Retained unchanged from company-v0.2.29-rc.3. Upstream admission middleware preserved ahead of common traffic hook. | Backend server routes and providertraffic tests. |
| eb97f32ae | Retained unchanged from company-v0.2.29-rc.3. Per-turn and actual-retry WebSocket frame byte attribution. | Backend providertraffic WS, handler and service suites. |
| 7669bef11 | Retained unchanged from company-v0.2.29-rc.3. Unused import cleanup in company_ws_traffic.go. | Backend service compilation and tests. |
| 660a66143 | Retained unchanged from company-v0.2.29-rc.3 (PR #1). Global and per-group toggleable strict Codex session routing backed by additive schema company_codex. | Backend codexsessionroute, service, handler, handler/admin and frontend suites. |
| 75968c6e9 | Retained unchanged from company-v0.2.29-rc.3 (PR #2). HTTP 400 non-retryable strict rejects and non-Responses endpoint guard (/v1/chat/completions and /v1/messages). | Backend handler race tests and frontend i18n checks. |
| 037ef912e | New in company-v0.2.29-rc.4 (PR #3). Parse forked_from_thread_id (HTTP header and body/WS client_metadata) and resolve plus owner-validate ParentSessionHash ahead of unbound continuation checks in prepareCodexStrictSession so Branch chat, Side chat, and chained branches from an authorized bound parent inherit the exact same pinned upstream account and persist a 7-day child route, while unbound legacy forks and cross-key or cross-installation forks still fail fast with HTTP 400. | Backend service, handler, and codexsessionroute race tests plus full six-suite candidate test run. |

## Migration

Diffing backend/migrations and backend/internal/repository/migrations_runner.go between v0.2.29 and company-v0.2.29-rc.4 shows zero new or modified upstream migration files.

Production migration count remains 306 before and after deployment. Company-owned additive schema company_codex (tables company_codex.session_routes and company_codex.group_policies) is unchanged from company-v0.2.29-rc.3 and initialized idempotently at startup. Standard application-only rollback to sub2api-company:0.2.29-rc.3 (sha256:174aac001dc8763b946f6418ecf4426cea194e77b990b75ddfaf67228e663bf1) remains fully compatible without database restore.

## Verification

Run all six required candidate test suites via sub2api_ops.py test against the frozen commit before creating the test evidence commit and annotated tag company-v0.2.29-rc.4, covering backend_service (including providertraffic, handler and server routes), migration_repository, real-database integration_migrations, frontend_tests, frontend_typecheck and git_diff_check.

Build the isolated image sub2api-company:0.2.29-rc.4 on 172.16.111.192, take a verified pre-upgrade backup (preserving existing GATEWAY_OPENAI_HTTP2_ENABLED=false in docker-compose.yml), recreate only the application container without restarting PostgreSQL or Redis, and run independent post-deploy verification checking the running image digest, /health endpoint, database read, 306 migrations, unchanged PostgreSQL and Redis container IDs and start timestamps, GATEWAY_OPENAI_HTTP2_ENABLED=false HTTP/1.1 protocol continuity, preserved company_codex routes and policies, and clean application logs.
