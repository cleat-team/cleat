cleat#4712 (measure, loaded): harm of the no-sleep pass burst on a loaded database and with interleaved workers at N >= 1,000

## Why this task exists

The #4712 measurement (cleat-4712-burst-measurement; `docs/design/idle-pass-burst-and-idle-cost-measured.md` §3) found the pass burst's p99 impact within control spread on a warm idle database and recommended no default bound. It names what would change that conclusion: "a measurement of (1) on a database under load or with several workers at N >= 1,000." Owner decision 2026-12-14: do that measurement (option b) before deciding any bound.

## For this task

1. Measure the burst's harm on (a) a database under concurrent load and (b) several workers' interleaved passes, at N = 1,000 and N = 10,000 where feasible, on PostgreSQL and SQL Server (drop a dialect or count only with the reason recorded). Read the PR #5042 harness and note on develop as the starting point (`cmd/cleat-worker/tenant_scale_burst_test.go`, the note above); put this work in new files (below) so any still-open PR is not touched.
2. **Loaded database arm:** a stated concurrent query workload (a fixed query mix on the worker's own pool and/or a second pool) run with and without the burst in interleaved control and burst windows; report the p99 (not maxima alone) of that workload against the control spread, the query mix and the load generator, and the sample size/window of every row.
3. **Multi-worker arm:** at least two workers sharing the database with interleaved passes at N >= 1,000; same statistics and the interleaving pattern.
4. **Verdict and recommendation:** state whether harm is shown, with the numbers. If it is, state the shape of the bound the evidence supports (the note's proposed shape: a minimum gap between chunks with default 0, opt-in, or a period proportional to N); if not, say what data would still be needed. Do **not** implement a bound or change a default — the owner decides.

## Acceptance

- `Refs #4712`. `no-changelog: measurement`.
- The body carries: rows, statistics and control spread; harness and exact rerun command; the verdict; Deviations (or "none"); Not done.

CONTRACT.md is binding and wins where this file and it disagree.
