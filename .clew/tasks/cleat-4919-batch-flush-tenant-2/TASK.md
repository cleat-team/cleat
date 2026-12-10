cleat#4919 (fix): run both batch flushes in an explicit transaction — the NOT EXISTS clause evaluates the RLS policy before the CTE's set_config

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/adaptive_flush.go`'s `flushAndNotify` and `retryBatchFlush`, adds a test beside them, and adds one `changelog.d/` fragment. It must not change the fence-check path, `engine/flush.go`'s direct path (it is the precedent, read it), the batch-flush design or the enter threshold, `.github/workflows/`, or `go.mod`/`go.sum`. If an open pull request touches `engine/adaptive_flush.go` when you start, stop and say so.**

## Why this task exists

The cause of #4919 was found and reproduced deterministically on 2026-12-10, without a container, by connecting as `cleat_app` (NOBYPASSRLS) on PostgreSQL 17 and running the batch statements inside a rolled-back transaction, one clause at a time:

| shape | result |
|---|---|
| INSERT + `ON CONFLICT DO NOTHING` | passes |
| `DO UPDATE`, SET only | passes |
| `DO UPDATE` + `WHERE event_type IN (...)` | passes |
| **`DO UPDATE` + `WHERE … AND NOT EXISTS (SELECT 1 FROM event_history nx …)`** | **`P0001 cleat.tenant_id is not set`** |

The trigger is the `NOT EXISTS (… event_type = 'update_received')` subquery in the `ON CONFLICT DO UPDATE … WHERE` clause (`engine/adaptive_flush.go:461-490`, and the identical copy in `retryBatchFlush` at `:709-743`). The subquery makes the target table appear as a second scan, and the RLS policy on that scan (`tenant_isolation_events`) is evaluated **before** the `WITH cfg AS (SELECT set_config(...))` CTE takes effect — exactly cleat#1677's finding for the fence-check UPDATE, which #1677 fixed with an explicit transaction; the two batch writes were left on the CTE idiom and only work when no `event_history` subquery is in the plan (and every existing test runs on the RLS-exempt owner connection).

Confirmations: a prior `SELECT set_config('cleat.tenant_id', …, true)` in the same transaction makes the identical full statement succeed as `cleat_app`; a CTE whose `set_config` differs from a prior statement's value is honoured (the policy then rejects the row) — the CTE is not broken, the ordering is.

**It is not new in 0.7.1:** v0.7.0's `adaptive_flush.go` carries the same clause (`git show v0.7.0:engine/adaptive_flush.go`, lines 489/739). It is latent on every release until a workload exceeds the 500 steps/s batch threshold. The fix is a defect fix on develop and a **cherry-pick candidate for `release/v0.7.1`** (0.7.0 precedent `d79d1389`); whether the RC is re-cut is the owner's decision — the PR body states it, the task does not decide.

**READ at your head, and quote what you find:** `engine/adaptive_flush.go`'s `flushAndNotify` (`:461-490`) and `retryBatchFlush` (`:709-743`), including the `WITH cfg` CTE; the fence-check path and `engine/flush.go:443` (the direct flush's explicit transaction, and `setRLSOnFlushTx`); `testutil.OpenPostgresRLSTestDB`; the existing `the_batch_fence_check_carries_its_tenant_test.go` (which covers only `partitionFencedBatch`) and #2364's test that calls `retryBatchFlush` directly.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #4919` on a line of its own (the reproduction in the issue and this fix close it; do not write "Closes nothing.").**

1. **The failing-first test, before the fix.** Use `testutil.OpenPostgresRLSTestDB` — **never `TestDB`**, a superuser cannot see this: construct an `AdaptiveFlusher{db: appDB, tenantID: <real uuid>}`, force batch mode, and call `flushAndNotify` directly with a batch entry whose statement carries the `update_received` `NOT EXISTS` clause; assert the row lands. **It must be red on unfixed develop for the tenant error**, with the output shown. A trimmed statement (without the `NOT EXISTS`) passes either way and is not the test. Add a sibling for `retryBatchFlush` (precedent: #2364's direct-call test).
2. **The fix, both functions**: drop the `WITH cfg` CTE and run the same INSERT inside an explicit transaction — `tx := af.db.BeginTx(ctx, nil)`, `defer tx.Rollback()`, `setRLSOnFlushTx(ctx, tx, af.tenantID)`, `tx.ExecContext(ctx, <the insert without cfg>)`, `tx.Commit()` — exactly what the fence check and the direct path already do (`engine/flush.go:443`). Each row still carries its `tenant_id` so the policy's `WITH CHECK` passes. Keep the change to those lines; no other refactor.
3. **Measure the cost honestly**: 4 round trips per batch instead of 2, batch mode only (>500 steps/s). If you can measure the per-batch overhead or the D5 workload's steps/s before and after on this machine, put the numbers in the body (MEASURED, this machine); if not, say UNMEASURED.
4. **Prove it end to end if you can**: three concurrent N=3000 SideEffect runs through a stock worker on PostgreSQL 17 as `cleat_app` (the #4919 shape; reuse `testdata/step-throughput/run.py` if at head) reach `done` with no `cleat.tenant_id is not set` line. If the harness is not available, say so and rely on the direct test.
5. **One `changelog.d/` fragment** (`Fixed:`), naming the ordering and the batch-mode threshold.
6. **The PR body** carries the cherry-pick candidacy line (latent since v0.7.0; the owner decides a re-cut) and the reproduction reference.

**Not for this task:** the batch-flush design or threshold; the fence-check path; the direct flush path; other dialects; an engine-wide transaction refactor; the RC or its tag.

## Acceptance

- The test red on unfixed develop (tenant error shown) and green after, for both functions; the suite for `engine/` and the worker's flush packages passes; `gofmt`, `go vet`, the guards.
- If run, the three-run workload reaches `done` with no tenant error, its rows in the body; if not, UNMEASURED with what would measure it.
- Containers: yours only, named and removed; waits bounded.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
