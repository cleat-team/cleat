cleat#4694: the event-quota path's nested continue_as_new must record through the same step API, so complete_update records no step-count violation

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/step_dispatcher.go` (the event-quota path around `stopAfterFailedEventWrite` and `stepCtx.ContinueAsNewAtEventCap`), their tests, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes `engine/step_dispatcher.go` or the step-count/event-quota code: if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4694 (READ at `05825bfc`): when `complete_update`'s `c.Record` is refused by the event quota, `stopAfterFailedEventWrite` arms a nested continue_as_new step that records through `recordEvent` and **not** through `stepCtx.ContinueAsNewAtEventCap`; the outer `checkRecorded` then reports "recorded 1 event(s) through the handle but the step count moved by 2" at error level and appends it to `stepViolations`. The step-count spec is violated by the engine's own error path — exactly the path that exists to survive an exhausted quota.

**Read at your head, and quote what you find:** `engine/step_dispatcher.go`'s `stopAfterFailedEventWrite`, `recordEvent`, `ContinueAsNewAtEventCap`, `checkRecorded` and `stepViolations` (the report's exact wording); where the event quota refuses `c.Record`; the tests around the quota path and any that assert `stepViolations`; cleat#4694's body.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4694` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **Reproduce it first:** a test that drives `complete_update` into the event-quota refusal and shows the violation reported today (`recorded 1 event(s) ... moved by 2`) — red against the fix. If the path cannot be driven without a real store, say what you did instead and why.
2. **Route the nested record through the same step API** (`ContinueAsNewAtEventCap` or the equivalent that moves the count by exactly the records written), so the step count agrees with the spec; if the spec itself is what is wrong, say so and cite it — do not bend the test to the behaviour.
3. **The violation must not be swallowed:** after the fix it must not be appended for this path; show the check reporting nothing on this path and still reporting on a genuinely wrong one (a mutant that skips a record through the raw call).
4. **Tests and one mutant:** the reproduction goes green, and the mutant (raw `recordEvent` restored) turns it red with the same message.
5. **One `changelog.d/` fragment** (`fixed:` or `changed:` — say which).

**Not for this task:** the event quota's own accounting, the replay paths (#4728), the compaction park (#4318), any migration.

## Acceptance

- The reproduction is red before, green after, and the report's message is quoted.
- The step-count spec's requirement is cited (a doc or a test name), and the fix makes the count agree with it.
- The mutant restores the violation and is shown red; `gofmt`, `go vet`, the touched packages' tests, the guards.

CONTRACT.md is binding and wins where this file and it disagree.
