# Contract: cleat#4679 — min_state_version waiter gauge and refusal counter

The base is current `develop`. The PR targets `develop`. Read issue cleat#4679 and `cmd/cleat-worker/state_version_wait.go`, `cmd/cleat-worker/server.go` (waiter fields), `cmd/cleat-worker/metrics.go` and `monitoring/prometheus/metrics.go` before planning.

## Scope

- Add a gauge for `min_state_version` waits in flight and a counter for `429 state_version_waiters_exceeded` refusals to the existing worker metrics; wire them at the wait-slot take/release and at the refusal. Follow existing metric naming, help text, unit and test conventions.
- Tests: in-flight gauge goes up and back to zero across answer/timeout/cancel; refusal counter increments once per 429; existing metrics tests/guards still pass. Deterministic, no timing guesses, no `$RANDOM`.
- **Not:** item 2 of #4679 (concurrent-poll bound below the pool size — conditional on a loaded-worker measurement; record UNMEASURED under Not done), other waiter kinds' metrics unless a shared helper makes it free, design docs, unrelated metric changes.

## Files

`monitoring/prometheus/metrics.go` (+ its tests), `cmd/cleat-worker/state_version_wait.go`, `cmd/cleat-worker/server.go`, `cmd/cleat-worker/metrics*.go` or the test files for waiter metrics, `changelog.d/4679-*.md`.

## Tests and safety

- Record each new assertion's red-before (revert/disable the new arm and name the test that goes red). If any test skips, add the `scripts/skip-ledger.d/` fragment and follow the per-dialect rule. No `$RANDOM`, no live-probe mutations, no wall-clock-dependent fixtures.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.

## Other

- `Refs #4679` on its own line; READY PR; body with summary, verification (red-before), Deviations (or none), Not done (item 2 UNMEASURED); changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
