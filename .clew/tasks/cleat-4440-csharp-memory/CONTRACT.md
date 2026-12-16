# Contract: cleat#4440 — C# held-instance memory reduction and charge

The base is current `develop`. The PR targets `develop`. Read issue cleat#4440 in full, the existing residency/measurement harness and docs from #4386/#4435/#4426 (`docs/benchmarks/`, engine resident/memory code), the `--runtimeopt` plumbing, and the resident charge table/help in `cmd/cleat-worker/config.go` before planning.

## Scope

- Measure the C# held-instance Pss with the same probe (stage-0 large-object churn, N=4..32 fit) before and after each change; pre-register the arms and a sacrifice order.
- Implement the measured winner(s) among: GC options (`--runtimeopt`: `GCHeapHardLimit`, `GCConserveMemory`, gen0 budget, large-object threshold); compact-before-park + tail `madvise(MADV_DONTNEED)` where the GC/wasmtime allow; pre-initialised snapshot; x86-64 measurement if the probe supports it.
- Acceptance: C# held instance after stage-0 churn well under 59 MiB by the same probe; lower the charge in the same PR and update the table/help text that states it. Do not regress Python or Go charges or other residency behaviours.
- **Not:** Python/Go charge changes; upstream dotnet changes; unrelated residency policy tuning (#4187).

## Files

Engine resident/GC/host-madvise code and C# runtime option plumbing as needed, C# fixture/measurement helpers, `cmd/cleat-worker/config.go` (charge help/table) and tests, `docs/benchmarks/` (measurement record) and docs that quote the C# figure, `changelog.d/4440-*.md`.

## Tests and safety

- Record measurement commands and outputs in the PR (cells with N, median, fit); each new code path gets a focused test and red-before. No `$RANDOM`; no live-probe mutations in production paths; if a test skips, add its `scripts/skip-ledger.d/` fragment and follow the per-dialect rule.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials. Watch memory while measuring.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.

## Other

- `Refs #4440` on its own line; READY PR; body with summary, measurement cells, verification (red-before), Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
