cleat#5050: carry a WaitForEvent's remaining deadline across the event-cap continue-as-new

## Why this task exists

PR #5035 (merged) measured #3806 and wrote a proposal in `testdata/wait-event-compaction/README.md` (section "Proposal (step 2; nothing here is implemented)"): **an event-cap continue-as-new restarts a `WaitForEvent`'s timeout window.** `triggerEventCapContinueAsNew` (`engine/step_dispatcher.go:136-139`) gives the successor the original input, so a `WaitForEvent` whose timeout exceeds its time to the cap never times out (arm Q, MEASURED n=1: event cap 60, 12 s re-check, `timeout_ms` 900,000 — still waiting at 1,320 s). Issue #5050 carries the finding and the proposal; read it and the README first.

## For this task

Implement the proposal's **smallest fix**: carry the remaining deadline across the continue-as-new in `engine/durablecalls.go` (not `engine/wait_for_event.go`) — the successor's input carries the deadline that remains, so the wait fires at the original deadline rather than restarting the window. Read how the continue-as-new successor's input is built and how the wait's `timeout_ms` is computed today; choose the representation (absolute deadline from a persisted clock, or whatever the existing run and input carry) with the reason stated in the PR.

Tests (dialect-gated ones on all three dialects, per dialect with only that DSN, skips read, skip-ledger fragment if needed):
- a `WaitForEvent` whose timeout spans one or more event-cap continue-as-new fires at the original deadline (red before the fix: it stays waiting past it);
- a wait whose timeout is shorter than its time to the cap is unchanged;
- the deadline does not fire early and the boundary (exactly at the deadline) is asserted;
- the successor's input is backward-compatible for a run with no carried deadline (a plain input still behaves as today).

Do not change the held-run quota gap (`#5050`'s separate gap, and #3806's own scope): a held `WaitForEvent` advances no quota counter — record it as not done unless it falls out of the same change.

## Not for this task

- A larger re-check cap, a compaction-dropped record kind, or any change to compaction itself.
- The held-run quota accounting gap; any new quota check.
- MySQL/SQL Server-specific schema changes beyond what the shared store code needs.

## Acceptance

- `Refs #5050`, `Refs #3806`. Each new assertion has its red-before; targeted tests and tree-scanning guards green.
- The body carries: the chosen representation and why; the tests and red-before; Deviations (or "none"); Not done.
- Changelog fragment if operator-visible, else `no-changelog: <reason>`.

CONTRACT.md is binding and wins where this file and it disagree.
