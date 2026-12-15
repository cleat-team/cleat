cleat#4426: the resident charge against the real cleat-worker daemon's Pss for held Go runs (round 12)

## Why this task exists

#4426's contract asks that "the sum of charges tracks the worker's Pss for held Go runs at a stated count". PR #5025 implemented the measured charge and measured Pss only in an engine test process (`testdata/residentcharge-pss/`): **worker-daemon Pss is UNMEASURED**. Its implementation review blocked on that and on the plan's T2 bound (the live16 charge-minus-Pss slope is 4.02 MiB per run against 4 MiB). On 2026-12-14 the owner accepted the 4.02 MiB deviation and declined the engine-process proxy as the final proof: measure the real `cleat-worker` daemon. PR #5025 is held at its fix_review impasse until these rows exist.

## What changed from the previous run (plan-review round 3 findings on -pss-11)

The previous run (`cleat-4426-worker-daemon-pss-11`; artifacts under `task_state/cleat-4426-worker-daemon-pss-11/artifacts/` and at `refs/clew/tasks/cleat-4426-worker-daemon-pss-11`: `plan.md` 89,049 bytes, `review-plan-round1..3-*.md`, replies; tree at `1f85b189`) reached a plan_review impasse at round 3: reviewer 1 PASS with 1 SHOULD_FIX + 3 NITs; reviewer 2 BLOCKER + SHOULD_FIX. Read the CONTRACT's new **Contract revision (round 12)** first. The plan starts from the -pss-11 plan (which already meets round 11 legacy launcher confirmation, round 10 ledger/argv/quiescence, round 9 lock/cleanup/marker/ps status, round 8 disclosures and rows from ec913b40) and must fix these findings, not repeat them:

1. **Ambient TZ lets a live launcher's timestamp read as different (BLOCKER).** Reviewer finding, verbatim: "[BLOCKER] artifacts/plan.md:89–105, 268–293, 451, 458 — Both recovery paths can mistake a live process for a recycled PID. They set LC_ALL=C for ps lstart but leave the time zone ambient. If the launcher records its start time in one time zone and recovery reads it in another, the same stopped launcher can produce a different, well-formed timestamp. The shell then authorizes forced recovery while the launcher can still resume and create resources. Use a time-zone-independent identity, or pin the same time zone for every writer and reader and treat records without known provenance conservatively. Extend case 19 or 25 to record and check the same stopped PID under different ambient TZ values, with both recovery paths required to keep the lock. The host-specific reproduction is UNMEASURED in this review." Per the Contract revision.
2. **Plan exceeds the 80 KB ceiling (SHOULD_FIX, both reviewers).** Reviewer findings: plan is 89,049 bytes (rounds 1-2 ~80,000), about 10 KB cited from -pss-10 plan; trim the history table, repeated "MEASURED (r1/r2 fix)" bullets, long B2/B3/S1 paragraphs, case 12/M35/M22 rows, keeping one canonical definition of each shim fixture/assertion, to return within 74–80 KB; if deliberately exceeding, state the size and reason explicitly.
3. **NITs to take or decline in writing:** correct §8 table sums to 160 min (−10, not −8) by naming overlapped rows or stating −10; open lock files in binary mode with `errors="replace"` so non-UTF-8 gives a `KEEP:` line not a traceback; note shell `lock_live` refuses unreadable `token` while `lock_verdict` only requires a file (safe side) or align.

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
