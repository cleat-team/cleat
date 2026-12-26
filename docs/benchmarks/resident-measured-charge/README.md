# Resident charge against Pss (cleat#4426)

MEASURED 2026-12-14, commit `25fb6e91` (the SHA in `raw.jsonl` rows), linux/arm64 in an OrbStack container (`golang:1.27.4-bookworm`), one fresh container and
one process per row, `--memory` equal to `--memory-swap` (no swap; every row had `Swap`/`SwapPss` 0 and no cgroup `max`/`oom` events). Re-derive with
`testdata/residentcharge-pss/run.sh --build` (from a committed HEAD) and then `run.sh idle 4`, `run.sh live16 16`, and so on; the rows append to
`$TMPDIR/rcpss/rows.jsonl`.

What is held: N real Go runs (the `residentheld` fixture, `HoldThenSleep`, 120 s sleep) on ONE wasmtime backend, admitted by a `ResidentSet` with a 1 GiB budget.
`idle` holds nothing (`mb=0`); `live16` holds 16 MiB of live, touched data. Pss is the test process's `Pss` from `/proc/self/smaps_rollup`, read after a warm-up run
and a GC (baseline) and again 700 ms after all N runs were admitted (`set.Len() == N` before and after). The charge is the set's summed charge.

| guest | N | Pss per run (MiB) | charge per run (MiB) | ΔPss total (MiB) | charge total (MiB) |
|---|---:|---:|---:|---:|---:|
| idle | 4 | 1.73, 1.69 | 4.75 | 6.9, 6.8 | 19.0 |
| idle | 16 | 1.31, 1.30 | 4.75 | 20.9, 20.9 | 76.0 |
| live16 | 4 | 18.07, 18.01 | 21.50 | 72.3, 72.0 | 86.0 |
| live16 | 16 | 17.62, 17.62 | 21.50 | 282.0, 281.9 | 344.0 |

The per-run slope between N = 4 and N = 16 (two reps each, all four pairings) removes any fixed cost:

| guest | Pss slope (MiB per run) | charge slope | charge − Pss |
|---|---:|---:|---:|
| idle | 1.16 to 1.18 | 4.75 | +3.58 |
| live16 | 17.47 to 17.49 | 21.50 | +4.02 |

Reading: at both counts and for both guests the summed charge is **above** the increase in Pss, by about 3.6 MiB per idle run and 4.0 MiB per run holding 16 MiB. The
difference between the two guests is 16.75 MiB charged against 16.3 MiB of Pss, so the charge tracks live data one for one. The surplus is linear memory the guest
grew and never touched (counted by `memory.size`, not by Pss), so the 1 MiB allowance is not what is covering the store and session here: the untouched pages are.

NOT measured by this PR, and not claimed by it: x86-64; a worker daemon (this PR's rows are the engine in a test process, so the worker's own baseline, threads of the HTTP server and
database pool are in no row; the owner-requested worker-daemon rows are the follow-up PR #5058, merged as `6c55fb3be302df9b85327a1a13259f37bcf80ab9`); a signal or promise wait on a real guest (those two are pinned by the sandwich test, not by Pss); runs after a guest has churned large objects;
N above 16. The runs are not released before the process exits, so release is not measured.

## Acceptance decision for the tracking bound (T2), and what the rows do and do not prove

The plan's T2 bound is a charge-minus-Pss slope of at most 4 MiB per run. The live16 slope is 4.02 MiB, 0.02 over; the idle slope is 3.58. **T2 therefore did not pass as written, and
this section is the explicit decision the plan requires for that case.** T1 (the safety criterion: the charge slope is not below the Pss slope for any pairing of reps) passed
for both guests, with a margin of 3.58 and 4.02 MiB per run.

Split of the live16 gap, from the slopes above: charge 21.50 = size 20.50 + allowance 1.00; size minus Pss is 20.50 − 17.48 = 3.02 MiB of linear memory the guest grew and never
touched, and the allowance is the other 1.00. The 4 MiB bound was 1 MiB plus *up to 3 MiB* of untouched memory; the measured untouched share is 3.02. So the overrun is 0.02 MiB
of a quantity counted by `memory.size` and not by Pss, not extra allowance and not a defect in the read.

Recommendation, not an acceptance by itself: **accept.** (The owner accepted this 4.02 MiB engine-process T2 deviation on 2026-12-14; see "Owner decisions" below.) The charge errs high, which is the safe direction; the allowance is not lowered to meet the bound
(lowering it is the flattering direction, and the plan forbids it); the bound's 3 MiB was an estimate from a 2.3 MiB probe, and the real figure is 3.02. If the owner declines, the
alternative is to leave the table's flat figure in place, which is charged 24 MiB against 17.5 MiB of Pss, a gap of 6.5 MiB, larger than this one.

**The engine-process proxy.** Every row above is the Pss of a test process running the engine, not of `cleat-worker`. The worker's own baseline, HTTP and database threads are in no row.
That is the part of the plan's worker-Pss proof this PR did not measure. The owner declined the engine-process proxy as the final proof and requested the real worker-daemon
measurement; that follow-up is PR #5058 (`docs/benchmarks/resident-daemon-pss/README.md`, merged as `6c55fb3be302df9b85327a1a13259f37bcf80ab9`). Its third campaign (2026-12-15, commit
`2c7a92e2`) measured the daemon: T1 (no under-charge) PASSED for both guests (idle charge 4.750 vs daemon Pss 2.201 MiB/run; live16 21.500 vs 17.672); T2 live16 charge minus
Pss in the daemon is 4.22 MiB (0.22 MiB over the 4 MiB bound; idle PASS at 3.02 MiB). A prior discarded campaign read 3.88 MiB for live16 and 3.42 for idle, and one campaign's
pairings differ by up to 0.78 MiB (live16) and 0.92 MiB (idle), so read T2 as at the bound, on either side of it. The daemon's per-run charge matched the engine-process rows
exactly (idle 4.75, live16 21.50 MiB).

## Owner decisions (recorded)

- **2026-12-14 — T2 engine-process deviation:** the live16 engine-process slope of 4.02 MiB per run against the 4 MiB tracking bound is accepted. The engine-process proxy is
  NOT accepted as the final worker-Pss proof; the owner requested bounded worker-daemon rows at stated hold counts. Recorded on PR #5025 and issue #4426.
- **2026-12-15 — worker-daemon measurement and T2 deviation:** the worker-daemon rows in PR #5058 meet the requested proof (T1 PASS for both guests); the owner accepts the
  worker-daemon live16 T2 gap of 4.22 MiB against the 4 MiB bound. The charge errs high (the safe direction), and the allowance is not lowered to meet the bound.
