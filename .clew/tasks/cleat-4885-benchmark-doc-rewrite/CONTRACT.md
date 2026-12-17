# Contract: cleat#4885 — rewrite docs/benchmarks/throughput.md to report the measured benchmarks (docs only)

The base is current `develop`. The PR targets `develop`. Read issue cleat#4885 in full, `docs/benchmarks/throughput.md`, `docs/benchmarks/step-throughput.md`, `docs/benchmarks/wake-latency.md` and their `testdata/step-throughput/README.md` / `testdata/wake-latency/README.md` before planning.

## Scope

- Rewrite `docs/benchmarks/throughput.md` as the issue's Phase 1 asks: plainly say the old laptop figures cannot support a public performance claim and absolute numbers need dedicated hardware (Phase 2, not done); summarize what the replacement measured with pointers to `step-throughput.md` and `wake-latency.md`; every quoted number carries the source doc's MEASURED/DERIVED/READ/UNMEASURED label and pointer; no invented numbers and no new benchmark run; remove or mark superseded the old sections; keep the limits (one shared machine, PostgreSQL 17, what was not measured).
- **Not:** the harnesses, the two new benchmark docs, product code, CI, Phase 2, or any public performance claim.

## Files

`docs/benchmarks/throughput.md` (plus `changelog.d/4885-*.md` or a `no-changelog:` line if the guard requires one). Nothing else without a recorded deviation.

## Tests and safety

- Docs only: no code change, no test or benchmark to run. Every number is cited from the two measured docs; a claim needing a run is UNMEASURED with what would settle it.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; never print/copy credentials.
- Reviewers read: every quoted number against its source doc, the labels, the Phase 2 statement, and that no stale claim survived.

## Other

- `Closes #4885` on its own line (say Phase 2 is not done in the body); READY PR; body with summary, files read, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
