# Company release company-v0.2.28-rc.2

Production upgrade and zstd activation approved on 2026-12-07.

## Source

Official v0.2.28 resolves to aa5d53fe81509314f371d53e3b3aa6495ac88b00. The previous company tag resolves to 27287a94502a4201daa075d04393eab4da07a61e. Its merge base is official v0.2.26 at 9494105c7e350937a61bd78b3f913a5a10867f58, the newest upstream release in its ancestry.

The verified production BUILD_RECORD identifies image sha256:a5274f8d72b5756d5d20d466923759d42886d341f07191307df0bc878a68d601. The locally reproduced archive and Dockerfile hashes are d16225b63a72e381e35cb2d71d0dd1d363888c4f16b2feb82b405685345f3d34 and 5d9077b33ccb7e89133aa13d596727ac20f64d6212cd7900bd22595c8f48aa72 respectively.

## Company patch dispositions

| Previous commit | Disposition and target evidence | Tests |
| --- | --- | --- |
| 302ffbfb8 | Retain in 93601d619. Moderation excerpt remains 12000 runes, nonhit retention max remains seven days and default remains three. Target upstream changed moderation internals. The company limits and UI validation apply on top of those changes. | Backend service suite and RiskControlView tests/typecheck. |
| 4f2dec09a | Retain in ab107408a. Redact complete original content before truncation, keep the moderation input at 12000 runes and cyber policy error at 960 runes. Target upstream routing and moderation changes remain. | Backend redaction, UTF-8, oversize and retention contracts, frontend tests. |
| 1d4372efc, 8dcb2311d | Historical release ledger stays in the immutable previous tag. This release uses its own ledger. | Git diff check. |
| 27287a945 | Historical test evidence stays in the immutable previous tag. This release generates new six-suite evidence for the frozen candidate. | The build verifies the tested commit and record hashes. |

## Migration

The only new SQL file is `243_ollama_cloud_channel_monitor_provider.sql`. It expands the existing validated provider allowlists on `channel_monitors` and `channel_monitor_request_templates`. No column, index, or row data changes. ALTER TABLE takes exclusive locks and the CHECK revalidation reads existing rows. Read-only production preflight found zero monitor rows, five template rows, zero Ollama Cloud rows and zero other open transactions.

Validate filename/checksum against the production migration ledger before deployment and both named validated CHECK constraints after deployment. Expect the migration count to grow from 305 to 306. The previous app is compatible with the expanded allowlists as long as no `ollama_cloud` rows are introduced in either table. Check that guard before rollback. Restore the prior application image only through the standard rollback procedure.

## Verification

Run backend service, migration/repository, real database integration, frontend tests, typecheck and git diff check before tagging. Verify the exact image, health, database read, 306 migrations, and unchanged Postgres and Redis containers after rollout.

After acceptance, enable `codex_request_compression` on all OpenAI OAuth accounts without changing scheduling, credentials, mappings, or WS mode. Read back all account flags. Confirm activation for upstream HTTP Responses only. The endpoint matcher excludes `/compact` and WebSocket traffic.
