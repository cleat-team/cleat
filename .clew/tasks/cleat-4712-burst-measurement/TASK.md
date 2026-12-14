cleat#4712 (measure): the no-sleep burst and the by-pass idle cost, at N=1,000 and N=10,000

**Scope, first line: measure both effects the issue names; change nothing until the numbers exist.**

## Why this task exists

#3552 PR 1 removed the sleep between chunks of a pass, so "k queries per tick" no longer bounds the load for the length of a pass, and the idle cost on dialects without a wake grows with the tenant count. Both effects are DERIVED and UNMEASURED (the issue's two comments record the arithmetic).

## For this task

1. Measure the **burst**: at N=1,000 and N=10,000, what one connection does back-to-back during a pass with no sleep — queries, wall time, and the effect on the database and on the other loops. The dispatch loop is in `cmd/cleat-worker`; say which harness or local PostgreSQL/SQL Server you used.
2. Measure the **by-pass idle cost** on a dialect without a wake (SQL Server): N/period batches per second at the default 30 s period, at both N, against the issue's ~230 vs ~36/s estimate.
3. Record both in a design note or the issue: measured, with the workloads. Recommend the bound's shape (a minimum gap between continued chunks; a period proportional to N; or neither) and, if a change is warranted, file it as a follow-up naming one filer with the proposed default.

## Not for this task

- Implementing either bound.
- The second claim round (5a), the per-worker start offset, #4684.

## Acceptance

- `Refs #4712`. `no-changelog: measurement` (or a design note).
- The body carries: both measurements with their harness and N, the estimates they confirm or refute, the recommendation, Deviations (or "none"), Not done.

CONTRACT.md is binding and wins where this file and it disagree.
