cleat#4426: the resident charge against the real cleat-worker daemon's Pss for held Go runs (round 4)

## Why this task exists

#4426's contract asks that "the sum of charges tracks the worker's Pss for held Go runs at a stated count". PR #5025 implemented the measured charge and measured Pss only in an engine test process (`testdata/residentcharge-pss/`): **worker-daemon Pss is UNMEASURED**. Its implementation review blocked on that and on the plan's T2 bound (the live16 charge-minus-Pss slope is 4.02 MiB per run against 4 MiB). On 2026-12-14 the owner accepted the 4.02 MiB deviation and declined the engine-process proxy as the final proof: measure the real `cleat-worker` daemon. PR #5025 is held at its fix_review impasse until these rows exist.

## What changed from the previous run (round 3 findings and a narrowing decision)

The previous run (`cleat-4426-worker-daemon-pss-3`; artifacts under `task_state/cleat-4426-worker-daemon-pss-3/artifacts/` and at `refs/clew/tasks/cleat-4426-worker-daemon-pss-3`: `plan.md` 1,440 lines / 175 KB, `review-plan-round1..3-*.md`, replies) reached a plan_review impasse at round 3: claude SHOULD_FIX x3 + 4 NITs; codex BLOCKER x3 + SHOULD_FIX x2. Both reviewers agreed the substance holds; the problem is size and three control-flow holes. Read the CONTRACT's new **Scope decision (round 4)** first: cut renewal, the multi-operator claim ledger, generated per-clause mutation sets for unbounded test code, the second tier of `alone` fixtures and per-run sweep reports; reuse `testdata/residentcharge-pss/run.sh`'s harness helpers where they apply; the plan must fit the 150-minute limit. Keep the substance this run must also fix:

1. **Worker-exit evidence (BLOCKER).** The worker-exit path says evidence is inspect-only, but its commands still `docker exec ... uname -m` inside the stopped worker; that fails and the shell can record a later stop-class setup failure, suppressing the contract's retry (T-e supplies synthetic evidence and bypasses the shell path). Collect only worker-independent evidence after `worker_exited`, preserve the original abort for evidence it prevented, and test from the failed worker call through shell evidence, cleanup and `--decide`.
2. **Blocked memory-gate iteration (BLOCKER).** A memory-gate iteration appends `started` before creating the network, then can clean up and continue without closing or rewriting that record; if the wait budget or start cutoff expires before another iteration passes, the legitimate blocked exit looks like an unclassified kill to `--decide` and cannot follow the documented preflight transition. Record a terminal blocked state after verified cleanup and exclude it from the row retry count; test a blocked memory gate followed by cutoff, and a blocked iteration whose cleanup fails.
3. **Stale-claim race (BLOCKER at round 3; simplified by the Scope decision).** The `claim_ledger`'s stale-claim break let two cleaners both adopt one ledger (each renames the claim to its own PID target; the second can move the first's live replacement away). With the claim ledger cut, a lock directory that makes a live `--cleanup` refuse is enough for one operator; a stale lock may require explicit `--force-cleanup`; test what remains.
4. **Frozen execution (SHOULD_FIX).** The freeze copied five files for every long mode although `--build` (minute 14) and `--probe` (minute 23) run before `drive.py` and `judge.py` exist, and the probe called `finalize_stream`, which block C2 writes. Have each mode freeze only the files it reads (`--build`: `run.sh`, `staging.diff`, `fixture_test.go.txt`; the probe: `run.sh` and `drive.py`), record which it took, move `finalize_stream` into C1 or drop the event-shape item from the probe, and fix `frozen-copy` to match.
5. **Shared monotonic deadline (SHOULD_FIX).** The driver converted its deadline to monotonic time while shell setup, final reads, marker handling and cleanup recomputed budgets from realtime, so a backward clock adjustment can extend the row bound. Use one monotonic elapsed-time basis for in-flight shell and driver phases; keep realtime only for the operator's start checkpoint.
6. **Coupled mutations (SHOULD_FIX).** The single-clause mutation oracle cannot stand for `stream_span.starts`: removing an own start also defeats the marker-after-all-starts requirement. Define independent fixtures for the stream-start and marker-order mutations or document them as coupled and check each named mutation turns its designated case red.
7. **Cuts and nits.** Add the Scope decision's cuts and a rate checkpoint (e.g. "C2 not written by minute 55: apply the cuts and keep going"), decided before minute 62. Write the full derived log path in the `run_step` code block; keep judge code's tests out of `judge.py`'s blob (an unbound `judge_test.py`); make Q7's mutation text agree with §7's clause form.

## What to measure

Build `cleat-worker` from PR #5025's head `5858c8031c38` (`feature/cleat-4426-residency-measured-charge`, fetch that ref and record the exact SHA built and the worker binary sha256 in every row) and measure the **cleat-worker daemon process's Pss** while its resident set holds real Go runs:

- **Guests:** the two `residentheld` guests the engine-process rows used — `idle` (mb=0, holds nothing) and `live16` (allocates and touches 16 MiB), running `HoldThenSleep` for 120 s. Build the fixture as `testdata/residentcharge-pss/run.sh` builds it (`buildFixtureWasmWithMemoryProbe`, copying the metadata).
- **Counts:** N = 4 and N = 16 held runs, two usable rows (reps) at each N for each guest: 8 usable rows.
- **Conditions:** one fresh container per row, linux/arm64 OrbStack `golang:1.27.4-bookworm` (or the same pinned image as the engine-process rows; record the digest), `--memory` == `--memory-swap` at a stated bound, no swap (Swap and SwapPss 0 at both readings), no cgroup `max` or `oom` events. Residency budget 1 GiB; residency window floor/cap long enough that the 120 s wait parks in the set; read `cmd/cleat-worker/config.go`.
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
