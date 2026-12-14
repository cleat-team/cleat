# Contract: cleat#4863 — measure the change-feed step-2 scan, index only if it hurts

The base is current `develop`. The PR targets `develop`.

## Outcome

One of two, both complete:

- **Measured-and-fine**: PR body carries the plan and scan row count at a stated feed size; issue #4863 is closed by the PR (`Closes #4863`); no migration.
- **Measurement shows the plan hurts**: the measurement, plus either one migration (next free number for its dialect's sequence, per-dialect skip-ledger line, a test pinning its use) or — if that exceeds the task's budget — the exact DDL proposed and a follow-up issue naming one filer.

## Files

- `engine/store_change_feed_sweep.go` only if the statement itself must change (it must not change semantics).
- The measurement harness `the_change_feed_sweeps_scan_cost_measure_test.go`, a migration under `migrations/<dialect>/` only under outcome 2, its test, and the skip-ledger file if a test is added per dialect.
- **Not**: the sweep's ordering, the retention sweep, the read path, `idx_workflow_changes_poll`, the PK, or the generated OpenAPI surface.

## Measurement

- PostgreSQL is the deciding measurement. Report: feed size (rows, one tenant), the harness name, the command, `EXPLAIN (ANALYZE, BUFFERS)` output, and the number of rows the scan read to produce one row.
- If the same statement has MySQL and SQL Server arms, report their plans at the same size as observations, not as the deciding result.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache` or any prune; never delete files this task didn't create.
- Never touch the dogfood box, `clew-runner`, or any `ws1-*`/`ws-cleat-*`/`wt*` container. Never read, print or copy a credential.
- A migration is a schema change: it runs in the tier-1 gate on three dialects. If you add one, run it on all three locally before pushing and record the skip-ledger line.

## Review phases

**Review phases read and think; they run nothing and check out nothing.** A reviewer checks the recorded plan against the EXPLAIN output it claims, and that the feed size is stated; anything it could not settle is labelled UNMEASURED.

## Other

- **`Refs #4863`** on its own line (or `Closes #4863` for measured-and-fine, never both). READY, not a draft.
- The body carries: the measurement verbatim; the decision it supports; the DDL if any; red-before if a test is added; Deviations (or "none"); Not done.
- **Time:** 120-minute limit. **Public wording** per CLAUDE.md rule 4. **Commits** end with the trailers, contiguous and last. **Merge is by the agent.**
