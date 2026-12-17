# Cleat Engine Throughput Benchmarks

The May 2026 laptop figures cannot support a public performance claim. The
[legacy report](https://github.com/cleat-team/cleat/blob/103344f42ce05d5e4308387130be7ac903c57c60/docs/benchmarks/throughput.md)
covered separate in-process Go, WASM compilation and payload, and local
database microbenchmarks. The reports below supersede it as the source for worker
performance measurements. The pre-rewrite report's "one laptop" scope, its "cost
of calling a Go function" note, its "What a replacement benchmark has to do"
item 4, and its PostgreSQL table (1,092 events/s for a batch of 1) — quoted in
[step-throughput.md](step-throughput.md) — live in that pinned legacy revision,
not on this page.

**MEASURED** The replacement campaigns ran on one shared Mac with Go WASM
guests, a native `cleat-worker`, and PostgreSQL 17 in OrbStack. The reports
record the hardware, software, worker settings, and host load for each
campaign. [Step throughput configuration](step-throughput.md#3-the-honesty-block),
[wake and capacity configuration](wake-latency.md#machine-and-workload).

Absolute performance numbers need a repeat on dedicated hardware with the
machine and settings recorded. Phase 2 remains **UNMEASURED**.
[Benchmark issue](https://github.com/cleat-team/cleat/issues/4885),
[dedicated-host follow-up](wake-latency.md#scope).

## Durable step throughput

**READ** A Go WASM guest makes serial `SideEffect` calls through a stock worker
and waits for each durable PostgreSQL flush. The guest clock starts at workflow
creation, so the first gap includes dispatch and WASM instantiation. The
guest window excludes the final step's own cost.
[Workload and guest clock](step-throughput.md#2-the-workload-read).

**MEASURED** The headline reports the serial rate for a single run below the
adaptive batch threshold, distributions of guest-observed gaps, separate
timings from the start request to the first poll reporting completion, and
worker and database container CPU samples.
[Step throughput results](step-throughput.md#41-the-headline-15-runs-three-invocations).

## Wake latency

**MEASURED** The wake campaign timed signal and timer wakes for held and parked
runs, plus new starts, both with and without competing compute runs from the
driver. The host was shared in both cases. The results include sample counts,
medians, tail percentiles, and maxima.
[Workload and load definitions](wake-latency.md#machine-and-workload),
[wake latency results](wake-latency.md#results).

**READ** The first recorded side effect after a start or wake serves as a
proxy for the first guest instruction. Signal and start latencies use POST
send time, with the response bounding acceptance. The exact database
acceptance instant is **UNMEASURED** within that bracket. Timer latencies use
the due time. Parked wakes include claim, history load, and replay, and the
percentiles pool different history lengths.
[Wake interval](wake-latency.md#wake-interval).

## Held-run capacity

**MEASURED** The capacity cells sampled short resident holds, admission
refusals, charged bytes, worker RSS, threads, goroutines, and database
activity. At the default plateau, the residency charge budget limited
admission and the worker completed a Quick probe.
[Capacity results](wake-latency.md#results).

**READ** Quick records a side effect and exits before residency admission.
The probe checks whether the worker can still claim and execute new work at
the residency charge limit. Hard RSS pressure requires its own test.
[Capacity method](wake-latency.md#capacity),
[hard RSS follow-up](wake-latency.md#scope).

## Open measurements

- **UNMEASURED** Multi-run step scaling and the source of the remaining flush
  time. Scaling needs controlled concurrency runs. Attributing the flush
  time needs serving-backend CPU, wait-event and WAL measurements.
  [Step throughput follow-ups](step-throughput.md#8-what-was-not-run-unmeasured-and-the-command-that-would-measure-it).
- **UNMEASURED** Long-suspended population capacity and wake storms. Measure
  resource use with an increasing population of long-suspended runs and
  measure wake latency and resource use when a cohort becomes runnable
  together. [Benchmark issue](https://github.com/cleat-team/cleat/issues/4885).
- **UNMEASURED** Hard RSS pressure that blocks new work, and wake behavior
  on MySQL and SQL Server. These need a hard-limit cell with a blocked
  new-work probe and backend-specific polling controls, respectively.
  [Wake and capacity follow-ups](wake-latency.md#scope).
- **UNMEASURED** Standalone event-history SELECT throughput. The legacy
  benchmark failed to resolve the schema. The wake campaign's marker reads
  and parked replay have different endpoints. A successful run of the
  standalone PostgreSQL history SELECT benchmark with verified schema
  resolution, recorded settings, and retained raw rows would establish
  this result. [Benchmark issue](https://github.com/cleat-team/cleat/issues/4885),
  [wake interval](wake-latency.md#wake-interval).

## Raw data and reproduction

The reports link to committed raw rows and give commands to reproduce the
tables and rerun the workloads. The headline results use accepted benchmark
runs. The reports identify smoke checks, diagnostics, and rejected trials.
[Step throughput reproduction](step-throughput.md#7-reproduce),
[wake and capacity reproduction](wake-latency.md#reproduce).
