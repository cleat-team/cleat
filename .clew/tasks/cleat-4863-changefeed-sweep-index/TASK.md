cleat#4863: measure the change-feed sweep's step-2 scan before adding an index

**Scope, first line: one measurement on a stated feed size, and a migration only if the plan shows the scan hurts.**

## Why this task exists

Split out of cleat#4796, whose correctness half shipped (#4804, `880f11c1`: step 2 now orders `(xid::text)::xid8 DESC, seq DESC`). What is left is cost, not correctness. The statement (`engine/store_change_feed_sweep.go`, step 2, "find P"):

```sql
WHERE tenant_id = $1 AND changed_at < $2
ORDER BY (xid::text)::xid8 DESC, seq DESC
LIMIT 1
```

No existing index serves it: PK `(xid, seq)` has no `tenant_id`/`changed_at`; `idx_workflow_changes_poll (tenant_id, def_name, xid, seq)` has no `def_name` here; and the `(xid::text)::xid8` cast may keep the planner off a plain index-order scan whichever index exists.

## For this task

1. Use the harness that already exists — `the_change_feed_sweeps_scan_cost_measure_test.go`, the measurement behind #4795's "Not done" — on PostgreSQL. State the feed size you measured at (row count, one tenant), and report the **plan** and the **scan's row count** (EXPLAIN ANALYZE), verbatim, in the PR body.
2. If the plan is already bounded by `LIMIT 1` and the scan is small at a realistic size, **say so and close #4863 as measured-and-fine** — no migration. That is a complete outcome, not a failure.
3. Only if the measurement shows the plan hurts: add **one** migration with the next free number for its dialect's own sequence, the usual per-dialect skip-ledger line, and a test that pins its use or non-use. If the migration is larger than this task's budget, report the measurement plus the exact DDL you would add, and file the migration as a follow-up naming one filer.
4. Measure SQL Server and MySQL too only if the same statement runs there (check `engine/store_change_feed_sweep.go`'s dialect arms); if it does, report their plans at the same size, but a PostgreSQL result alone decides the migration question.

## Not for this task

- The sweep's ordering semantics (#4804 settled them), the retention sweep, and the read path.
- Any change to `idx_workflow_changes_poll` or the PK.

## Acceptance

- The measurement is reproducible from the PR body alone: harness name, feed size, command, plan output.
- `Refs #4863` on its own line. No `Closes` unless the outcome is measured-and-fine, in which case `Closes #4863`.
- `no-changelog: an index, only if the measurement warrants one` — or a changelog.d fragment if a migration lands.
- Deviations (or "none") and Not done in the body.

CONTRACT.md is binding and wins where this file and it disagree.
