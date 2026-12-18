**Parent:** cleat-4187-latency-benchmark

## Scope
Per-cell breakdown from existing instruments, harness-side only, on the dialect harness from the first child and the C# guest from the second:
- claim: cleat_claim_latency_seconds (+ cleat_dispatch_latency_seconds per run), with --concurrency 1 so one claimed run per batch; attribution unambiguous.
- wasm load: cleat_wasm_load_latency_seconds.
- instantiation: Go core-module only, from the TIMING-WASMTIME line (engine/backend_wasmtime.go:1287-1296) read with CLEAT_DEBUG_TIMING=1 set on the spawned worker by the harness. Python/C# component instantiation: UNMEASURED (no component-path instrument) - label it so in every cell.
- replay: cleat_replay_duration_seconds for suspended segments; replay_ms where the segment completed.
- finalize: cleat_db_query_latency_seconds{operation="finalize"}.
- history load: UNMEASURED on the worker path in every cell (no duration instrument anywhere; only the count at cmd/cleat-worker/setup.go:4683). Store-side proxy: extend benchmarks/db_bench_test.go BenchmarkEventHistorySelect (:291-351) from a fixed 10,000 events to several event counts matching the K depths, PostgreSQL only; MySQL/MSSQL store-level history cost UNMEASURED with the reason.
- Deliverable: the coverage matrix Go/Python/C# x postgres/mysql/mssql with measured/derived/UNMEASURED per component per cell, raw JSONL under docs/benchmarks/resident-latency/raw/, and a method note stating exactly which instrument produced each number.

## Measurement protocol (rules 1-4)
- Reuse the harness and the previous children's rows where the log/metrics side already covers them; delta only.
- Estimate with derivation: reduced matrix for the split (attribution needs single-run cells, not separation statistics): K = 0 and 100 only, fewer reps than the latency campaign. 6-9 language x dialect cells x 5-15 min each ~= 1.5-2.5 h measurement (ASSUMPTION: per-cell time scales with reps; the merged campaign's 2042 s per language x dialect is the upper bound). Instrument parsing + the db_bench extension: ~half a session. Say measured vs assumed.
- Pre-registered sacrifice order: Go cells first (every instrument exists for them), then Python, then C#; at T+2h behind -> drop a dialect's breakdown to UNMEASURED (label it) rather than publishing a thinner split; NEVER publish a residual (end-to-end minus measured parts) labelled MEASURED. The end-to-end history row from the previous children is never relabelled as a breakdown.
- Gate: the results PR merges only with at least one real breakdown cell (Go on PostgreSQL: claim, wasm load, instantiation, replay, finalize each from its named instrument, end to end). Log parsing on an old run does not count.

## Gates and tests
- Known-positive for the metrics scrape before any row: a run with a known number of claims must yield that number of claim observations at --concurrency 1; a cell with zero observations is UNMEASURED, not zero.
- Unit tests for the log/metrics parser (residency_bench_units_test.go pattern); go vet -tags 'chaos bench' green; db_bench extension is a normal go test build (benchmarks/ is a covered package).
- Mutate every new guard (parser mis-parses -> the known-positive must go red; restore verified by content; green after).
- CGO on. NO production code changes: cmd/cleat-worker/, engine/ are read-only for this child. If an instrument turns out to be missing, the cell is UNMEASURED with the reason - never an edit to production files.

## Host hygiene
$CLEW_SESSION containers, ephemeral ports, docker rm -f -v on every exit path, low-disk marker, no go clean, no credentials.

## Files
tests/chaos/ (parser + breakdown plumbing + units + README), benchmarks/db_bench_test.go, docs/benchmarks/resident-latency/raw/.

## PR
Refs #4187 on its own line; Closes nothing.; READY PR; body with summary, the coverage matrix, provenance, verification, Deviations (tests/chaos/ + benchmarks/ additions to the parent Files list; Option B decision recorded), Not done; no-changelog: measurement; trailers contiguous and last; merge by the agent.

## Not done
Any production-code instrumentation (Option A is named in the note as the follow-up, not built here); the note and tuning recommendation; default changes.