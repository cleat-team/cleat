cleat#4187 latency benchmark and residency policy evidence

## Why this task exists

cleat#4187 follows #4162 (residency, ships in 0.6.0 with starting constants chosen from the stage-0
measurements, not tuned values). It asks for a latency benchmark across PostgreSQL, MySQL and SQL Server
for Go, Python and C# guests, and the measurements the residency policy is tuned from. The existing
PostgreSQL wake-latency study (`docs/benchmarks/wake-latency.md`, `testdata/wake-latency/`,
cleat#4885) covers one dialect and one workload; this task builds the fuller benchmark and publishes
measured rows with a tuning recommendation. Changing defaults is an owner decision after the numbers
exist, so this task does not change worker defaults.

## For this task

Read cleat#4187, `docs/design/resident-suspended-runs.md` in full (§4.3–4.9, §6, §9, §9a–9b),
`docs/benchmarks/wake-latency.md` and its harness, `docs/reference/worker-config.md` (the residency
flags), `docs/operations/tuning.md`, and the worker's claim/replay/finalize paths before planning.

- Benchmark on PostgreSQL, MySQL and SQL Server, for Go, Python and C# guests (use the guest toolchains
  the repo already provisions and declare `CLEAT_REQUIRE_TOOLCHAINS` where a test needs one):
  - latency from start to the first step, from signal to resume, and how late a timer fires;
  - the cost per wait broken out as claim, history load, instantiation, replay and finalize, as workflow
    length grows;
  - database queries per wait;
  - each measured with residency on and off (the defaults and the flags' range), so the gain is measured
    rather than assumed;
  - a comparison against an in-process durable-execution baseline on the same tasks, where practical.
- Measure or record wait-length inputs (hit rate of waits waking inside 10 s, 1 minute, 5 minutes) from
  real wait data where available; where unavailable, say UNMEASURED and the reason, never invent it.
- Write the note under `docs/benchmarks/` (measured/read/derived/UNMEASURED labels as the existing notes
  use; raw rows and the reproduction command committed), with a tuning recommendation only from the
  numbers: window multiplier/floor/cap, resident-count limit and memory budget, and whether timer
  wake-up without polling and the MySQL/SQL Server wake path are worth it. Do not change defaults; list
  the exact flags/values an owner would choose.
- Tests: harness correctness and its precondition gates (host-load/disk/DB readiness refuse rather than
  publish a non-qualifying row); repo guards for any new `testdata/` fixture or skip; no live-probe
  mutation of production files. Record mutants/red-before for the harness guards that can be falsified.
- If the full matrix is too large for one PR, state the measured subset and the split in the plan and
  PR body (do not publish a claim from a non-qualifying or single-dialect cell as the full matrix).
- **Not:** changing worker defaults or the residency policy code; the MySQL/SQL Server wake path
  implementation; #4162's design; other issues.

## Acceptance

- `Refs #4187` on own lines; `Closes nothing.`; READY PR; body with summary, measured rows and
  provenance, verification, Deviations (or none), Not done; changelog per repo policy (or
  `no-changelog: measurement` if only the note); trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
