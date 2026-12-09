cleat#4167: a run that keeps failing to persist its events becomes bounded — a failure count that survives the suspend, a backoff, and a named terminal error after N

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task adds a migration in each dialect (PINNED at dispatch 2026-12-09 16:25Z against develop heads **PG 025 / MY 022 / MS 033** (S3 merged `31713e22`): **PG 026 / MY 023 / MS 034** — S3 consumed 025 / 022 / 033; re-confirm against the open-PR and running-task state at your head and stop and say so if any is taken), and edits `engine/lifecycle.go` (the `eventWriteRetryAfter` suspend), the stores' event-write failure path, the metric/log if the counter changes, their tests, and one `changelog.d/` fragment. It must not run beside another migration-adding task, or beside S3, the feed reads/sweepers or #4720: if you find one open when you start, stop and say so.**

## Why this task exists

cleat#4167: after #4166, a failed write of a recorded event suspends the run `Until = now + 5s` and re-attempts for ever — no backoff, no bound. A permanent refusal (a row the store will never accept, a revoked grant) cycles until an operator intervenes, costing one claim per 5 s per run. `reclaim_count` is bumped only by the reaper; **nothing readable across a suspend counts these failures today** (measured 2026-11-19). #4166 adds `cleat_event_write_failures_total{reason}` and a WARN, and says plainly there is no bound; this task is the bound.

**Read at your head, and quote what you find:** `engine/lifecycle.go`'s `eventWriteRetryAfter` and the suspend path; the issue's "The counter it needs" (what is readable across a suspend, and the `reclaim_count` comparison); the three stores' event-write refusal returns; the metrics in `monitoring/prometheus/metrics.go`; the reaper's reclaim counter for the shape to mirror.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4167` on a line of its own, whose body says "Closes nothing."**

1. **A stored counter across the suspend** (one new column or table, one migration per dialect — additive), incremented on each failed event write and reset on a successful one. Say how it survives the suspend and the schema shape.
2. **A backoff and a bound:** the 5 s retry becomes exponential to a stated ceiling, and after **N** consecutive failures (state N) the run fails (or escalates, per the design decision in the plan) with a **named error** naming the counter and the reason; the metric carries the state.
3. **Tests, on a real store where the refusal is exercised:** a persistent refusal backs off in increasing intervals and ends in the named error after N; a transient refusal recovers and compacts the count; a successful write resets it. Mutants: no counter (the bound never fires); counter never reset (a healthy run fails) — each red.
4. **Per-dialect runs** with only that DSN, skips read, 4-line `scripts/skip-ledger.d/` fragment in the same commit; the migration guards and `check-migration-versions.sh`.
5. **One `changelog.d/` fragment** (`fixed:`/`changed:` — say which).

**Not for this task:** #4160/#4166's policy, the quota refusal (a different class), any other suspend path, `reclaim_count`, the audit log.

## Acceptance

- The counter is stored and survives a suspend; the backoff and the N-bound are exercised on a real store; the named error and metric are shown.
- Migrations run on fresh databases in all three dialects with their pinned numbers recorded; skip-ledger fragments present; the mutants red for the right reasons.

CONTRACT.md is binding and wins where this file and it disagree.
