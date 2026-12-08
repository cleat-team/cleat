cleat#4190: a test pins `handlingEventWriteFailure` — one quota refusal records exactly one event-write failure, not two

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task adds a test beside `TestAQuotaRefusedEventWriteContinuesAsNewAndIsNotRetried` (or the fixture it uses) in `engine/`; it does not change production code. It must not run beside another task or pull request that changes the event-write path (`engine/lifecycle.go`, `engine/store_event_write.go`) or that test: if you find one open when you start, stop and say so. No migration, no changelog unless the repo's rules say a test-only change needs one — say which.**

## Why this task exists

cleat#4190 (follow-up from cleat-review's FINAL on #4166): `execSession.handlingEventWriteFailure` (`engine/lifecycle.go`) is the re-entrancy latch that lets a refused quota's continue-as-new run **before** `eventWriteFailure` is set: the continuation's own event write is refused by the quota too, and that second failure must not re-enter `stopAfterFailedEventWrite`. **No test pins it.** What it guards is the count: without the latch, one quota refusal logs the warning and increments `cleat_event_write_failures_total` **twice** instead of once, against a metric description that promises once per segment. The existing tests pass either way, because `TestAQuotaRefusedEventWriteContinuesAsNewAndIsNotRetried` asserts the suspension and the stop, not the count.

**Read at your head, and quote what you find:** the latch and its early return (`|| s.handlingEventWriteFailure`); `eventWriteFailure`/`stopAfterFailedEventWrite`; where `RecordEventWriteFailure` is called and through which `Metrics`; the existing quota test and its fixture.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4190` on a line of its own, whose body says "Closes nothing."**

1. **The count test:** on the same fixture as the existing quota test, record `RecordEventWriteFailure` calls through the engine's `Metrics` and assert **exactly one** for one quota refusal, with the reason `"quota"`. State how the recorder is wired (an interface the test implements, or a real metrics registry — whichever the engine already offers).
2. **Falsify it by the latch, and name the reason:** remove the early `|| s.handlingEventWriteFailure` return (working tree only), run the test, and show it red **because the count is 2**, not for any other reason. Revert with `diff -q` against a copy and say so.
3. **Keep the existing assertions green** and quote the existing quota test passing.

**Not for this task:** changing the latch or the failure path; other failure reasons' counts; any production code; any migration.

## Acceptance

- The test asserts exactly one `"quota"`-reason failure for one refused write; the latch-removal mutant is red at the count; the existing quota test stays green.
- `gofmt`, `go vet`, `go test ./engine/ -run '<the set you state>'`.
- What the task asks for is built, or the PR says which part is not and why.
- Nothing is promoted or deployed.

CONTRACT.md is binding and wins where this file and it disagree.
