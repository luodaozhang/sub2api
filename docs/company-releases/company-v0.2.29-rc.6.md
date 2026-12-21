# Company release company-v0.2.29-rc.6

Production incremental release from company-v0.2.29-rc.5 on official v0.2.29 requested on 2026-12-21.

## Source

Official v0.2.29 resolves to b0d97176144fddc6e860a011bb43e10397650165. The currently running production company tag company-v0.2.29-rc.5 resolves to c85b91530e821e85e6a8a866c0b0c9b339cfa5c0 on branch codex/upgrade-v0.2.29-company. Its merge base with official v0.2.29 is b0d97176144fddc6e860a011bb43e10397650165.

## Company patch dispositions

All functional company patches from company-v0.2.29-rc.5 remain untouched on codex/upgrade-v0.2.29-company except the Codex degradation subsystem refined in PR #5 (`d5599c63a`), which simplifies Codex degradation detection to badge-only telemetry (`accounts.extra`), enforces symmetric flagship model evaluation, reverts the `ops_repo.go` `codex_degraded` filter exemption, and adds an explicit `test_mode` (`default` / `degrade`) to scheduled tests stored in additive schema `company_codex.scheduled_test_modes`. Zero upstream database migrations are added or modified.

| Previous commit | Disposition and target evidence | Tests |
| --- | --- | --- |
| 7046031ca | Retained unchanged from company-v0.2.29-rc.5. Moderation excerpt limit 12000 runes and nonhit retention cap 7 days (default 3 days). | Backend service and frontend suites. |
| 8e4d75c17 | Retained unchanged from company-v0.2.29-rc.5. Redact full content before truncation with 12000-rune excerpt and 960-rune cyber policy caps. | Backend moderation and frontend suites. |
| 14d6566a8 | Retained unchanged from company-v0.2.29-rc.5. Provider traffic metering with async PostgreSQL persistence in company_traffic.events. | Backend providertraffic, handler and service suites. |
| 5fa73c8ee | Retained unchanged from company-v0.2.29-rc.5. Upstream admission middleware preserved ahead of common traffic hook. | Backend server routes and providertraffic tests. |
| eb97f32ae | Retained unchanged from company-v0.2.29-rc.5. Per-turn and actual-retry WebSocket frame byte attribution. | Backend providertraffic WS, handler and service suites. |
| 7669bef11 | Retained unchanged from company-v0.2.29-rc.5. Unused import cleanup in company_ws_traffic.go. | Backend service compilation and tests. |
| 660a66143 | Retained unchanged from company-v0.2.29-rc.5 (PR #1). Global and per-group toggleable strict Codex session routing backed by additive schema company_codex. | Backend codexsessionroute, service, handler, handler/admin and frontend suites. |
| 75968c6e9 | Retained unchanged from company-v0.2.29-rc.5 (PR #2). HTTP 400 non-retryable strict rejects and non-Responses endpoint guard (/v1/chat/completions and /v1/messages). | Backend handler race tests and frontend i18n checks. |
| 037ef912e | Retained unchanged from company-v0.2.29-rc.5 (PR #3). Branch chat and Side chat pinned account inheritance via forked_from_thread_id lineage resolution. | Backend service, handler, and codexsessionroute race tests. |
| f576890d6 | Refined by PR #5 (`d5599c63a`). Retains native Codex degradation probe, passive HTTP /responses header capture, scheduler-neutral `accounts.extra` badge state, Admin UI badges/verdict card, and `OpsAlertEventsCard.vue` read-only guards for historical `rule_id <= 0` events. | Backend service, repository, handler/admin, and frontend suites. |
| d5599c63a | New in company-v0.2.29-rc.6 (PR #5). Removes Codex degradation `ops_error_logs` inserts, `ops_alert_events` firing/auto-resolve, email notifications, and `ops_repo.go` filter exemption; enforces symmetric flagship-model check in `EvaluateOpenAICodexDegradeHeaders`; adds explicit `test_mode` (`default`/`degrade`) for scheduled tests persisted in additive sidecar table `company_codex.scheduled_test_modes` (FK `ON DELETE CASCADE` to `public.scheduled_test_plans`) with two-statement `FOR UPDATE` row locking and account-eligibility guards; adds `ScheduledTestsPanel.vue` mode selector, form reset, and `plansRequestId` race protection. | Backend service and repository `-race` tests, `go vet`, `go build`, Vitest, i18n completeness, `vue-tsc`, `eslint`, Codex multi-pass review, and full six-suite candidate test run. |

## Migration

Diffing backend/migrations and backend/internal/repository/migrations_runner.go between v0.2.29 and company-v0.2.29-rc.6 shows zero new or modified upstream migration files.

Production migration count remains 306 before and after deployment. Company-owned additive schema `company_codex` adds idempotent sidecar table `company_codex.scheduled_test_modes` referencing `public.scheduled_test_plans(id) ON DELETE CASCADE`, without modifying upstream table DDL. Standard application-only rollback to `sub2api-company:0.2.29-rc.5` (`sha256:a18121ce7ec755b89f3f74f5aa48d239be7e219e887c257385e3752dd75d0ac3`) remains fully compatible without database restore. One legacy `rc.5` firing Codex degradation alert (`ops_alert_events.id = 739`, `rule_id IS NULL`) will be resolved once via targeted update during cutover.

## Verification

Run all six required candidate test suites via sub2api_ops.py test against the frozen commit before creating the test evidence commit and annotated tag company-v0.2.29-rc.6, covering backend_service (including providertraffic, handler and server routes), migration_repository, real-database integration_migrations, frontend_tests, frontend_typecheck and git_diff_check.

Build the isolated image sub2api-company:0.2.29-rc.6 on 172.16.111.192, pair it with the verified pre-upgrade backup (`upgrade-20261221T141018Z`, preserving existing `GATEWAY_OPENAI_HTTP2_ENABLED=false` in `docker-compose.yml`), recreate only the application container without restarting PostgreSQL or Redis, resolve legacy firing alert `#739`, and run independent post-deploy verification checking the running image digest, `/health` endpoint, database read, 306 migrations, unchanged PostgreSQL and Redis container IDs and start timestamps, `GATEWAY_OPENAI_HTTP2_ENABLED=false`, preserved `company_codex` tables, live frontend assets, and zero remaining `rule_id IS NULL` firing alerts.
