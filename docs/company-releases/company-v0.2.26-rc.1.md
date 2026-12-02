# Company release company-v0.2.26-rc.1

Production upgrade requested 2026-12-02. Preserve company moderation behavior and enable gpt-6.2-sol through account administration after deployment. Existing degradation mappings remain unchanged.

## Source and previous baseline

Official v0.2.26: 9494105c7e350937a61bd78b3f913a5a10867f58.
Previous company tag company-v0.2.22-rc.1: e01f474f3fa7cbee52356b996281b02b1b03631f.
Verified merge-base with target: official v0.2.22 b0fa9f3e6eeab1968a53e1289b69daa4bb40ca2b; no later official release is an ancestor. Full upstream and fork histories fetched.
Production BUILD_RECORD d2a02be795697c69f495f9c9c6bd11882920666e617cd4f5b8b7f622cc6cbfb3 matches running image sha256:ed1c43af1d35c9da7d658e3a59a671883459f9429d36bbbf30a3b45200aeef8f, clean tagged source archive a25ea4ece6df285be1e86408b95739845cd76f9306e3c4bd61d0840b7e407de7 and Dockerfile 5d9077b33ccb7e89133aa13d596727ac20f64d6212cd7900bd22595c8f48aa72. Archive and Dockerfile hashes reproduced locally.

## Company commit dispositions

| Previous commit | Final behavior and files | Disposition and target evidence | Contract validation |
| --- | --- | --- | --- |
| 791a11a10 | Moderation excerpt 12000 Unicode runes; nonhit retention maximum 7 days, default 3. Backend service/tests, RiskControlView/tests, zh/en channels labels. | Retain as 302ffbfb8. Official still has excerpt 240 and retention maximum 3. User requested preserving company deployment during upgrade. | Complete backend service and frontend tests/typecheck. |
| 763e2f967 | Redact complete original content before excerpt truncation; moderation input stays 12000; cyber-policy error stays 960. Backend service/tests and frontend tests. | Retain as 4f2dec09a. Official queue and image-source changes stay intact; patch touches separate excerpt/retention boundaries. | Original redaction, UTF-8, oversized input and retention contract tests in complete suites. |
| e42cfaa1d | Historical v0.2.22 release review ledger only. | Historical release preserved in old immutable tag; replace with this version-specific ledger. No runtime behavior. | Final diff inspection. |
| e01f474f3 | Historical v0.2.22 test evidence only. | Preserve old immutable tag; generate new version-specific six-suite evidence after candidate freeze. | Build gate verifies release differs from tested commit only by new evidence file. |

## Database migration review

All previous migration files unchanged between v0.2.22 and v0.2.26. Build and deploy scripts compare every production filename/checksum using candidate runner algorithm and explicit whitelist before recreation. Production has 304 migrations.

Only new migration: 252_channel_pricing_ultrafast_multiplier.sql. Adds nullable NUMERIC(12,6) column ultrafast_multiplier to channel_model_pricing and CHECK (NULL or >0); no default, table rewrite or data backfill. Production table has 4 rows. ALTER requires short exclusive lock; CHECK scans only existing rows. Preflight saw no other active transaction. No network or DB service change.

Existing cards retain NULL and use model default. Existing fast_multiplier and all old fields preserved. Official TestChannelUltrafastPricingMigrationPreservesExistingCards checks existing-card preservation and repeat execution; create/update/replace and invalid multiplier tests run in integration suite.

Rollback to current v0.2.22 company image is schema-compatible with this additive column, provided SELECT count(*) FROM channel_model_pricing WHERE ultrafast_multiplier IS NOT NULL returns 0 and no newly configured ultrafast feature relies on it. No automatic rollback if guard fails; forward fix or separately approved recovery. Never roll back to pre-v0.2.22 based on this ledger. No automatic database restore.

## Verification

Candidate frozen before six suites. Machine-readable results recorded separately in company-v0.2.26-rc.1.tests.tsv only after all actual exit codes are zero: backend_service, migration_repository (including unit-tag migration contracts), integration_migrations with real PostgreSQL/Redis and CI=true, frontend_tests, frontend_typecheck, git_diff_check. Build gate checks commands, summaries, hashes and tested commit.

Post-deploy: validate column numeric precision/scale, validated named CHECK, unchanged old pricing fields and moderation setting hash; assert NULL rollback guard; health/database read, migration_count=305, exact image/source/version, unchanged PostgreSQL/Redis IDs/start times, original service endpoints/routes. Account update must preserve credentials and all existing mappings; admin API and database readback. No billable synthetic request.

