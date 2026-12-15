cleat#4426: the resident charge against the real cleat-worker daemon's Pss for held Go runs (round 11)

## Why this task exists

#4426's contract asks that "the sum of charges tracks the worker's Pss for held Go runs at a stated count". PR #5025 implemented the measured charge and measured Pss only in an engine test process (`testdata/residentcharge-pss/`): **worker-daemon Pss is UNMEASURED**. Its implementation review blocked on that and on the plan's T2 bound (the live16 charge-minus-Pss slope is 4.02 MiB per run against 4 MiB). On 2026-12-14 the owner accepted the 4.02 MiB deviation and declined the engine-process proxy as the final proof: measure the real `cleat-worker` daemon. PR #5025 is held at its fix_review impasse until these rows exist.

## What changed from the previous run (plan-review round 3 findings on -pss-10)

The previous run (`cleat-4426-worker-daemon-pss-10`; artifacts under `task_state/cleat-4426-worker-daemon-pss-10/artifacts/` and at `refs/clew/tasks/cleat-4426-worker-daemon-pss-10`: `plan.md` 79,698 bytes, `review-plan-round1..3-*.md`, replies; tree at `1f85b189`) reached a plan_review impasse at round 3: reviewer 1 PASS with 4 NITs; reviewer 2 BLOCKER. Read the CONTRACT's new **Contract revision (round 11)** first. The plan starts from the -pss-10 plan (which already meets round 10: no manual ledger deletion except independent evidence, launcher quiescence, both inspect argvs measured, row handle/descendant guard, atomic ledger, observer vs row-local, ps status, fake sleeper, fail-closed exits; round 8 disclosures and rows from ec913b40; keep within 74–80 KB) and must fix this finding, not repeat it:

1. **Manual recovery can miss a live legacy `run.sh` launcher (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] artifacts/plan.md:628–634 — The manual recovery procedure accepts legacy scratch directories, but its launcher search recognizes only the new argv[0]. The inherited launcher at `ec913b40:testdata/resident-daemon-pss/run.sh:97–114,126` can be between commands in the build path with no matching driver, Docker creator, or observer process. With a missing or unreadable `lock/pid`, every documented search can return no match while that launcher is still live. Removing its lock then allows recovery or a new launch while the old launcher can still create a container and rewrite its ledger. Require positive confirmation that the legacy launcher has exited before removing a legacy or unidentified lock. If the operator cannot establish that, keep the lock and use a new scratch directory. Cover a paused legacy build launcher with an unreadable PID record." Per the Contract revision.
2. **NITs to take or decline in writing:** in `capture-absent` step 4/case (e), check the temp root only after removing the `/tmp/rdpss-capture` token or only when `gettempdir()` differs from `/tmp` (a Linux CI runner with `TMPDIR=/tmp` would refuse its own normalised output); say whether the `format gated-1` marker line is among the kept lines in case 17; escape `*)` in the O22 sed target (state escaped form) or it risks NOT APPLIED; report in the PR body how far down the cut order the run went (slack zero, feasibility UNMEASURED).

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
