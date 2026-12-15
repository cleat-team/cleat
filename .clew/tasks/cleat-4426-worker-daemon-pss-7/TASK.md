cleat#4426: the resident charge against the real cleat-worker daemon's Pss for held Go runs (round 7)

## Why this task exists

#4426's contract asks that "the sum of charges tracks the worker's Pss for held Go runs at a stated count". PR #5025 implemented the measured charge and measured Pss only in an engine test process (`testdata/residentcharge-pss/`): **worker-daemon Pss is UNMEASURED**. Its implementation review blocked on that and on the plan's T2 bound (the live16 charge-minus-Pss slope is 4.02 MiB per run against 4 MiB). On 2026-12-14 the owner accepted the 4.02 MiB deviation and declined the engine-process proxy as the final proof: measure the real `cleat-worker` daemon. PR #5025 is held at its fix_review impasse until these rows exist.

## What changed from the previous run (plan-review round 3 findings on -pss-6)

The previous run (`cleat-4426-worker-daemon-pss-6`; artifacts under `task_state/cleat-4426-worker-daemon-pss-6/artifacts/` and at `refs/clew/tasks/cleat-4426-worker-daemon-pss-6`: `plan.md` 828 lines / 78,671 bytes, `review-plan-round1..3-*.md`, replies) reached a plan_review impasse at round 3: reviewer 1 PASS (5 NITs); reviewer 2 BLOCKER + SHOULD_FIX. The plan is at the right size (the 828-line / 74-80 KB ceiling stays); start from the -pss-6 plan and fix only these findings:

1. **Start request envelope and entry point (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] artifacts/plan.md:37–38,413–417,655–656 — The warm-up and measured starts specify `mb` and `ms` but omit the request envelope and entry point. The built fixture exports HoldThenSleep, HoldThenAwaitSignal, and HoldThenAwaitPromise. At the pinned worker SHA, `cmd/cleat-worker/setup.go:1612` rejects a module with multiple metadata entry points when the input carries no explicit selection. `cmd/cleat-worker/server.go:1063` also reads guest arguments from the nested `input` field and defaults it to `{}`. Specify `{"entry_point":"hold_then_sleep","input":{"mb":16,"ms":120000}}` with the appropriate values for each start. Have fake Docker validate the entry point and nested arguments on both the warm-up and held paths. An accepted HTTP start alone cannot prove the requested guest ran." Fix: specify the exact start request envelope with explicit `"entry_point":"hold_then_sleep"` and nested `"input":{"mb":...,"ms":120000}` for both warm-up and measured starts, in the drive code and tests; fake Docker validates the entry point and nested arguments on both paths and asserts the requested guest ran, not merely that the HTTP start was accepted.
2. **First-row reachability on the minute-58 critical path (SHOULD_FIX).** Reviewer finding, verbatim: "[SHOULD_FIX] artifacts/plan.md:773–776 — TASK.md:18 carries forward first-row reachability by minute 58. The timeline makes minute 58 a coding checkpoint and schedules the first real dispatch by minute 80 even when work proceeds on schedule. Put the minimum authorized gates and first dispatch on the minute-58 critical path." Fix: the timeline puts the minimum authorized gates and the first real dispatch by minute 58 even on schedule (move the coding checkpoint/other work later), preserving per-item estimates.
3. **NITs to take or decline in writing:** put `exit-abort-any` on its own line (stray ` - ` made it read as continuation of `blocked-unverified`); add a one-clause note in §9 that the dry run is where `cleat_memory_total_bytes == L << 20` is first measured (probe item 5 measures `memory.max` only in a sleeper); say what the operator does with a C0 `MemAvailable < 4660 MiB` reading (start anyway and accept the wait, or stop); state that `go test -c ./engine/` compiling every engine test file means package `init`/TestMain may touch a database or environment, and the step's `--- PASS` check catches it after the build (precedent `testdata/residentcharge-pss/run.sh`).

The earlier Scope decision (round 4) and all round-2..round-6 resolutions stay in force in full: cut renewal, multi-operator claim ledger, per-clause mutation sets, the second tier of `alone` fixtures, per-run reports in the dry-run completion sweep; keep the dry-run row, the throwaway mechanism probe, ledger-before-create/labels/remove-and-verify-absent on every exit path, freezing only files a mode reads, one row retry, T1/T2 verdicts and the readiness stop; worker-exit worker-independent evidence; blocked memory-gate terminal state; single-operator lock; frozen per-mode files; shared monotonic deadline; disposition before dispatch; retryable vs permanent separation; measured-charge requirement; `L` derived from worker soft limit; cgroup working set read directly; probe item 7 `alone_sample` on real Docker; cases that gate the dry run; health-phase exit retryable; snapshot container in recoverable ledger; probe nested lock; required mutation set and plan ceiling.

## What to measure

Build `cleat-worker` from PR #5025's head `5858c8031c38` (`feature/cleat-4426-residency-measured-charge`, fetch that ref and record the exact SHA built and the worker binary sha256 in every row) and measure the **cleat-worker daemon process's Pss** while its resident set holds real Go runs:

- **Guests:** the two `residentheld` guests the engine-process rows used — `idle` (mb=0, holds nothing) and `live16` (allocates and touches 16 MiB), running `HoldThenSleep` for 120 s. Build the fixture as `testdata/residentcharge-pss/run.sh` builds it (`buildFixtureWasmWithMemoryProbe`, copying the metadata).
- **Counts:** N = 4 and N = 16 held runs, two usable rows (reps) at each N for each guest: 8 usable rows.
- **Conditions:** one fresh container per row, linux/arm64 OrbStack `golang:1.27.4-bookworm` (or the same pinned image as the engine-process rows; record the digest), `--memory` == `--memory-swap` at a stated bound, no swap (Swap and SwapPss 0 at both readings), no cgroup `max` or `oom` events. Residency budget 1 GiB; residency window floor/cap long enough that the 120 s wait parks in the set; read `cmd/cleat-worker/config.go`. Row bound `L` derived from the worker's soft limit (0.80 × L ≥ expected peak × stated safety factor); the cgroup working set read directly in the held phase is the margin figure.
- **Drive the runs through the real worker:** deploy the fixture definition and start N workflows so the real `cleat-worker` claims, executes and holds them (the worker's own DB/API path as its tests do; never fake the resident set).
- **Pss source:** `/proc/<cleat-worker pid>/smaps_rollup` of the **cleat-worker daemon process**, read inside its container (`docker exec`): baseline after a warm-up run and a 700 ms settle, held reading 700 ms after all N are held. Verify the held count and the charge from the worker's own `/metrics` (`cleat_resident_runs == N`, summed `cleat_resident_memory_charged_bytes`) before and after the reading. Port the smaps reader from `testdata/residentcharge-pss/measure_test.go.txt`.
- **Charge:** from `cleat_resident_memory_charged_bytes`; cross-check against the engine-process rows (idle 4.75 MiB, live16 21.50 MiB per run).

## Analysis and acceptance

- Per-run slope between N = 4 and N = 16 for Pss, charge and measured size, using the same four-pairing fit as `testdata/residentcharge-pss/fit.py` (copy or adapt it beside the new harness, with its known-positive self-tests).
- **T1 (no under-charge):** for each guest, `min s_charge >= max s_worker_pss` over the four pairings.
- **T2 (the charge tracks the worker's Pss):** for each guest, `mean s_charge - mean s_worker_pss <= 4 MiB`. Report the verdicts and numbers; if a guest exceeds 4 MiB, state it as a finding for the owner (the engine-process live16 gap was 4.02 MiB). Do not change any charge, allowance or production code to make a bound pass.
- Report the worker's fixed baseline Pss (the intercept) separately: it is not gated (the budget is a sum of per-run charges), but state it and compare it with the engine-process baseline.
- **Readiness stop:** if a required row cannot be made usable (swap, cgroup limit hit, wrong held count, read error, not alone) or T1 fails, clean up, push the branch without a PR, write STATUS blocked with the numbers, and stop. Never open a READY PR with a required row missing.

## Deliverables

**New files only**, under paths no open PR owns (PR #5025 owns `docs/benchmarks/resident-measured-charge/*` and `testdata/residentcharge-pss/*`; editing those serial-holds this task):
- `testdata/resident-daemon-pss/run.sh` — the bounded harness, with the safe ledger cleanup of `testdata/residentcharge-pss/run.sh` (record each container/worktree before creating it, remove only what this run recorded, verify absent, `--cleanup`, label containers before creation, no `$RANDOM`: use `$$` + `date +%s`);
- helpers beside it (e.g. `fit.py`, the guest builder test `.txt`), self-tested where it has arithmetic;
- `docs/benchmarks/resident-daemon-pss/README.md` and `raw.jsonl`.

The README states what was measured and how, the rows, slopes, T1/T2 verdicts, the worker's fixed baseline, what is NOT measured (x86-64, mixed languages, live traffic, signals/promises, other worker sizes), and the exact re-run commands. Labels: MEASURED, DERIVED, READ, UNMEASURED. Run the repo's applicable guards (e.g. `scripts/check-doc-consistency.sh`) and say which ran.

## Not for this task

- Any production code change (`engine/`, `cmd/`), any change to #5025's rows/docs/harness, the eviction policy (#4425).
- Accepting the engine-process proxy or the 4.02 MiB deviation (owner decisions, recorded on #4426 / PR #5025).
- x86-64, non-Go guests, or a sweep of other counts.

## Acceptance

- `Refs #4426`. `no-changelog: measurement only`.
- The body carries: the slope table and T1/T2 verdicts; the harness file and its re-run command; Deviations (or "none"); Not done; cleanup verification.

CONTRACT.md is binding and wins where this file and it disagree.
