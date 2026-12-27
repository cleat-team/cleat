# Residency eviction (cleat#4425): measure first, then decide

**Status:** decision memo. No eviction code is added and no default changes.
**Recommendation: do not build eviction now.** Build it only if X, below.

Labels: **MEASURED** = read from `testdata/wake-latency/arrival.jsonl` (2026-12-14, one 24 GiB
Apple M4 host, PostgreSQL 17 in a container). The worker is the repository's own build with no
code change, but every row records `vcs_modified: true` at `6bb0c9b5`; the likely cause is the
uncommitted `testdata/` harness files present when the binary was built (not verified, and
`harness_dirty` is empty at measurement time). Both default-budget cells ran with the one
non-default flag `--resident-window-floor 40s` (see below). **DERIVED** = arithmetic or simulation,
re-derived with `python3 testdata/wake-latency/loss.py --table`. **READ** = read from the code.
**UNMEASURED** = nothing here measures it.

## What was measured, and what was not

The question is how often a full memory budget refuses a wait at the 20% default. Two kinds of
evidence could answer it, and only one exists:

- A real worker's own `cleat_resident_refusals_total{reason="memory"}` beside
  `cleat_resident_memory_charged_bytes` and `cleat_resident_memory_budget_bytes` over a window.
  **UNMEASURED.** No production metrics window was available to this task, so
  **there is no refusal rate for a real workload in this memo.**
- A synthetic open-loop harness, measured here. It offers Poisson arrivals of one held wait each
  (guest entry `HoldOnce`, fixed hold) at a chosen load rho = arrival rate x hold / C, where
  C = budget / 24 MiB (the Go charge). It reads the three metrics about once a second. The rate
  published is **memory refusals per wait attempt** in a window after warmup. A refused wait replays
  and asks again, so this is per attempt and says nothing about distinct runs.
- Two things are called a window below. The **measurement window** is the span after warmup over
  which counters are differenced. The **residency window** is the engine's rule that only a wait
  due within a floor of seconds is held in memory at all (default 10 s, `--resident-window-floor`).

The harness answers "what load makes the refusal frequent", not "how loaded are real workers".

## Measurement (MEASURED)

| cell | budget | C | hold | rho asked / achieved | window | attempts | memory refusals | refused % | Erlang B at achieved load | simulated 1-99% band | saturation probe |
|---|---|---:|---:|---|---:|---:|---:|---:|---:|---|---|
| A-default-90 | 20% default, 24 GiB host (5.15 GB) | 204 | 32 s | 0.90 / 0.90 | 239 s | 1369 | **0** | 0.00 | 0.95 | 0.00-3.33 | pass |
| A-default-110 | same | 204 | 32 s | 1.10 / 1.09 | 239 s | 1668 | 185 | 11.09 | 11.44 | 7.70-15.24 | pass |
| A-512-75 | 512 MiB | 21 | 8 s | 0.75 / 0.79 | 299 s | 617 | 25 | 4.05 | 5.57 | 1.69-10.15 | pass |
| A-512-110 | 512 MiB | 21 | 8 s | 1.10 / 1.10 | 299 s | 867 | 186 | 21.45 | 20.70 | 16.56-26.55 | pass |

- **Measurement window:** warmup (64 s, or 16 s at 512 MiB) is discarded, then 240 s (300 s at 512 MiB).
- **Deviation from the default, `A-default-*` only:** a 32 s hold is longer than the default
  residency window of 10 s and a stock worker would refuse it as `window` before it reached the
  memory check, so these two cells ran with `--resident-window-floor 40s`. The flag does not change
  the budget, and Erlang B depends only on arrival rate x hold, so the measured fractions stand; but
  these cells are not a stock worker's behaviour. The `A-512-*` cells use the default residency
  window (8 s holds).
- **Workload:** every wait is one Go run with a fixed hold, so the hold-time distribution is a point.
- **The refusal reason was always `memory`:** the checks after each cell found no other refusal
  reason and no eviction, every posted run was decided once, and the memory refusals equalled the
  runs the guest saw suspended. These are consistency checks, not proof of one decision per run.
- **The saturation probe** (after each cell, same worker) fills the set to exactly C, sends 10 more
  eligible waits, confirms from the database lease that all 10 parked, and requires exactly 10
  memory refusals. It passed on all four, so the **zero at A-default-90 is a measurement of a
  counter that counts**, not a counter that cannot.
- **Agreement with the model:** all four measured fractions sit inside the simulated band and near
  Erlang B, so the loss model is a fair description of this workload. The band is the spread of
  *individual simulated windows* at one load and capacity, not a confidence bound on the true rate.
  The model predicts a nonzero 0.95% at the achieved load for A-default-90, so the single observed
  0 of 1369 is one window **consistent with** that prediction; it does not show the rate is zero
  and says nothing finer. Average offered load (rho) is also not instantaneous occupancy:
  refusals happen when occupancy touches C, which a rho below 1 reaches at times.
- **What the scrape can and cannot say:** one `/metrics` scrape is not one instant, so the window
  attempt count is an estimate; the bracket in the report ("tear range") widens it by a measured
  allowance. At these sizes it moves the rate by well under a percentage point.
- **A harness failure is kept in the file:** the first `A-default-110` row failed with an API
  rate-limit (HTTP 429) on the probe's burst of starts. Its measurement-window numbers
  matched the rerun's (same seeded schedule): 185 refusals, 2133 posted, 236 suspended, and 1666
  attempts against 1668 (within 2, from scrape timing). The driver now backs off on 429 and the cell was rerun.

### What load would have to exist to see a refusal at the default

On a 24 GiB host (C = 204 Go runs), **DERIVED**: Erlang B is about 1% at 90% of the ceiling and
reaches about 5% at 99%. In plain terms a refusal needs the **number of waits held at once to be
near the ceiling** of 204 (about 144 whole runs for C# at 34 MiB, about 447 for Python at 11 MiB).

At the **default residency window of 10 s**, only waits due within 10 s are held, so holds are at
most 10 s. Mean offered load is arrival rate x mean hold, so a mean load equal to C = 204 is
204 / 10 = 20.4 holdable waits arriving per second; the model's 1% refusal level (ρ about 0.9) is
therefore about 18.4 waits/s at 10 s holds. The 32 s cells above ran at about 5.7 and 7.0 waits
per second because the floor was raised to 40 s: at equal offered load, a 10 s hold needs 3.2
times the arrival rate of a 32 s hold, so at any given arrival rate a refusal at the default is
rarer than the measured rows suggest. These are mean-load figures: 1% is the share of arrivals
that find the set full, and a burst of arrivals can fill all 204 slots at a lower average rate, so
the mean load is not a hard threshold. Smaller workers reach that load sooner: at 8 GiB (C = 68)
4% at ρ 0.9, at 2 GiB (C = 17) 12% at ρ 0.9. So **refusal is rare on a large worker below the
ceiling and frequent on a small one near it, and the harness cannot say which a deployment is.**

## What eviction would buy (DERIVED, simulation)

`loss.py --table`: refuse versus "evict the held run that wakes furthest away if it wakes later
than the newcomer" (the #4425 rule), same Poisson arrivals, mean hold 5 s, 6 seeds.

- **Fixed holds (this harness's workload): eviction changes nothing.** A newcomer's wake is never
  earlier than every held run's, so no victim exists. At the default budget under the measured
  workload, eviction would have prevented **0** of the 185 refusals at ρ 1.1.
- **Spread holds:** uniform 0.2-1.8 x mean cuts suspensions by about 12-14% at ρ 0.9 and 28% at ρ
  1.1 for C = 204; an exponential-like mix (truncated at 20 s) cuts them by 30-36% at ρ 0.9 and 56%
  at ρ 1.1. At ρ 0.75 the exponential cut is 23-28% for C of 8-34 and 13% at C = 68, and the
  absolute number is small.
- Eviction substitutes one suspension for another at the instant the set is full: the newcomer is
  admitted and the held run that wakes furthest away is suspended in its place. The simulator
  counts each eviction as a suspension just as it counts a refusal (`loss.py` `r3`), so the
  immediate substitution is not where the reductions above come from. They come later: the
  admitted newcomer wakes earlier than the victim (a victim is chosen only when it wakes later,
  `loss.py` `simulate`), so its slot frees sooner, the set drains earlier, and fewer later arrivals
  find it full. The simulator reports that net change in suspensions (refusals + evictions) over a
  run. It models no replay cost, so the replay-cost difference between the victim replaying later
  and the newcomer replaying now is **UNMEASURED**.

So eviction can only help if real waits have **widely spread durations** and the set sits **near
its ceiling**. This memo has measured neither on a real worker.

## The races eviction must prove (READ, `engine/resident.go`)

The issue names three; there is a fourth the memo adds.

1. **The victim's own wake.** The hold ends on a timer, the run's context, or the `evict` channel
   (`select` near `:540`). An eviction that arrives as the deadline fires must end the hold exactly
   once, as one park outcome, with the wake gate still deciding whether the run resumes.
2. **A cancel.** A run cancelled while chosen as a victim must end as cancelled, not as an evicted
   park, and its charge must come down once.
3. **A terminate.** Same shape, through the store-assignment re-check at the wake gate, which must
   still win over a suspension decided under the set's lock.
4. **(Added) accounting.** Bytes and the runs gauge are lowered when the hold ends, not when the
   victim is chosen, so two newcomers must not pick the same victim and one newcomer must not be
   admitted against bytes that are still charged.

An error toward "suspend" is today's behaviour and loses no run; its cost is a wrong metric or a
double count. An error the other way is worse: a newcomer admitted against bytes still charged is
a real overcommit of the memory budget, and that is what an eviction must prove it cannot do.

## Recommendation

**Do not build eviction now.**

- At the 20% default budget on a 24 GiB worker (with the 40 s residency floor above), measured
  refusals were 0 of 1369 attempts at ρ 0.90 (consistent with the model's ~1%) and 11% at ρ 1.1. A
  fixed-hold workload gains nothing from eviction at any load.
- The model says eviction is material only with **spread wait durations near the ceiling**, at any
  worker size: 28% and 56% fewer suspensions at ρ 1.1 on C = 204. Whether that matters is the
  absolute number of suspensions saved for the real hold distribution, which is not measured, so it
  is not a reason to build.
- A cheaper first move for a worker that does hit the ceiling is a bigger budget or a lower charge,
  which carry none of the races.

**Build only if** a real worker, over a metrics window of at least a day, shows memory refusals
that are material in absolute terms (a refusal share of the waits that reached the budget check,
`parks + held + memory + code` attempts, and a count of replays that cost something) **and** the
held waits' durations are measured as spread (`cleat_resident_hold_duration_seconds`; on the worker path a sleep records no event, so there is no `duration_ms` to read, `engine/durablecalls.go` `DurableSleep`), **and**
raising the budget is not available. Then replay the measured duration distribution through
`loss.py` at that worker's C to get the absolute suspensions saved (this needs `loss.py` extended:
`draw` today offers only its three built-in distributions, fixed, uniform and exp), and build only
if that is worth the four races above. The thing to prove first is that the case exists.

**Follow-up:** this memo does not file one. The refusal is not shown to be frequent and material on
a real worker, which is the condition for filing. A follow-up issue is needed to obtain the
real-worker metrics window above.

## Collecting the data window (cleat#5049)

Instrumentation only: this section says which series an operator reads, on any real worker, to obtain the window the "Build only if" paragraph asks for. It adds no policy and
changes no admission or refusal behaviour. Labels: **READ** = from the code at the commit that added it; **UNMEASURED** = no real worker has run this window, so every query below is
unrun against a real scrape (the three new series are exercised by unit tests on a fake clock only).

**Method.** One worker, residency on, at least one day, a stated scrape interval. Record with the window every `--resident-*` flag (`--resident-max-runs`,
`--resident-memory-percent`, `--resident-memory-budget-mb`, `--resident-window-floor`, `--resident-window-cap`, `--resident-replay-multiplier`, `--resident-replay-fixed`,
`--resident-replay-per-event`) and `--wasm-wall-clock-ceiling`: the floor, cap and multiplier export no series and decide which waits are held at all. `<W>` below is the window, `1d` for a day.

**Preconditions. A window that fails one is reported UNMEASURED with the reason, never as 0:**

- Residency on throughout: `min_over_time(cleat_resident_memory_budget_bytes[<W>])` is present and above 0. A worker with residency off exports no residency series, so an empty result is not "0 refusals".
- No restart: `sum(resets(cleat_resident_parks_total[<W>])) + sum(resets(cleat_resident_refusals_total[<W>])) == 0`.
- Coverage: `count_over_time(cleat_resident_memory_budget_bytes[<W>])` samples, times the scrape interval in seconds, is at least 82800 (23 h). At a 30 s interval that is at least 2760 samples; report the covered hours.
- A zero denominator is UNMEASURED, not a 0% share.

| # | #5049 item | series and query | status |
|---|---|---|---|
| 1a | memory refusals, absolute | `sum(increase(cleat_resident_refusals_total{reason="memory"}[<W>]))` | answerable before this change |
| 1b | share of attempts that reached the budget check | the query above divided by `sum(increase(cleat_resident_parks_total[<W>])) + sum(increase(cleat_resident_refusals_total{reason=~"memory\|code"}[<W>]))` | answerable before this change |
| 2 | occupancy | `max_over_time((cleat_resident_memory_charged_bytes / cleat_resident_memory_budget_bytes)[<W>:])`, `quantile_over_time(0.95, (cleat_resident_memory_charged_bytes / cleat_resident_memory_budget_bytes)[<W>:])`, time near the ceiling `avg_over_time((cleat_resident_memory_charged_bytes / cleat_resident_memory_budget_bytes >= bool 0.9)[<W>:30s])`, and `max_over_time(cleat_resident_runs[<W>])` against `--resident-max-runs` | answerable before this change, as sampled |
| 3 | held-wait duration spread | `sum by (le, kind, outcome) (increase(cleat_resident_hold_duration_seconds_bucket{outcome=~"deadline\|woke\|update"}[<W>]))` (the bucket counts `loss.py` needs) and `histogram_quantile(0.5\|0.9\|0.99, <that>)` | **new** |
| 4 | replay cost | events per refusal `increase(cleat_resident_refused_history_events_total{reason="memory"}[<W>]) / increase(cleat_resident_refusals_total{reason="memory"}[<W>])`, and for evictions `increase(cleat_resident_evicted_history_events_total[<W>]) / increase(cleat_resident_evictions_total[<W>])` | **new**, an estimate input |
| 4b | distinct refused runs | none | cannot be had with bounded labels |

Notes per row:

- **1b.** The admission switch tests draining, then count, then memory, then code, so a wait reached the budget check if it was refused for `memory` or `code` or was admitted (READ, `ResidentRun.Wait` in `engine/resident.go`). A park is counted when the hold ENDS, so a hold open at the window's end is missing and one admitted before its start but ended inside it is extra: each edge errs by at most `cleat_resident_runs` at that instant.
- **2.** Sampled by scrapes: a peak between two scrapes is invisible (UNMEASURED by design). `--resident-max-runs` is not exported; read it from the worker's configuration.
- **3.** Only HELD waits are in it: a refused wait's duration is not observed. It is observed from admission to the end of the hold, before the worker's wake gate, with the set's own clock. `outcome="deadline"` holds equal the wait's remaining time at admission; `evicted`, `cancelled` and `recheck_failed` are truncated, so they are excluded from the spread (read them separately with `outcome=~"evicted|cancelled|recheck_failed"` for how early holds end). The quantiles pool the `deadline`, `woke` and `update` outcomes of one `kind`; group by `outcome` too to separate them. The top finite bucket is 3600 s: a `--resident-window-cap` above an hour saturates, and a quantile that falls in `+Inf` reads 3600. The series appears on the first hold (a histogram cannot start at 0): `increase(cleat_resident_parks_total[<W>]) == 0` means no holds, and parks above 0 with the histogram absent is UNMEASURED (an older worker, or an exporter fault).
- **4.** `EventCount` is the run's history length when it was claimed, so the counters are a lower bound on what the replay re-reads: events the run appended in that segment before the refusal are not counted. Estimated replay seconds are refusals times `--resident-replay-fixed` (measured 0.44 to 0.67 s for a minimal guest) plus events times `--resident-replay-per-event` (default 0, UNMEASURED). It is an **estimate**: `cleat_replay_duration_seconds` has no cause label and the replay happens on a later claim, possibly on another worker, so the replay actually spent after a refusal is not attributed. Each refusal causes at most one replay (a refusal suspends the run), so refusals bound the replays it caused. Replays after a `recheck_failed` hold (`cleat_resident_parks_total{outcome="recheck_failed"}`) or a wake-gate error are outside these counters. A NaN from the ratio is a zero denominator: UNMEASURED.
- **4b.** A run is refused once per segment, but whether the same run is refused again on its next claim needs either a per-run label (unbounded) or state that survives a suspension whose next claim may be on another worker. Neither is added. What would settle it is a persisted per-refusal marker in the store, a schema change; it is not in this change.

## Not measured, and why

- A real worker's refusal share (no production metrics window was available).
- Mixed languages (every run here is Go at 24 MiB), and spread wait durations (every hold here is
  fixed).
- Distinct refused runs (the worker emits no per-decision run id).
- Replay-cost savings from eviction: the simulator counts suspensions only; it does not model
  replay duration or cost.
- Another host or worker memory size: C = 204 is this 24 GiB host's 20% share.
