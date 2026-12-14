# Residency eviction (cleat#4425): measure first, then decide

**Status:** decision memo. No eviction code is added and no default changes.
**Recommendation: do not build eviction now.** Build it only if X, below.

Labels: **MEASURED** = read from `testdata/wake-latency/arrival.jsonl` (2026-12-14, one 24 GiB
Apple M4 host, PostgreSQL 17 in a container, stock worker). **DERIVED** = arithmetic or simulation,
re-derived with `python3 testdata/wake-latency/loss.py --table`. **READ** = read from the code.
**UNMEASURED** = nothing here measures it.

## What was measured, and what was not

The question is how often a full memory budget refuses a wait at the 20% default. Two kinds of
evidence could answer it, and only one exists:

- A real worker's own `cleat_resident_refusals_total{reason="memory"}` beside
  `cleat_resident_memory_charged_bytes` and `cleat_resident_memory_budget_bytes` over a window.
  **UNMEASURED.** No window was available to this task (the dogfood worker is out of scope), so
  **there is no refusal rate for a real workload in this memo.**
- A synthetic open-loop harness, measured here. It offers Poisson arrivals of one held wait each
  (guest entry `HoldOnce`, fixed hold) at a chosen load rho = arrival rate x hold / C, where
  C = budget / 24 MiB (the Go charge). It reads the three metrics about once a second. The rate
  published is **memory refusals per wait attempt** in a window after warmup. A refused wait replays
  and asks again, so this is per attempt and says nothing about distinct runs.

The harness answers "what load makes the refusal frequent", not "how loaded are real workers".

## Measurement (MEASURED)

| cell | budget | C | hold | rho asked / achieved | window | attempts | memory refusals | refused % | Erlang B at achieved load | simulated 1-99% band | saturation probe |
|---|---|---:|---:|---|---:|---:|---:|---:|---:|---|---|
| A-default-90 | 20% default, 24 GiB host (5.15 GB) | 204 | 32 s | 0.90 / 0.90 | 239 s | 1369 | **0** | 0.00 | 0.95 | 0.00-3.33 | pass |
| A-default-110 | same | 204 | 32 s | 1.10 / 1.09 | 239 s | 1668 | 185 | 11.09 | 11.44 | 7.70-15.24 | pass |
| A-512-75 | 512 MiB | 21 | 8 s | 0.75 / 0.79 | 299 s | 617 | 25 | 4.05 | 5.57 | 1.69-10.15 | pass |
| A-512-110 | 512 MiB | 21 | 8 s | 1.10 / 1.10 | 299 s | 867 | 186 | 21.45 | 20.70 | 16.56-26.55 | pass |

- **Window:** warmup (64 s, or 16 s at 512 MiB) is discarded, then 240 s (300 s at 512 MiB).
- **Workload:** every wait is one Go run with a fixed hold, so the hold-time distribution is a point.
- **The refusal reason was always `memory`:** the checks after each cell found no other refusal
  reason and no eviction, every posted run was decided once, and the memory refusals equalled the
  runs the guest saw suspended. These are consistency checks, not proof of one decision per run.
- **The saturation probe** (after each cell, same worker) fills the set to exactly C, sends 10 more
  eligible waits, confirms from the database lease that all 10 parked, and requires exactly 10
  memory refusals. It passed on all four, so the **zero at A-default-90 is a measurement of a
  counter that counts**, not a counter that cannot.
- **Agreement with the model:** all four measured fractions sit inside the simulated band and near
  Erlang B, so the loss model is a fair description of this workload. The band at ρ 0.9 on C = 204
  runs 0-3.3%, so a measured 0 confirms "below about 3.3%" and nothing finer.
- **What the scrape can and cannot say:** one `/metrics` scrape is not one instant, so the window
  attempt count is an estimate; the bracket in the report ("tear range") widens it by a measured
  allowance. At these sizes it moves the rate by well under a percentage point.
- **A harness failure is kept in the file:** the first `A-default-110` row failed with an API
  rate-limit (HTTP 429) on the probe's burst of starts. Its window numbers were already identical
  to the rerun's (same seeded schedule). The driver now backs off on 429 and the cell was rerun.

### What load would have to exist to see a refusal at the default

On a 24 GiB host (C = 204 Go runs), **DERIVED**: Erlang B stays under 1% up to about 90% of the
ceiling and reaches 5% at about 99%. In plain terms a refusal needs the **number of waits due
within the window at once to be near the ceiling** of 204 (about 83 for C# at 59 MiB, about 447 for
Python at 11 MiB). Smaller workers reach that load sooner: at 8 GiB (C = 68) 4% at ρ 0.9, at 2 GiB
(C = 17) 12% at ρ 0.9. So **refusal is rare on a large worker below the ceiling and frequent on a
small one near it, and the harness cannot say which a deployment is.**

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
- Eviction does not remove a suspension, it moves it to a different run: the run evicted replays
  later instead of the newcomer replaying now, so the saving is the replay cost of the difference
  in wake distance, not "one refusal avoided".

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

The safe direction of every error is "suspend", which is today's behaviour, so none of these loses
a run; the cost is a wrong metric or a double count.

## Recommendation

**Do not build eviction now.**

- At the 20% default on a 24 GiB worker, measured refusals were 0 at 90% of the ceiling and 11% at
  110%. Below the ceiling the budget does not refuse, and above it a fixed-hold workload gains
  nothing from eviction.
- The only case where the model says eviction is material is a **small worker near its ceiling
  with spread wait durations**. That is not measured, so it is not a reason to build.
- A cheaper first move for a worker that does hit the ceiling is a bigger budget or a lower charge,
  which carry none of the races.

**Build only if** a real worker, over a window of at least a day, shows memory refusals above 5% of
the waits that reached the budget check (`parks + held + memory + code` attempts) **and** the held
waits' durations are spread (the `duration_ms` in the sleep events), **and** raising the budget is
not available. The simulation says such a case can reduce suspensions by a quarter or more; the
thing to prove first is that the case exists.

**Follow-up:** this memo does not file one. The refusal is not shown to be frequent and material on
a real worker, which is the condition in the task for filing. The measurement a follow-up would
need is the real-worker window above; the coordinator can file it.

## Not measured, and why

- A real worker's refusal share (no window available; dogfood is out of scope).
- Mixed languages (every run here is Go at 24 MiB), and spread wait durations (every hold here is
  fixed).
- Distinct refused runs (the worker emits no per-decision run id).
- Another host or worker memory size: C = 204 is this 24 GiB host's 20% share.
