cleat#4921: the cancellation-event round-trip test can lose the batch arm under -race — force the arm so the rate sampler cannot clear it

**Only the part under "For this task" is yours.**

**Scope, first line: test-only — `engine/a_cancellation_observed_event_round_trips_on_every_store_test.go`. No engine, worker or production code unless the seam you need does not exist, in which case STOP and name it. This is not a serial-hold task: stop only if an open PR is editing a file this task must edit. Your phase is not done until the branch is committed and pushed.**

## Why this task exists

The scheduled `./engine/...` `-race` run failed `TestACancellationObservedEventRoundTripsOnEveryStore/postgres` at its own precondition: "the flusher did not take step 0 onto the batch arm". `AdaptiveFlusher.Flush` returns `queued=false` only when `batchMode` is false. The test sets `af.batchMode = true`, but `Flush` calls `updateRate()` first, which samples at most every 100 ms and **exits batch mode** when `rateEWMA < exitThreshold` (the test's constructor args `0,0,0` become the defaults: enter 500, exit 250). With no fresh steps, the EWMA decays; under `-race` the loop between flushes can cross the 100 ms sample, the sampler clears the hand-set flag, and the next `Flush` refuses the arm. This is a timing bet, not a flusher defect.

**READ at your head, and quote what you find:** the test (the constructor call and the `af.batchMode = true` block); `engine/adaptive_flush.go` (`Flush`'s `updateRate()` call, `updateRate`'s 100 ms gate and enter/exit conditions); the flusher's own tests' forcing idiom (`engine/adaptive_flush_test.go:412` and its header: "These force batch mode directly (af.batchMode = true) rather than driving updateRate over real traffic").

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #4921` on a line of its own.**

1. **Force the batch arm so the rate sampler cannot clear it**, the way the flusher's own tests force it — with the missing piece made explicit. Name the mechanism you choose (e.g. after setting `batchMode`, freeze `lastSample` ahead of every sample so `updateRate` returns early, or set `exitThreshold` to 0 under the lock so `rateEWMA < exitThreshold` cannot hold) and say why it makes the arm immune to scheduling.
2. **Prove red-before deterministically, without sleeping.** Add (or structure the test so it contains) the measurement that would have caught this: with the arm forced, fake the slow sample the way a stalled runner produces one (e.g. set `af.lastSample` 200 ms into the past under the lock and call `updateRate()`), then assert the next `Flush` still takes the batch arm. On the unfixed code that assertion fails (batch mode cleared); on the fixed code it passes. Quote both.
3. **Keep the test's subject**: the four cases' round trip through the per-step writer and the batch writer on PostgreSQL, checksum verify included. Do not weaken the batch-path coverage.
4. **Run it under `-race` repeatedly:** `go test -race ./engine -run TestACancellationObservedEventRoundTripsOnEveryStore -count=20` green, on the sweep as CI runs it. A single run is not evidence for a flake fix.

**Not for this task:** `updateRate`'s own semantics or its tests; any other test; production code.

## Acceptance

- The mechanism and the red-before/green evidence; 20× `-race` green; the branch pushed and the PR READY.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
