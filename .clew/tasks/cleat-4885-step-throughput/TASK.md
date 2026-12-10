cleat#4885: measure step throughput end to end — one WASM guest's durable-call loop through a stock worker on PostgreSQL, with the numbers that make it honest

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task adds `docs/benchmarks/step-throughput.md` (or a clearly-marked section appended to `docs/benchmarks/throughput.md`), its harness under `testdata/step-throughput/` (guest source, a run script or Makefile target, and the raw rows it records), and nothing else: no engine, worker, SDK or store change. If an open pull request touches `docs/benchmarks/` or the Makefile when you start, stop and say so.**

## Why this task exists

`docs/benchmarks/throughput.md` measures the in-process ceiling and disclaims what it cannot see: with a real worker, a real `.wasm` guest and PostgreSQL in the path, the number is different. The owner asked for the cheap subset of #4885 that tells the truth end to end — **steps per second through the whole stack**, with the per-step distribution and the bottleneck named — before anyone quotes a throughput figure (milestone 0.8.0; this task does not set milestones).

**READ at your head, and quote what you find:** `docs/benchmarks/throughput.md`'s opening (what it measures and disclaims) and its method; the `step testdata` bench precedent (`docs/benchmarks/csharp-gc-options.md`, `testdata/heldmem-gc/` — its README, harness and raw rows); the worker's default settings (`cmd/cleat-worker`'s flags and defaults, and `deploy/compose.yaml`'s worker settings — use the worker's own defaults, not the box's overrides); the guest SDK's cheapest durable call and what it writes (the event-history INSERT is the expected store dominator — find it and name it); how a guest is built (the wasip1 target the repo uses) and how a workflow is started against a worker with PostgreSQL.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4885` on a line of its own, whose body says "Closes nothing."**

1. **The workload**: one WASM guest running a **durable-call-only loop** — no network, no LLM, no timers — through a **real stock worker** against **PostgreSQL 17** at the worker's **default settings**. Name the durable call (a `cleat_call`/event-history write or whatever the SDK's cheapest durable step is), why it is the cheapest honest step, and what it writes. Commit the guest source; state whether a built `.wasm` is committed or built by the target (and how).
2. **The measurement**: **steps completed ÷ wall-clock seconds** over a fixed count or duration; the **per-step p50 and max** (from the guest's own timestamps, or the worker's, whichever you can defend); **worker CPU** during the run (ps/cgroup sampling, method named). Exclude worker and database startup from the timed window — say exactly what starts and stops the clock.
3. **The honesty block**: Mac model and chip, macOS, Go, Postgres, wasmtime versions; the guest's commit; **what bounds the number** — if the loop is limited by the driver/client rather than the engine, say so; if the store dominates, name the query (the event-history INSERT is the first suspect) and show its share if you can measure it. Every number labeled **MEASURED on this machine**, explicitly not a public performance claim.
4. **Reproduce**: the exact commands (a Makefile target or script), the container(s) it starts and removes (its own only), and the raw rows committed beside the doc. A reader must be able to rerun it from the doc alone and land within a stated tolerance (name the tolerance).
5. **What it does not measure**, in the doc: wake latency p50/p99, parked-run capacity, other dialects, cloud hardware, any engine change — those stay with #4885.

**Not for this task:** any engine, worker, SDK or store change; other dialects; wake latency; parked-run capacity; cloud hardware; a public performance claim.

## Acceptance

- The doc with every number visible and labeled; the raw rows; the exact commands; the bottleneck stated with evidence or UNMEASURED.
- `make`/script runs clean from a fresh shell; containers removed; every wait bounded; only processes it started are killed.
- Every claim READ / MEASURED / UNMEASURED (a benchmark measurement is MEASURED only on the machine it ran on).
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
