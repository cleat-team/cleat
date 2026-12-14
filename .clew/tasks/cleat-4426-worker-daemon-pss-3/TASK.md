cleat#4426: the resident charge against the real cleat-worker daemon's Pss for held Go runs (round 3)

## Why this task exists

#4426's contract asks that "the sum of charges tracks the worker's Pss for held Go runs at a stated count". PR #5025 implemented the measured charge and measured Pss only in an engine test process (`testdata/residentcharge-pss/`): **worker-daemon Pss is UNMEASURED**. Its implementation review blocked on that and on the plan's T2 bound (the live16 charge-minus-Pss slope is 4.02 MiB per run against 4 MiB). On 2026-12-14 the owner accepted the 4.02 MiB deviation and declined the engine-process proxy as the final proof: measure the real `cleat-worker` daemon. PR #5025 is held at its fix_review impasse until these rows exist.

## What changed from the previous run (round 3)

The previous run (`cleat-4426-worker-daemon-pss-2`; artifacts on disk under `task_state/cleat-4426-worker-daemon-pss-2/artifacts/` and at `refs/clew/tasks/cleat-4426-worker-daemon-pss-2`: `plan.md` 913 lines, `review-plan-round1..3-*.md`, `plan-reply.md`, `review-plan-reply.md`) reached a plan_review impasse at round 3 (one codex BLOCKER + 2 SHOULD_FIX; one claude review with 4 SHOULD_FIX, "No blocker remains"). Its plan is the starting point: the plan this run writes must fix the round-3 findings below, not repeat them, and keep the earlier fixes (build order, fresh source per attempt, SwapPss recorded, the run-alone contract decision).

1. **Fixture build working directory (BLOCKER).** The unpatched and staged fixture builds shared one `bash -c` script: `cd engine` persisted into the next step, so the staged-fixture checksum, opened relative to `/src`, failed at `stage`. Run each fixture build in its own subshell or with an explicit working directory per step (`(cd ... && ...)`), and have the PASS check consume the full output (for example write to a file and `grep` it, or `cat` it out) so `grep -q` cannot SIGPIPE `tee` under `set -euo pipefail`.
2. **Whole-row deadline (SHOULD_FIX).** Do not claim an enforced row deadline unless every call carries one monotonic deadline: the sequential completion sweep (up to 16 GETs with 30 s subprocess timeouts each) and the final shell-side Docker calls and subscriber wait included, with time reserved for ledger cleanup, so an in-flight row cannot consume the 150-minute stop budget.
3. **Stream health gate and early probe (SHOULD_FIX, both reviewers).** Gate row validity on state read at the marker, not on what the `docker events` CLI does after our own TERM: read `stream_alive_at_marker` and the stderr state before sending TERM; record post-TERM exit code and stderr as diagnostics only (no fixed allowed set unless measured by a probe); deterministic harness defects must not be in the retry class, since an identical retry cannot cure them. Add a short ledgered throwaway probe during the build wait (see the CONTRACT's throwaway-probe decision) to measure the WINCH `kill` event, the `docker events` filter/output shape, the `--network container:<id>` join on an internal network, `docker exec cat /proc/1/smaps_rollup` on PID 1, and `cgroup.procs` shape early; record its output in the README.
4. **Rule-6 guard mutations and self-tests (SHOULD_FIX).** Make the step-8 usability predicates one pure function `usable(...) -> reasons[]` with one known-positive self-test case per predicate (a row that fails only that predicate). Add tier-A mutations with named red cases for: the held-count equality (`m3.runs == m4.runs == N`), the charge bound `charge/N >= (mb+1) MiB`, the budget check, the refusal-increase check, the evictions check, `mem_ratio`, the starttime/cmdline equality, and in `fit.py` the first-two-rows rep selection and the `FINDING:` emission. Update the mutation count and the time estimate.
5. **Nits to take or decline in writing:** neighbour snapshot repositories (record a non-DB repository only when it is an official library name from a short allowlist, else `other`, or name the deviation); state which clock `RDPSS_ROW_DEADLINE` follows; judge starting at L=1792; consider a committed `staging.diff` in place of the staged-file parser; list in the README that file-backed `Pss_File` is shared with other processes on the VM; `git archive | tar -x` avoids shared worktree admin state if simpler.

## What to measure

Build `cleat-worker` from PR #5025's head `5858c8031c38` (`feature/cleat-4426-residency-measured-charge`, fetch that ref and record the exact SHA built and the worker binary sha256 in every row) and measure the **cleat-worker daemon process's Pss** while its resident set holds real Go runs:

- **Guests:** the same two `residentheld` guests the engine-process rows used — `idle` (mb=0, holds nothing) and `live16` (allocates and touches 16 MiB), running `HoldThenSleep` for 120 s. Build the fixture as `testdata/residentcharge-pss/run.sh` builds it (`buildFixtureWasmWithMemoryProbe`, copying the metadata).
- **Counts:** N = 4 and N = 16 held runs, two usable rows (reps) at each N for each guest: 8 usable rows.
- **Conditions:** one fresh container per row, linux/arm64 OrbStack `golang:1.27.4-bookworm` (same image and conditions as the engine-process rows; record image digest and platform), `--memory` == `--memory-swap` at a stated bound, no swap (Swap and SwapPss 0 at both readings), no cgroup `max` or `oom` events. Residency budget 1 GiB; residency window floor/cap long enough that the 120 s wait parks in the set (the previous plan used 5 min floor/cap; read `cmd/cleat-worker/config.go`).
- **Drive the runs through the real worker:** deploy the fixture definition and start N workflows so the real `cleat-worker` claims, executes and holds them (use the worker's own DB/API path as its tests do; never fake the resident set).
- **Pss source:** `/proc/<cleat-worker pid>/smaps_rollup` of the **cleat-worker daemon process**, read inside its container (e.g. `docker exec`): baseline after a warm-up run and a 700 ms settle, held reading 700 ms after all N are held. Verify the held count and the charge from the worker's own `/metrics` (`cleat_resident_runs == N`, summed `cleat_resident_memory_charged_bytes`) before and after the reading. Port the smaps reader from `testdata/residentcharge-pss/measure_test.go.txt`.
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
