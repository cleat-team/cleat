cleat#3806: stop a long WaitForEvent's quota clock growing without bound under history compaction

## Why this task exists

cleat#3806 measured that a long `h.WaitForEvent` records a `plugin_call` + `await_signals` pair on every unprompted re-check (`eventRecheckMs` backoff from 6 s to the 300 s cap, `engine/wait_for_event.go`), so a waiting run's `event_count` (the highest step recorded + 1, not append records — `engine/event_count_counts_steps_not_append_records_test.go`) keeps rising. PR #5035 (merged 12-14, `testdata/wait-event-compaction/README.md`) measured it and proposed fixes; PR #5060 (merged 12-15) carried the remaining deadline across the event-cap continue-as-new and closed #5050. **What remains for #3806**: compaction bounds live rows but not `event_count` (23.8 events/h on a parked run at the shipped 300 s cap, threshold 10 → ~87 days to the default 50,000-event quota), and the compaction state itself grows a little per cycle. cleat#5108 tracks the separate held-wait quota gap — out of scope here.

## For this task

Read cleat#3806, cleat#5035's measurement note and proposal (`testdata/wait-event-compaction/README.md`, including its `raw.jsonl` and re-run recipe), cleat#5050/#5060 and cleat#5108, `engine/wait_for_event.go` (`eventRecheckMs`/`eventRecheckMaxMs`/`eventRecheckDelayMs`), `engine/compaction.go`, the `event_count` accounting in `engine/durablecalls.go` / `engine/flush.go` / `engine/db.go`, and `engine/wait_for_event_replay_test.go` and `engine/a_wait_for_event_keeps_its_deadline_across_the_event_cap_test.go` before planning.

Then implement a fix so a long idle `WaitForEvent` no longer grows the event quota without bound, choosing among the options the measurement names and saying why in the PR:
- a re-check cadence (or no unprompted re-check beyond what a wake needs) that does not keep recording new steps while nothing happens; or
- a record kind compaction may drop and the event quota does not count.
The choice must keep: a publish wakes the wait promptly; the remaining-deadline carry across the event-cap continue-as-new (#5050/#5060); replay compatibility for histories already written (or a stated compat path/migration); and the quota's existing meaning elsewhere (event_count = highest step + 1). Tests: a long idle wait's event_count/quota growth is bounded (red-before against current behaviour, at settings comparable to `testdata/wait-event-compaction/README.md`); wake after publish still completes; the #5050 deadline test stays green; per-dialect DSN rules for any DB test changed, skips read, skip-ledger fragments; red-before and mutation evidence recorded. Record the before/after measurement.
**Not:** cleat#5108 (a held wait advances neither DB `event_count` nor the in-memory counter), the #3806 item-6 observation (`POST /api/definitions` left `max_history_length` at 0, n=1), unrelated compaction work or flag-policy changes.

Files: `engine/wait_for_event.go`, `engine/durablecalls.go`, `engine/compaction.go`, and the SQL/dialect helpers or new engine files the chosen fix requires (`engine/flush.go`, `engine/db.go`, `engine/flush_dialect.go` only as needed); tests beside the existing WaitForEvent/compaction/event_count tests; `testdata/wait-event-compaction/` (measurement update); `changelog.d/3806-*.md`. Nothing else without a recorded deviation.

## Acceptance

- `Refs #3806` on its own line; `Closes nothing.`; READY PR; body with summary, verification (red-before and green-after with the measured numbers; replay and deadline tests; per-dialect runs with skips read; mutation evidence), Deviations (or none), Not done; changelog per repo policy; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
