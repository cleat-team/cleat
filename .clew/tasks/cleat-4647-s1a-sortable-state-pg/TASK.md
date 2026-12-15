cleat#4647 S1a: sortable state keys declaration plumbing and PostgreSQL projection

## Why this task exists

Slice S1a of `docs/design/order-by-state-key.md` §6 — the first implementation slice of #4647 (order_by=state.<key>). S1a ships the shared declaration plumbing and the PostgreSQL projection and seal work; until S1b and S1c ship, the MySQL and SQL Server stores refuse a stated sortable-key set with 400 `ErrSortableStateKeysUnsupported`. `order_by=state.<key>` stays a 400 until S3.

## For this task (design §5.1, §5.4, §6 S1a; design note written 2026-12-15)

Implement only S1a as the design's S1a row specifies:

1. Shared declaration plumbing: deploy field, reply echo, `CreateDefRequest` OpenAPI field, validation, immutability including the PostgreSQL `workflow_defs` declaration trigger (§5.1), store migration gate, `cleatctl --sortable-state-key` and its skip rule, the writers-table re-census (§5.1) and the multi-line `def_version` scan (§1 item 10), and the MySQL/SQL Server stores' 400 refusal for a stated set.
2. PostgreSQL migration: `workflow_state_sort` side table with RLS and policy, the definer projection trigger pair with the `'{}'` guard, the marker-table trigger with `lock_timeout`, the REVOKEs and SELECT grants (§5.4); READ COMMITTED pinned on every census transaction, with the dynamic and static pin tests; the declaring-deploy isolation refusal and startup WARN; `40P01` retry on census writers; PostgreSQL cleanup and lifecycle lists; reference docs including the `worker-config.md` passage; fragments.
3. Tests: families 1, 2, 3, 5 (PG), 6 (PG), 7, 8, 9, 10 (PG), 12, 13 (PG), 15 (PG) of design §6, each with the named known-positive shown red for the stated reason. The MySQL and SQL Server refusal KP: remove the refusal and the MySQL store errors on the missing column, not 400.

Files: as design §6 S1a names for `engine/`, `migrations/postgres/`, `cmd/cleat-worker/`, `cmd/cleatctl/`, `docs/reference/`, `scripts/skip-ledger.d/` and `changelog.d/4647-s1a-*.md`. Not: MySQL/SQL Server migrations (S1b, S1c), listing parse/cursor/sharding (S3), sealed single-store window (S4), editing `docs/design/order-by-state-key.md`, or implementing `order_by=state.<key>`.

## Acceptance

- `Refs #4647` on its own line; READY PR; affected suites (including per-dialect tests run with only that DSN and their skips read) and tree-scanning guards green; skip-ledger fragments for any skips; each new assertion has its red-before; unrun mutations listed UNMEASURED with reason.
- PR body: family matrix with KPs, dialect refusal behaviour, migration/privilege summary, Deviations (or none), Not done; changelog fragment.
- CONTRACT.md is binding and wins where this file and it disagree.
