cleat#4426: the resident charge against the real cleat-worker daemon's Pss for held Go runs (round 10)

## Why this task exists

#4426's contract asks that "the sum of charges tracks the worker's Pss for held Go runs at a stated count". PR #5025 implemented the measured charge and measured Pss only in an engine test process (`testdata/residentcharge-pss/`): **worker-daemon Pss is UNMEASURED**. Its implementation review blocked on that and on the plan's T2 bound (the live16 charge-minus-Pss slope is 4.02 MiB per run against 4 MiB). On 2026-12-14 the owner accepted the 4.02 MiB deviation and declined the engine-process proxy as the final proof: measure the real `cleat-worker` daemon. PR #5025 is held at its fix_review impasse until these rows exist.

## What changed from the previous run (plan-review round 3 findings on -pss-9)

The previous run (`cleat-4426-worker-daemon-pss-9`; artifacts under `task_state/cleat-4426-worker-daemon-pss-9/artifacts/` and at `refs/clew/tasks/cleat-4426-worker-daemon-pss-9`: `plan.md` 79,918 bytes, `review-plan-round1..3-*.md`, replies; tree at `1f85b189`) reached a plan_review impasse at round 3: reviewer 1 PASS with 1 SHOULD_FIX + 4 NITs; reviewer 2 BLOCKER + SHOULD_FIX. Read the CONTRACT's new **Contract revision (round 10)** first. The plan starts from the -pss-9 plan (which already meets round 9: row handle/descendant guard, atomic ledger/fsync, observer vs row-local cleanup, ps pipeline status, fake sleeper, fail-closed exits; round 8 disclosures and rows from ec913b40; keep within 74–80 KB) and must fix these findings, not repeat them:

1. **Manual ledger edit can discard the only record for a create Docker is still processing (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] artifacts/plan.md:471,514–527,590–594 — The manual ledger edit applies to every unresolved create, including a released request whose response timed out or whose client was killed. A quiet process table, empty Docker events through the current time and a name-specific not-found response can all occur while the daemon is still processing that request. Case 14 intentionally constructs this state. If the operator follows the documented edit before the delayed create finishes, it removes the only record that lets the harness recover the container when it appears. Restrict manual deletion to entries with independent evidence that the request was never sent or has reached a terminal outcome. For ambiguous delivery, retain the entry and use label-checked reconciliation if the container appears." Per the Contract revision.
2. **Manual lock-removal quiescence omits the top-level `run.sh` launcher (SHOULD_FIX).** Reviewer finding, verbatim: "[SHOULD_FIX] artifacts/plan.md:590–593 — The manual lock-removal check omits the top-level run.sh process. During a build it can be waiting on docker wait or between gated children, with all three documented process searches empty. Explicitly check that the run.sh launcher for this scratch directory has stopped before removing its lock, and state that the single operator must serialize manual recovery and subsequent launches." Per the Contract revision.
3. **Measure both exact `docker inspect` argvs for `absent()` (SHOULD_FIX, reviewer 1).** Reviewer finding summary: the daemon-reply text is measured only for `docker inspect --type container <name>` without `-f`; production runs `docker inspect -f '{{index .Config.Labels "cleat.run"}}'` (with --type container), and `absent()` is an exact whole-line rc 1 match, so any drift makes every absent container read unconfirmed and cleanup fails closed on its normal path; shim/FakeRun print hand-typed text and no real row runs under the new harness. Run both exact argvs against the real daemon with a missing name (read-only; creates nothing), record output and CLI version in the README as MEASURED, and build the drive_test fixture from that captured text.
4. **NITs to take or decline in writing:** list or close the `run()` window where TERM lands after loop break before `LIVE.remove(p)` (move removal/after_exit inside try); case 15 add control `dispatch-released.reached` exists and `.release` absent immediately before TERM (scheduler 60s hold); README says a create against a stopped daemon ends UNRESOLVED on this host by design; interrupt wall time/slack stays UNMEASURED.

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
