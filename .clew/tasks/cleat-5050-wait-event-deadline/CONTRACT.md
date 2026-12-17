# Contract: cleat#5050 - WaitForEvent deadline across the event-cap continue-as-new

The base is current `develop`. The PR targets `develop`. Read issue cleat#5050, `testdata/wait-event-compaction/README.md`, `engine/step_dispatcher.go` (triggerEventCapContinueAsNew), `engine/durablecalls.go` and `engine/wait_for_event.go` before planning.

## Scope

- Carry the remaining WaitForEvent deadline across the event-cap continue-as-new in the successor's input (`engine/durablecalls.go`).
- Regression test with arm Q's shape (event cap crossed while waiting; timeout kept). Red-before mutant: remove the carry and show the test fails as measured; restore green.
- **Not:** #3806 compaction growth/event_count gap, #5066 follow-ups, the larger re-check cap or record-kind alternatives, engine/wait_for_event.go restructuring beyond what the fix needs.

## Files

`engine/durablecalls.go`, `engine/step_dispatcher.go`, `engine/wait_for_event.go` only if needed, a new or extended engine test file (e.g. `engine/wait_event_deadline_cap_test.go`), `changelog.d/5050-*.md`, `scripts/skip-ledger.d/*.tsv` if any test skips.

## Tests and safety

- Run the focused engine tests and the existing WaitForEvent tests; record red-before and the clean run. No `$RANDOM`.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback containers on unused ports, removed on exit; never print/copy credentials.
- Review phases read and think; a claim needing a run is the implementer's to show in the PR body.
- No `$RANDOM`, no live internet; if any test skips, read the skips per dialect and add the `scripts/skip-ledger.d/*.tsv` fragment. Before the first push run the tree-scanning guards the repo names (they catch testdata fixtures, t.Skip and doc claims that targeted tests miss).
## Other

- `Refs #5050` on its own line; READY PR; body with summary, verification (red-before), Deviations (or none), Not done; changelog fragment; commits end with trailers contiguous and last; merge is by the agent.
