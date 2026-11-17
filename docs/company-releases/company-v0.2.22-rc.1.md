# company-v0.2.22-rc.1 release ledger

## Identity and baseline

Requested on 2026-11-17. Fork https://github.com/luodaozhang/sub2api, branch codex/upgrade-v0.2.22-company.
Upstream v0.2.22 code commit b0fa9f3e6eeab1968a53e1289b69daa4bb40ca2b.
Previous company tag company-v0.2.18-rc.2 points to c1e5ca8e71170e7f5ae7d27483a337f40c1a481c. Its merge-base with the target is v0.2.18 at ac1b8f1271be0d674fa6f074403c1410f30a3a81. No later official release is an ancestor of the company tag.
Live image sub2api-company:0.2.18-rc.2, sha256:4fa81925c744d9bd84bdaa5d3d753f834312c3f76c3c2726be5299febea265f5.
Verified old BUILD_RECORD /opt/sub2api-deploy/builds/company-v0.2.18-rc.2-20261027T030801Z/BUILD_RECORD, SHA256 9a4c9a794cb6a760be61387437ba2792a686e4c2dff1935f828cf6eb2b7cb68a, binds source archive, clean tag, tests and image ID.
Production has 297 migrations and 1334958 usage rows at preflight. PostgreSQL ID 0d154990328e3f250c71eb4107047a2e73cc24818dc0fc2445a5a84680e8291a, started 2026-06-16T14:37:05.04573087Z. Redis ID cc5b8eafb56f2e8526af90a350e10b94469a74e40e26cbe828391d1840eefd1f, started 2026-05-15T09:27:38.487405299Z.

## Complete company commit disposition

| Previous commit | Final behavior or artifact | Disposition and target evidence | Contract |
| --- | --- | --- | --- |
| 3d4dd38ca | 12000-rune audit excerpt; non-hit retention maximum 7 days, default 3. | Preserve as 791a11a10. Official v0.2.22 still has 240-rune excerpt and 3-day maximum. Same backend, RiskControlView and locale boundaries. | Backend truncation and retention normalization, frontend input/load/save clamp tests. |
| 6afdde46a | Redaction before truncation, separate 960-rune cyber-policy error limit. | Preserve as 763e2f967. Company files apply without conflict; no upstream change to these paths except locale additions. | Backend secret redaction, Unicode rune and async log persistence tests. |
| 5c2852b59 | Previous release ledger. | Retain in immutable old tag; replace with this ledger. | Source provenance and final diff inspection. |
| c1e5ca8e7 | Previous six-suite test evidence. | Retain in immutable old tag; regenerate against new candidate. | Strict eight-line tests evidence. |

The user authorized an upgrade with current company behavior retained. Only these six code/test files and the two release evidence files differ from the target official code. Account model mappings are a separate management-API change. Existing moderation input remains 12000 runes; stored non-hit retention remains unchanged.

## Ordered migration review

All 297 prior SQL files are unchanged. Seven additions produce 304 migrations. No new migration deletes or rewrites existing usage rows.

| Migration | Effect and locking | Compatibility and acceptance |
| --- | --- | --- |
| 247_scoped_admin_api_keys.sql | New table with primary key and users FK; stores irreversible key hashes and revoked/deleted history. | Additive. Verify table, FK and deleted_at column. Rollback guard: no new enabled non-revoked scoped admin keys, or explicitly coordinate revocation before old-app rollback. |
| 248_group_image_count_billing.sql | Add groups.image_count_billing NOT NULL default false. Brief table DDL lock; no backfill. | Old billing remains default. Verify false default and no unexpected enabled groups. New billing requires forward operation or coordinated rollback if enabled. |
| 249_add_usage_logs_api_key_cost_index_notx.sql | Concurrent covering index on usage_logs(api_key_id,created_at) INCLUDE(actual_cost); scans about 1.33 million current rows without blocking ordinary writes. Runs outside transaction by runner suffix. | Old app can use/ignore index. Verify indisvalid and indisready. Failed concurrent index must be diagnosed, never delete blindly. |
| 249_mcp_oauth.sql | New grants, code and credential tables with PKs, FKs, scope/kind CHECKs and four secondary indexes. | Additive. Verify constraints/indexes. Old app cannot manage this new auth lifecycle; require no active grants/credentials before rollback. |
| 250_openai_cache_write_ttl.sql | Add two usage token counters default 0 and four nullable 12h cache prices. Brief DDL locks, constant defaults avoid row rewrite on PostgreSQL 18. | Existing cost remains unchanged with NULL prices. Old code cannot account new cache-specific pricing. Rollback guard: no configured 12h prices and no nonzero new token counters after cutover, otherwise forward repair or explicit accounting reconciliation. |
| 251_group_force_openai_ultrafast.sql | Add groups.force_openai_ultrafast NOT NULL default false. | Existing routing remains default. Verify false default and no enabled groups before rollback. |
| 251_group_usage_rollup_nonblocking_build.sql | Add expired_before default epoch, building_until and build_dirty_from to rollup state; replace four invalidation functions. DDL lock_timeout 5s. Functions reference new additive columns, preserved on rollback. | Existing old-app full rebuild takes stronger state locks and remains serial with new invalidation functions. Verify four functions and new columns, preserved triggers, and run real PostgreSQL/Redis rollup integration tests. Before rollback require no in-progress building_until/build_dirty_from and expired_before epoch, or forward repair/explicit reconciliation. |

Existing Gemini cached-content rollback guards also remain: no active cached resources and no pending mutation intents. Never automatically restore PostgreSQL. Any nonzero feature/lifecycle/accounting guard blocks automatic old-app rollback.

## Verification

Fix the candidate commit, then run six suites: backend service, migrations and repository unit tests, real PostgreSQL/Redis migration and rollup integration tests, all frontend tests, frontend typecheck and git diff --check. Go 1.27.4 comes from target go.mod. Tests execute on a WSL-native source archive with the matching commit recorded. Only the structured .tests.tsv is committed afterward.

Create an immutable annotated company-v0.2.22-rc.1 tag with dereferenced upstream commit, release commit, ledger path and SHA256. Use the standard skill build, complete backup and app-only deployment scripts. Freeze production mappings/moderation config and compare after deployment. Recheck all 304 migration filename/checksum entries, new schema/index/constraint/function effects and rollback guards. Health, DB read, embedded version/commit and exact image must pass. PostgreSQL and Redis container IDs/start times and host routes must remain unchanged. Do not send billable model requests for acceptance.
