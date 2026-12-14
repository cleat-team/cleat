cleat#3806: measure what compaction does to a long WaitForEvent's re-check history, then decide

**Scope, first line: measure compaction under the 8-events-per-30s load; propose the fix, implement only if it is contained.**

## Why this task exists

`h.WaitForEvent` re-checks every 6 s, writing a `plugin_call` + `await_signals` pair per check: about 950 events/hour, reaching the 50,000 default quota in ~52 hours (measured in the issue). The default compaction threshold is 100 events and the issue has not measured whether compaction trims these records or what it does to the run under that load.

## For this task

1. Measure compaction's behaviour under the load: run a real worker on PostgreSQL with a no-event `WaitForEvent` long enough to cross several compaction thresholds, and report what compaction keeps (counts and row kinds before/after each cycle), the run's `event_count`, and whether the quota clock still reaches 50,000.
2. If compaction does not trim them, propose the smallest fix that keeps the wait's semantics: a slower re-check with a stated bound (the re-check is a poll, so its cadence is a trade), or a record kind compaction may drop. State the effect on wake latency for a run holding a waiter.
3. Implement only if the change is contained to `engine/wait_for_event.go` (or its config) with a test; otherwise stop at the proposal and a follow-up issue naming one filer.

## Not for this task

- The typed wrapper (#3794, merged).
- Changing `DefaultMaxQuotaEvents`.

## Acceptance

- `Refs #3806`. A changelog fragment if behaviour changes; otherwise `no-changelog: measurement and proposal`.
- The body carries: the compaction measurement, the proposal (or the contained fix with its test), Deviations (or "none"), Not done.

CONTRACT.md is binding and wins where this file and it disagree.
