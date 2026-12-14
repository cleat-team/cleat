cleat#4647: design ordering a listing by a published state key (`order_by=state.<key>`)

**Scope, first line: one design note, `docs/design/order-by-state-key.md`. No code.**

## Why this task exists

#4541 part (b) shipped `order_by=created_at` only; ordering by a state key was deferred because it scans, and SQL Server and MySQL answer slowly or wrongly for long values. The issue is a design question, and carries the 2026-11-30 measurements (one tenant, 250,000 runs, three keys, one session; PostgreSQL 16.14 native, MySQL 8.4 native, SQL Server 2022 under amd64 emulation; median of 7): sort by a state key costs 45.9 ms on PostgreSQL, 583 ms on MySQL, 338 ms on SQL Server unfiltered, and 73.8 / 1,718 / 1,452 ms with ~4 KB of state per run; keyset pagination costs the same as the first page. Two correctness findings bound any JSON-extraction design: SQL Server `JSON_VALUE` returns NULL above 4,000 characters, and MySQL `max_sort_length` is 1,024 bytes so values sharing a 1,100-byte prefix tie by input order.

## For this task

Read the issue body (`gh issue view 4647 --repo cleat-team/cleat`) and the current listing/query-state code (cite `file:line`), then design:

1. **The contract of `order_by=state.<key>`**: asc/desc, nulls last, tiebreak on run id, the keyset `cursor`, and what a cursor means when a run's sort key changes between pages (a run seen twice or missed, which `created_at` does not do). State the guarantee the API can make.
2. **The options for an indexable sort**, priced against the issue's measured table: a per-dialect generated/computed column with a btree; an operator-added expression index; per-definition declared sort keys with typed side storage. Include what each costs in migration, write path, backfill, typing and length limits.
3. **Answer the four questions the issue leaves to the design**: what happens on a database or key with no index (a 400, a scan, or a bounded window); whether a sort and a filter on the same key share the structure; how a changed sort key behaves under a keyset cursor; and what happens on a deployment that seals payloads (the column is ciphertext, so only the worker's window can sort).
4. **A recommendation** — one option, with the dialect differences and the SQL Server 4,000-character / MySQL 1,024-byte findings carried into its limits — and a slice table with dependencies and rough sizes. Do not re-run the measurements unless you need one number the issue does not give; if you do, use your own containers and clean them up; otherwise label the issue's numbers READ (measured 2026-11-30).
5. Do not implement.

## Acceptance

- Every "today" statement cites `file:line`; the issue's timings are quoted with their source and not presented as this task's measurement.
- The recommendation states what an unindexed key does, per dialect.
- The slice table has no slice that is "and then finish".
- Docs only: `no-changelog: docs only`. `Refs #4647`, `Refs #4541`.

CONTRACT.md is binding and wins where this file and it disagree.
