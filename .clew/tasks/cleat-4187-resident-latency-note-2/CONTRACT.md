**Parent:** cleat-4187-latency-benchmark

serial-after: cleat-4187-resident-latency-note

This is the leaf redraft: the sibling `cleat-4187-per-wait-breakdown-2` merged as PR #5155 (`e7b3a28d`), so
the breakdown it produces is in the tree (`docs/benchmarks/resident-latency-breakdown.md`, raw rows under
`docs/benchmarks/resident-latency/raw/breakdown-*.jsonl`); cite those numbers. The parent task is parked.

## Scope
1. In-process baseline: run cleat/wasmtest TestIdleWakeCost (-tags wakecost; go test ./cleat/wasmtest/ -tags wakecost -run TestIdleWakeCost -count=1 -timeout 10m -v) for Go and Python on the real wasmtime backend; build inputs with testdata/idle-scale/build.sh. State what it excludes (claim, history load, finalize) and report it beside the worker rows as a different quantity. C# in-process: UNMEASURED (no twin; do not build one).
2. Wait-length inputs: publish the hit rates UNMEASURED with the reason (no real wait data in the tree; #5049 is the open collection issue) and the exact SQL that would measure them (suspended runs: next_wake_at minus the await event's created_at, bucketed at 10 s / 1 min / 5 min). Do NOT derive them from the benchmark's fixed waits.
3. The note: docs/benchmarks/resident-latency.md plus docs/benchmarks/resident-latency/raw/ - the matrix and which cells are measured; MEASURED/READ/DERIVED/UNMEASURED labels per house style (docs/benchmarks/idle-long-lived-runs.md:6-11); the reproduction command matching the committed harness; the split statement if the matrix is partial. Tuning recommendation ONLY from the numbers, naming the missing input where one is missing:
   - --resident-replay-fixed from the measured suspended per-wait cost (design cites 0.44-0.67 s measured).
   - --resident-replay-per-event from the history-row slope across K (the design's missing input, engine/resident.go:23-30).
   - --resident-window-floor / --resident-window-cap / --resident-replay-multiplier stated with the UNMEASURED hit-rate named as the missing input.
   - --resident-max-runs / --resident-memory-percent / --resident-memory-budget-mb from the capacity rows and the per-language charges (Go 24, Python 11, C# 34 MiB, engine/resident.go:41-60), including what a guest allocating before it blocks adds on top.
   - Whether timer wake-up without polling and the MySQL/SQL Server wake path are worth it, from the dialect rows plus #4491/#4507.
   - Option A named as the follow-up that would fill the breakdown's UNMEASURED cells (one CLEAT_DEBUG_TIMING-gated elapsed_ms field in cmd/cleat-worker/setup.go).
   - NO default changes; list the exact flags/values an owner would choose. Say that the MySQL/MSSQL rows ran as owner (RLS startup refusal is PostgreSQL-only, cmd/cleat-worker/main.go:2361).

## Measurement protocol (rules 1-4)
- The baseline is the only measurement here: it is in-process and minutes-long. Estimate: TestIdleWakeCost two languages ~= 10-20 min including builds (existing harness; no new design). If the baseline cells fail their preconditions, they are UNMEASURED and the note still ships with UNMEASURED labels - the note is never blocked on a cell.
- No sacrifice order needed beyond the above; do not let baseline work delay the note (checkpoint: note draft complete before baseline polish).

## Gates and tests
- Repo guards before the push: scripts/check-skips.sh (covers testdata/), gofmt/go vet, scripts/check-curly-quotes.py, scripts/check-tracked-blob-size.sh (25 MiB cap - raw JSONL is fine at the sizes seen, 5 KB-630 KB), docs consistency (scripts/check-doc-consistency.sh).
- Any genuine skip: scripts/skip-baseline.txt + scripts/skip-ledger.d/ fragment in the same commit.
- Mutate any new guard per the usual rule (red for the stated reason, restore verified by content, green after). CGO on for any engine result.

## Host hygiene
$CLEW_SESSION containers if any, ephemeral ports, docker rm -f -v, low-disk marker, no go clean, no credentials.

## Files
docs/benchmarks/resident-latency.md, docs/benchmarks/resident-latency/raw/ (new raw rows this child produces); reads everything else.

## PR
Refs #4187 on its own line; Closes nothing. (a tuning recommendation without the hit rate does not close the issue - say so if the owner should decide otherwise); READY PR; body with summary, the recommendation table, provenance, verification, Deviations (or none), Not done; no-changelog: measurement; trailers contiguous and last; merge by the agent.

## Not done
Changing worker defaults or residency policy code; implementing the MySQL/SQL Server wake path; #4162 design; closing #4187; other issues.