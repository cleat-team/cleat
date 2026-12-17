# Contract: cleat#3806 — a long WaitForEvent's quota growth under history compaction

The base is current `develop`. The PR targets `develop`. Read cleat#3806, cleat#5035's measurement and proposal (`testdata/wait-event-compaction/README.md`), cleat#5050/#5060, cleat#5108, `engine/wait_for_event.go`, `engine/compaction.go`, the `event_count` accounting (`engine/durablecalls.go`, `engine/flush.go`, `engine/db.go`), and the WaitForEvent replay/deadline tests before planning.

## Scope

- Implement a fix so a long idle `WaitForEvent` no longer grows the event quota without bound: a re-check cadence / unprompted-recheck change that stops recording new steps while nothing happens, or a record kind compaction may drop and the quota does not count — or another option exploration supports. State the choice and rationale in the PR.
- Keep: prompt wake on publish; the #5050/#5060 deadline carry across the event-cap continue-as-new; replay compatibility for histories already written (or a stated compat path); the existing `event_count` semantics elsewhere (highest step recorded + 1).
- Tests: long idle-wait quota growth bounded (red-before against current behaviour with comparable settings); publish still wakes; #5050 deadline test green; dialect-gated DB tests run per dialect with only that DSN, skips read, skip-ledger fragments added; red-before and mutation evidence; before/after measurement recorded.
- **Not:** cleat#5108 (held-wait quota accounting gap), the #3806 item-6 `max_history_length` observation, unrelated compaction work or flag-policy changes.

## Files

`engine/wait_for_event.go`, `engine/durablecalls.go`, `engine/compaction.go`, and the dialect/SQL helpers or new engine files the chosen fix needs (`engine/flush.go`, `engine/db.go`, `engine/flush_dialect.go` only as needed); tests beside the existing WaitForEvent/compaction/event_count tests; `testdata/wait-event-compaction/`; `changelog.d/3806-*.md`. Nothing else without a recorded deviation.

## Tests and safety

- Run dialect-gated tests per dialect with only that DSN; read skips; add skip-ledger fragments for every skipping test. Run the repo's tree-scanning guards (testdata fixtures, t.Skip/skip-ledger, docs consistency, migration guards) before the first push. Record each new assertion's red-before and mutation evidence; report unrun checks UNMEASURED with reason.
- Shared machine: never run `go clean -cache`/`-modcache` or prune; never delete files this task did not create; ephemeral loopback DB containers on unused ports, removed on exit; never print/copy credentials.
- Reviewers read: the chosen option against the measurement and replay compatibility; that wake and deadline behaviour are unchanged; the quota accounting in every dialect the fix touches; that #5108's gap was not folded in.

## Other

- `Refs #3806` on its own line; `Closes nothing.`; READY PR; body with summary, verification, Deviations (or none), Not done; changelog per repo policy; commits end with trailers contiguous and last; merge is by the agent.
serial-after: cleat-4202-per-type-memory-limit

The line above is the preflight allowance only for the parent's broad `engine/*` pattern. The files this task edits (`engine/wait_for_event.go`, `engine/durablecalls.go`, `engine/compaction.go`, and as needed `engine/flush.go`/`engine/db.go`) are not edited by the in-flight 4202 runtime branch (which edits `engine/run_limits.go`, `engine/backend.go`, `engine/backend_wasmtime.go`, `engine/executor.go`); do not hold on other 4202 files.
