cleat#4426: the resident charge against the real cleat-worker daemon's Pss for held Go runs (round 8)

## Why this task exists

#4426's contract asks that "the sum of charges tracks the worker's Pss for held Go runs at a stated count". PR #5025 implemented the measured charge and measured Pss only in an engine test process (`testdata/residentcharge-pss/`): **worker-daemon Pss is UNMEASURED**. Its implementation review blocked on that and on the plan's T2 bound (the live16 charge-minus-Pss slope is 4.02 MiB per run against 4 MiB). On 2026-12-14 the owner accepted the 4.02 MiB deviation and declined the engine-process proxy as the final proof: measure the real `cleat-worker` daemon. PR #5025 is held at its fix_review impasse until these rows exist.

## What changed from the previous run (implementation-review round 3 findings on -pss-7)

The previous run (`cleat-4426-worker-daemon-pss-7`; artifacts under `task_state/cleat-4426-worker-daemon-pss-7/artifacts/` and at `refs/clew/tasks/cleat-4426-worker-daemon-pss-7`, implementation commit `ec913b40a42fe8011f50b8ed5fcae4c5e04fe081`: 8 selected rows, `README.md`, `raw.jsonl`, `review-impl-round1..3-*.md`, replies) reached an implementation-review impasse at round 3: reviewer 1 PASS with 2 SHOULD_FIX + 5 NITs; reviewer 2 BLOCKER + 2 SHOULD_FIX. The measurement itself is sound (T1 passes for both guests; T2 passes idle at 3.02 MiB and fails live16 at 4.22 MiB; report as finding). Start from the -pss-7 implementation (same new-files paths, no #5025 files) and fix these findings, not repeat them; do not re-run the eight rows unless a code change affects row validity, and state in the PR body which harness commit took the rows. Read the CONTRACT's new **Contract revision (round 8)** first:

1. **Recovery lock launch gap (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] `testdata/resident-daemon-pss/run.sh:34–48,55–64` and `testdata/resident-daemon-pss/drive.py:765–771,780–795` — The recovery lock still has a launch gap. The shell starts Python before recording its PID, and Python checks that the lock directory exists before opening its registration file, then proceeds even if the directory was absent. If the shell is killed after spawning Python and before either registration, forced cleanup can replace the lock and resolve the campaign while the surviving child starts work. The same registration gap exists between scheduler and row if the operator stops the scheduler during recovery. Require a child to prove ownership of the original lock before it can dispatch or create resources, and keep that ownership through container-creating subprocesses. Add an interrupt case at the launch boundary. The current KILL case waits until a container exists, by which time both Python processes have registered." Per the Contract revision: child proves ownership of the original lock before dispatch/create and keeps it through container-creating subprocesses; add launch-boundary interrupt cases for shell and scheduler/row.
2. **End-marker wait can run past the row deadline (SHOULD_FIX).** Reviewer finding, verbatim: "[SHOULD_FIX] `testdata/resident-daemon-pss/drive.py:262–277,628–636` — The end-marker wait gets a separate 20-second budget and stream shutdown can wait another 15 seconds even when only a fraction of that remains on the row deadline. A late marker therefore delays the row past the deadline before the next Docker call classifies it as expired. Bound the marker wait by the remaining row time and treat stream teardown as cleanup." Per the Contract revision: bound marker wait by remaining row time; teardown is cleanup; add a case.
3. **Contract omissions and six named mutations (SHOULD_FIX, both reviewers; contract revision round 8).** The README lists the omitted `--probe`, per-mode freezing, fake-Docker cases for warm-up/held/blocked-gate/whole-row end-marker, `--rows` dry-run dependency, and the six named mutations (`blind-first-dispatch`, `progress-check-off`, `cutoff-optional`, `exec-refusal-off`, `blocked-unverified`, `exit-abort-any`). Per Contract revision round 8 (the recorded contract revision accepting them) these are disclosed deviations, not deliverables: the PR body must list each under Deviations/Not done, carry the six names verbatim as "no mutation run", and never describe them as delivered.
4. **NITs to take or decline in writing:** label the clean-tree provenance claim as a statement (not recoverable from artifacts) or record the harness commit in rows; trim process-history prose that will rot in a public benchmark README (keep second-campaign gaps); note the orphaned `docker events` client after kill -9/TERM in `EventStream` (document or record in `lock/kids`); keep the `charge_is_measured` 3 MiB disclosure; note `started_at_create` None after first `worker_state` read failure is retryable.

The round-6 revision, Scope decision (round 4) and all earlier resolutions stay in force in full, including the size ceiling (keep the plan within 74–80 KB), start envelope, minute-58 critical path, healthy-phase retryable exit, snapshot ledger, cgroup working set, probe nested lock, and the required mutation set (with the six named mutations carried as "no mutation run" per round 8).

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
