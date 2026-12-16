cleat#4647 S1c: sortable state keys — SQL Server migration, projection and declaration trigger

## Why this task exists

Slice S1c of `docs/design/order-by-state-key.md` §6. S1a (shared declaration plumbing and PostgreSQL; PR #5074) is merged; SQL Server and MySQL still refuse a stated `sortable_state_keys` with 400 `ErrSortableStateKeysUnsupported`. S1c adds the SQL Server migration, projection trigger and declaration trigger, and replaces the refusal with the store gate and upsert. S1b (MySQL) runs separately; S3 depends on both.

## For this task (design §5.1, §5.4, §6 S1c)

Implement the design's S1c row exactly: SQL Server migration with the column with `ISJSON` check, side table with `nvarchar(64)` keys, `DENY INSERT, UPDATE` to `cleat_app_role`, the set-based trigger (count before type, `DATALENGTH`, the UTF-8 cut as measured; the design's UNMEASURED expression must be measured and settled); the gate and upsert; the `workflow_defs` `AFTER UPDATE` declaration trigger; `mssqlWorkflowChildTables` and cleanup lists; retry wrapping; reference docs the design names for S1c; fragments. Acceptance families 1-6, 7 (SQL Server line), 10, 11, 12, 13, 15 of design §6, each with its named known-positive red for the stated reason.

Files: per design §6 S1c — `migrations/mssql/`, `engine/` SQL Server store/projection files and tests, `mssqlWorkflowChildTables`/cleanup list, `docs/reference/` where named, `scripts/skip-ledger.d/` fragments for any skips, `changelog.d/4647-s1c-*.md`. Not: PostgreSQL migration (S1a done), MySQL migration (S1b), S3 listing/cursor/sharding, S4 sealed window, `docs/design/order-by-state-key.md`.

## Acceptance

- `Refs #4647` on its own line; READY PR; per-dialect tests run with only the SQL Server DSN, skips read, skip-ledger fragment added for each skipping test; tree-scanning guards and `git diff --check` green; each new assertion has its red-before; unrun mutations listed UNMEASURED with reason.
- PR body: family/KP matrix, migration/privilege summary including the measured UTF-8 cut, Deviations (or none), Not done; changelog fragment.
- CONTRACT.md is binding and wins where this file and it disagree.
