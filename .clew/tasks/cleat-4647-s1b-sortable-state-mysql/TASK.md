cleat#4647 S1b: sortable state keys — MySQL migration, projection and declaration trigger

## Why this task exists

Slice S1b of `docs/design/order-by-state-key.md` §6. S1a (shared declaration plumbing and PostgreSQL; PR #5074) is merged; MySQL and SQL Server still refuse a stated `sortable_state_keys` with 400 `ErrSortableStateKeysUnsupported`. S1b adds the MySQL migration, projection trigger and declaration trigger, and replaces the refusal with the store gate and column-naming upsert. S1c (SQL Server) runs separately; S3 (listing) depends on both.

## For this task (design §5.1, §5.4, §6 S1b)

Implement the design's S1b row exactly: MySQL migration adding the column, side table `workflow_state_sort`, `AFTER INSERT`/`AFTER UPDATE` triggers with the `OLD`-based reconcile and `FOR SHARE` probes; the store's gate and column-naming upsert replacing the 400 refusal; the `workflow_defs` `BEFORE UPDATE` declaration trigger; retry wrapping; MySQL cleanup lists; reference docs where the design names S1b; fragments. Acceptance families: 1-3, 5, 6, 10, 11, 12 (MySQL immutability and atomicity), 13, 14, 15 of design §6, each with its named known-positive red for the stated reason.

Files: per design §6 S1b — `migrations/mysql/`, `engine/` MySQL store/projection files and tests, shared cleanup-list line, `docs/reference/` if the design names it, `scripts/skip-ledger.d/` fragments for any skips, `changelog.d/4647-s1b-*.md`. Not: PostgreSQL migration (S1a done), SQL Server migration (S1c), S3 listing/cursor/sharding, S4 sealed window, `docs/design/order-by-state-key.md`.

## Acceptance

- `Refs #4647` on its own line; READY PR; per-dialect tests run with only the MySQL DSN, skips read, skip-ledger fragment added for each skipping test; tree-scanning guards and `git diff --check` green; each new assertion has its red-before; unrun mutations listed UNMEASURED with reason.
- PR body: family/KP matrix, migration/privilege summary, Deviations (or none), Not done; changelog fragment.
- CONTRACT.md is binding and wins where this file and it disagree.
