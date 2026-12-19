**Parent:** cleat-4187-latency-benchmark

serial-after: cleat-4187-per-wait-breakdown

**Coordinator amendments (2026-12-19, after the round-3 plan review):** the three deviations the plan
requested are accepted and the contract amended to the tree: (1) instantiation is UNMEASURED in every
cell — the Go wasip1 branch returns at `engine/backend_wasmtime.go:1219` before the `TIMING-WASMTIME`
print (`:1286-1296`) and the component path returns at `:930` with no timing, and no production edit is
allowed; `CLEAT_DEBUG_TIMING` is not set. (2) Claim attribution is gated, not assumed: `Δcount == 1`
across S0→S1 **and** the run's `claimed workflow` line. (3) The store-side history proxy times the
real `WorkflowStore.LoadEventHistory(ctx, runID)` through each dialect's store factory while the run
is parked, on all three dialects, at several event counts; `benchmarks/db_bench_test.go` cannot run as
written (its hand-rolled table lacks `tenant_id`/`payload`/`pending`) and is not extended. The method
note is `docs/benchmarks/resident-latency-breakdown.md`; the residency-flag reading is the on/off arms
(`README:285`), not a value sweep.

This is the redraft after the round-3 plan review impasse (2 BLOCKER: `artifacts/plan.md` was a 3-byte
truncated write, third round with no plan text; 1 SHOULD_FIX). The contract text is the amended one
(commits 460026e7) accepting the three deviations the plan requested. Write the plan from a complete
local draft and read `artifacts/plan.md` back (wc -c, head, tail) before submitting.

## Scope
Per-cell breakdown from existing instruments, harness-side only, on the dialect harness from the first child and the C# guest from the second:
- claim: cleat_claim_latency_seconds (+ cleat_dispatch_latency_seconds per run), with --concurrency 1 so one claimed run per batch; attribution gated: Δcount == 1 across S0→S1 **and** the run's unconditional `claimed workflow` line.
- wasm load: cleat_wasm_load_latency_seconds.
- instantiation: UNMEASURED in every cell, Go and components: the Go wasip1 branch returns at engine/backend_wasmtime.go:1219 before the TIMING-WASMTIME print at :1286-1296 and the component path returns at :930 with no timing; no production edit is allowed, so label it UNMEASURED with that reason in every cell. CLEAT_DEBUG_TIMING is not set (buys nothing reachable and contaminates the published rows).
- replay: cleat_replay_duration_seconds for suspended segments; replay_ms where the segment completed.
- finalize: cleat_db_query_latency_seconds{operation="finalize"}.
- history load: UNMEASURED on the worker path in every cell (no duration instrument anywhere; only the count at cmd/cleat-worker/setup.go:4683). Store-side proxy: time the real WorkflowStore.LoadEventHistory(ctx, runID) through each dialect's store factory while the run is parked, on all three dialects (PostgreSQL, MySQL, SQL Server), at several event counts matching the K depths. benchmarks/db_bench_test.go cannot run as written (its hand-rolled table lacks tenant_id/payload/pending) and is not extended; the worker-path history load stays UNMEASURED with the reason.
- Deliverable: the coverage matrix Go/Python/C# x postgres/mysql/mssql with measured/derived/UNMEASURED per component per cell, raw JSONL under docs/benchmarks/resident-latency/raw/, and a method note stating exactly which instrument produced each number.

## Measurement protocol (rules 1-4)
- Reuse the harness and the previous children's rows where the log/metrics side already covers them; delta only.
- Estimate with derivation: reduced matrix for the split (attribution needs single-run cells, not separation statistics): K = 0 and 100 only, fewer reps than the latency campaign. 6-9 language x dialect cells x 5-15 min each ~= 1.5-2.5 h measurement (ASSUMPTION: per-cell time scales with reps; the merged campaign's 2042 s per language x dialect is the upper bound). Instrument parsing + the db_bench extension: ~half a session. Say measured vs assumed.
- Pre-registered sacrifice order: Go cells first (every instrument exists for them), then Python, then C#; at T+2h behind -> drop a dialect's breakdown to UNMEASURED (label it) rather than publishing a thinner split; NEVER publish a residual (end-to-end minus measured parts) labelled MEASURED. The end-to-end history row from the previous children is never relabelled as a breakdown.
- Gate: the results PR merges only with at least one real breakdown cell (Go on PostgreSQL: claim, wasm load, replay, finalize each from its named instrument, end to end; instantiation UNMEASURED in every cell with its reason; the store-side history load measured on all three dialects). Log parsing on an old run does not count.

## Gates and tests
- Known-positive for the metrics scrape before any row: a run with a known number of claims must yield that number of claim observations at --concurrency 1; a cell with zero observations is UNMEASURED, not zero.
- Unit tests for the log/metrics parser (residency_bench_units_test.go pattern); go vet -tags 'chaos bench' green; the store-method proxy compiles in the normal test build.
- Mutate every new guard (parser mis-parses -> the known-positive must go red; restore verified by content; green after).
- CGO on. NO production code changes: cmd/cleat-worker/, engine/ are read-only for this child. If an instrument turns out to be missing, the cell is UNMEASURED with the reason - never an edit to production files.

## Host hygiene
$CLEW_SESSION containers, ephemeral ports, docker rm -f -v on every exit path, low-disk marker, no go clean, no credentials.

## Files
tests/chaos/ (parser + breakdown plumbing + units + README), docs/benchmarks/resident-latency/raw/, docs/benchmarks/resident-latency-breakdown.md (benchmarks/db_bench_test.go only if touched).

## PR
Refs #4187 on its own line; Closes nothing.; READY PR; body with summary, the coverage matrix, provenance, verification, Deviations (tests/chaos/ additions to the parent Files list; Option B decision recorded; the three accepted contract amendments: instantiation UNMEASURED, claim gate, store-proxy replacement), Not done; no-changelog: measurement; trailers contiguous and last; merge by the agent.

## Not done
Any production-code instrumentation (Option A is named in the note as the follow-up, not built here); the note and tuning recommendation; default changes.