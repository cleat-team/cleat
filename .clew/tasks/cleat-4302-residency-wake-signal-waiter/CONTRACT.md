# Contract: cleat#4302 - wake a held signal waiter at once (Nudge + Postgres NOTIFY)

The base is current `develop`. The PR targets `develop`. Read issue cleat#4302, `cmd/cleat-worker/server.go` (handleSignal), `cmd/cleat-worker/notify.go`, the resident set code, and the engine signal delivery path before planning.

## Scope

- `ResidentSet.Nudge`: same-worker fast path waking a held signal waiters's recheck when handleSignal delivers a signal for it; no-op for a run not waiting.
- Postgres NOTIFY listener: an incoming signal notification triggers an immediate recheck of the held signal waiters; poll remains the correctness path on every dialect.
- Measured before/after comparison on the same worker and across workers on Postgres; listener-killed control still resumes within one interval; mutant shows the improvement depends on the nudge.
- **Not:** changing the poll/correctness path, MySQL/SQL Server push paths, #4759 thread cost, #4162 umbrella.

## Files

`cmd/cleat-worker/server.go`, `cmd/cleat-worker/notify.go`, the resident-set file(s) under `cmd/cleat-worker/` or `engine/` the code uses, tests in `cmd/cleat-worker/` (and `engine/` if needed), `changelog.d/4302-*.md`, `scripts/skip-ledger.d/*.tsv` if any test skips.

## Tests and safety

- Comparative latency measurement (not an absolute time); deterministic races avoided; ephemeral loopback containers on unused ports; no `$RANDOM`.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #4302` on its own line; READY PR; body with summary, verification (measured comparison + mutant), Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
