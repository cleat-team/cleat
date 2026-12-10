cleat#4919: reproduce the three-run batch-flush refusal deterministically, and name or fix its cause

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task reproduces the defect first and only then touches code — `cmd/cleat-worker/`'s flush code, and `engine/`'s flush code, **and only if the reproduction proves the cause is there**. It may add a test and one `changelog.d/` fragment, and a small repro harness under `testdata/` if the benchmark's does not exist at head. It must not refactor the engine, change the batch-flush design, touch `.github/workflows/`, `go.mod`/`go.sum`, or the dogfood box. If an open pull request touches `cmd/cleat-worker/main.go`'s flusher registry or `engine/`'s flush code when you start, stop and say so.**

## Why this task exists

Measured once on 2026-12-10 at `04737cc9`: three runs started together on PostgreSQL 17 at the worker's defaults entered adaptive batch mode and **every batch flush was refused with `cleat.tenant_id is not set -- tenant context required for RLS-scoped query (P0001)`**; the runs suspended and failed at #4167's bound; none finished within 90 s. One run at the same settings never enters batch mode and is fine. **One run is not a rate** — this task nails the reproduction down and, if it holds, names the cause (or fixes it). The 0.7.1 promotion is on hold until this is settled.

**READ at your head, and quote what you find:** #4919 in full; the flusher path — `cmd/cleat-worker/main.go:2466`'s per-tenant adaptive flusher registry, the batch-flush transaction, and **where (if anywhere) the tenant is set on that pool's connection before the INSERT** (`app.tenant_id`, `SET LOCAL`, the RLS-scoped query helper); #270's fix (a close neighbour: "event flush silently dropped on every RLS-enforced connection") and #4167's bound; `DefaultBatchFlushEnterRate` and `--batch-flush-disabled`; the benchmark harness `testdata/step-throughput/run.py` if it is at head (reuse its workload; say if you had to write your own).

## For this task

**Phase A — reproduction, before any code change.**

1. **The setup**: PostgreSQL 17 (your own container, `postgres:17`, non-default port), a **stock worker** built at the head with **only** `--db` and `--api-addr 127.0.0.1:0`, connecting as the **`cleat_app` role** at defaults. State the commit you reproduced at (`04737cc9`, or current develop if the harness needs it — say which and why).
2. **The workload**: three concurrent runs of a guest recording **N=3000 `SideEffect` steps**, started together. Run it **n ≥ 3 times**, **fresh container each**, and report every attempt as a row: reproduced / not, with the flusher log lines.
3. **Capture**: `adaptive flusher entered batch mode rate=…` (every occurrence), every `batch flush (N events)` refusal with its error text, and **which tenant the batch belonged to** (from the log or the query).
4. **The table** in the PR body: attempt, reproduced?, batch-mode line, refusal count, the error, and whether any run finished.

**Phase B — cause, only if A reproduces.**

5. **Read the flusher path** and name the cause with `file:line`: is the tenant set on the connection the batch INSERT runs on (the per-tenant pool, the transaction, a `SET LOCAL` that never runs), and does the registry's pool lose it? Compare with #270's fix and say why the same guard does not cover this one.
6. **Fix** — the tenant context or the registry, **not a rewrite** — with a test that **fails on the unfixed develop**: three concurrent runs, batch mode entered, every flush succeeds. Show it red before the fix and green after (a scratch copy or the fix reverted, as the repo's mutant discipline requires).
7. **If the cause is a dependency** (e.g. a pgx pool reset that clears the setting), **say so and stop** — do not work around it here.

**Phase C — if A does not reproduce.**

8. Record it honestly: the n, the conditions, what differed from the 2026-12-10 observation, and update #4919 (or say the evidence you could not gather and what would).

**Not for this task:** the batch-flush design; the enter threshold; #4167's bound; other dialects; the dogfood box; any engine-wide refactor.

## Acceptance

- The reproduction table with n rows and the log lines; the cause named with `file:line`, or an honest non-reproduction with n and conditions.
- If fixed: the failing-first test shown red on develop and green after; `go test` for the touched packages; the guards.
- Containers: yours, named and removed; every wait bounded; only your own processes killed.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
