cleat#5050 WaitForEvent: carry the remaining deadline across the event-cap continue-as-new

Issue cleat#5050 (read in full), follow-up to #3806 from PR #5035 (testdata/wait-event-compaction/README.md, merged): each event-cap continue-as-new restarts a WaitForEvent's timeout window because triggerEventCapContinueAsNew (engine/step_dispatcher.go:136-139) gives the successor the original input, so a WaitForEvent whose timeout exceeds its time to the cap never times out. Arm Q of the measurement (event cap 60, 12 s re-check, timeout_ms 900,000) was still waiting at 1,320 s.

Implement the smallest fix stated in the issue: carry the remaining deadline across the continue-as-new in the successor's input (engine/durablecalls.go, not engine/wait_for_event.go). Add a regression test reproducing arm Q's shape: a WaitForEvent whose timeout crosses the event cap continues-as-new and keeps its original deadline, timing out at the original deadline rather than a restarted window. Red-before: mutate the carry away (successor gets the original input) and show the test fails as the issue measured; restore and show green. The separate gap the issue notes (event_count/quota visibility of a held WaitForEvent) stays in #3806, Not done here.

## Acceptance
- `Refs #5050` on its own line; READY PR; body with summary, verification (red-before), Deviations (or none), Not done; changelog fragment changelog.d/5050-*.md; skip-ledger fragments for any skipping test; trailers contiguous and last; merge is by the agent.
- CONTRACT.md is binding.
