cleat#4917: the event-write-bound test bets that a segment reaches its next sleep within 300 ms — on a loaded runner it does not, and mysql/interleaved fails

**Only the part under "For this task" is yours.**

**Scope, first line: the test and its harness only — `cmd/cleat-worker/a_run_whose_event_writes_keep_failing_is_bounded_test.go` and, if the harness needs it, `testdata/eventwritebound/workflow.go`. No engine, worker or production code; if the only deterministic fix needs a production hook that does not exist, STOP and name the hook and why. This is not a serial-hold task: other open PRs touch none of these files; stop only if an open PR is editing a file this task must edit. Your phase is not done until the branch is committed and pushed.**

## Why this task exists

Tier 1's develop push failed on `TestARunWhoseEventWritesKeepFailingIsBounded/mysql/interleaved` (run 48453688443, commit `04737cc9`). The test names its own cause in `wantSideEffects`: "a count above means a sleep elapsed inside a segment (the machine is slower than a 300 ms sleep allows)". The fixture records one side effect then `DurableSleepMs(300)`; on replay the harness waits until the previous cycle's end + 350 ms so the replayed sleep has elapsed, the guest continues, records its next side effect, and reaches a sleep anchored on that side effect (deadline ~now+300 ms, so it suspends). That invariant requires the segment to reach the next sleep within 300 ms of recording its side effect. Under CI load a stall longer than 300 ms inside a segment makes the second sleep due too; the segment records two side effects and the exactly-k+1 assertion fails. That is a legal schedule, not a defect: a guest may run several elapsed steps in one segment.

**READ at your head, and quote what you find:** the test file (`wantSideEffects`, `runCycles`' pre-claim wait and its comment, the three scenarios' assertions); `testdata/eventwritebound/workflow.go`; `engine`'s sleep-anchor rule (`engine/a_sleep_behaves_as_recorded_before_the_park_helper_test.go`, `engine/engine.go`'s `nowFn`/`WithClock`); whether the worker's execute path passes a clock (`cmd/cleat-worker/setup.go`, `engine.WithClock`).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Closes #4917` on a line of its own.**

1. **Remove the wall-clock bet.** Make every assertion in this test true of every legal schedule: a stalled segment may elapse two sleeps and record two side effects. Keep the test's point: the run is bounded (interleaved failures never fail it; persistent failures end it at 20 with the named error), each cycle makes progress and writes its refused event, and the run ends with exactly the right TOTAL number of side effects. State the exact invariant you adopted and why it cannot be false of a legal schedule.
2. **Prefer measuring over driving.** If you drive the clock, it must be through an existing seam (`WithClock` reaches the engine, but the worker's execute path may not expose it); do not add production code to make the test easier — if the only deterministic fix needs one, STOP and report.
3. **Red-before, under artificial load, on the UNFIXED test.** Reproduce the failure honestly: run the existing test while the segment is stalled past 300 ms (either CPU load on the box — name the mechanism — or, on a scratch copy only, a temporary 500 ms sleep between the side-effect write and the sleep in the harness). Paste the failing output and say which mechanism produced it; a red you cannot reproduce is UNMEASURED, not a claim.
4. **Mutant.** After the fix, make one deliberate defect that the fixed test must still catch (e.g. a segment that records nothing, or a run that exceeds the bound), show it red, then restore. A test that only got weaker and catches nothing is the failure mode to avoid — say what the mutant was and quote its red.
5. **Green under the same load, repeated:** the fixed test green with the artificial load in place, at least 10 consecutive runs (`-count=10`) of `mysql` and `postgres`. Do not widen 300 ms/350 ms: a bigger margin is the same bet.

**Not for this task:** any production code; the other 4 scenarios' semantics beyond the shared assertion path; other tests.

## Acceptance

- The fixed assertions and their justification; the red-before output with its mechanism; the mutant's red; 10× green under load on mysql and postgres; the branch pushed and the PR READY.
- Every claim READ / MEASURED / UNMEASURED; nothing promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
