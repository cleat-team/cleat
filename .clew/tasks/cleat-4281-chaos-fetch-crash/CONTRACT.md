# Contract: cleat#4281 — chaos crash coverage for cleat_fetch (fetchStep, G1b)

The base is current `develop`. The PR targets `develop`. Read issue cleat#4281, the fault-injection harness (`tests/chaos`, its README and #4280 ops), `engine/lifecycle.go` `fetchStep`, the host-capability imports of the Rust/Java/other SDK guests, and `TestNoProductionCodeAllowsLoopbackEgress` before planning.

## Scope

- Establish which SDK guest imports `cleat_fetch` directly; add/extend a harness guest and the fetch op in the crash harness so a crash/replay around `cleat_fetch`/`fetchStep` is exercised, with an egress-permitted endpoint observable from the harness and a count that distinguishes "did not fetch again".
- Known positive: mutate the engine so a replay fetches again → the test goes red; restore → clean.
- **Not:** setting `AllowLoopback` in production code; the full cross-SDK conformance suite (#4193); changing the egress floor's rules; other G1 calls already covered by #4280.

## Files

`tests/chaos` harness ops/guests/README and any fixture guest sources, engine/harness plumbing if required for the fault op, `scripts/skip-ledger.d/*.tsv` if any test skips, `changelog.d/4281-*.md`.

## Tests and safety

- Run the harness test(s) you add; record red-before (mutation) and the clean run. Deterministic, no `$RANDOM`, no live internet; loopback/egress endpoint only inside the harness's allowed test path. If any test skips, add the skip-ledger fragment and follow the per-dialect rule.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.

## Other

- `Refs #4281` on its own line; READY PR; body with summary, verification (red-before), Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
