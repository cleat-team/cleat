cleat#4537: a stray answer cannot overwrite an empty child-await row with later rows — measure all three dialects, then the narrowest guard that keeps the drain case legal

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/store_event_write.go`, `engine/flush.go`, `engine/adaptive_flush.go`, `engine/mssql_events.go`, `engine/mysql_events.go` (and the PostgreSQL statement if it is not one of those), the three dialect stores' event writers as needed, their tests, and one `changelog.d/` fragment. It must not run beside another task or pull request that changes those files or `engine/store_admin.go` — cleat#4728 does — or beside the change-feed texts (they edit `engine/store_change_feed.go` and new dialect files; check the open PRs): if you find one open when you start, stop and say so. No migration.**

## Why this task exists

cleat#4537 (MEASURED on PostgreSQL, MySQL and SQL Server, identical): the store's "pending marker" guard (`response`, `error` and `result` all empty) has no condition on what comes **after** the row. With later rows behind it, a later write of that step changes the row's checksum and breaks the chain at the next step — `TestAStrayAnswerOverTheStaleEmptyChildRowIsAcceptedByTheStoreAndBreaksTheChainAtTheNextStep` pins it. The fence (cleat#4536) refuses a **worker that lost its lease**; it does not stop a stray answer reaching the store. The state is already expected by the engine in the defer-drain case (`engine/step_dispatcher.go`'s `OverPending` comment), and #4536 makes it reachable in the ordinary case (an update arriving while a run waits on a child).

**Read at your head, and quote what you find:** the seven guard copies the issue names (`engine/store_event_write.go:63,176`, `engine/flush.go:415`, `engine/adaptive_flush.go:486,735`, `engine/mssql_events.go:602`, `engine/mysql_events.go:232`); the two pin/normal-path tests in `engine/` (names above, and `TestTheLiveChildWaitAfterADeliveryIsAnsweredOverWhileTheStaleRowStaysEmptyAndTheChainVerifies`); `engine/step_dispatcher.go`'s `OverPending` comment; cleat#4536's ruling (is this issue closed there or not?) — if the store already refuses, the pin test's state has changed, say so, and the task becomes the measurement + the missing dialect copy, or a close-as-fixed with evidence; cleat#4728's part 1 (it needs the same decision on where a child's answer is written when an audit row follows).

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4537` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **Re-measure first, on all three dialects** (with the three DSNs set): the stray answer over an empty child row with later rows lands and breaks the chain today; the same empty row written again is a no-op; the normal path (answer over the last row / the live wait) verifies. Put the three results in the PR.
2. **Choose the narrowest guard that restores the invariant and keep the drain case legal.** The issue offers (1) narrow: refuse only when the row's next event is `update_received` — always true of a stale row left by #4536, never of a drain; (2) strict: refuse when any later step exists — but it drops the documented drain case, which must be measured on a real run first; (3) leave the guard. **Prefer (1) unless a measurement shows it misses the ordinary path; state the decision and why.** If you take (2), the drain-case measurement is a precondition, not an afterthought.
3. **Apply the guard to every dialect copy the same way** (seven sites, three dialect forms; MySQL's session-variable form has no `IN`-list of the same shape — say how the condition is expressed there without a subquery over the upsert's own table if that is unmeasured).
4. **Tests:** the pin flips (a stray answer is refused, with the same writes otherwise landing); the normal path and the drain path stay green; one mutant per dialect form (remove the condition → the pin goes red), and a mutant that over-refuses (blocks the drain) showing the drain test red.
5. **One `changelog.d/` fragment** (`fixed:`).

**Not for this task:** the fence (`engine/flush_dialect.go`, #4536's lease fence), the operator-row replay path (#4728), the event-quota path (#4694), the administrative/terminal writers (state whether they were checked and how), any migration.

## Acceptance

- The three-dialect measurement (before) is in the PR, and the chosen guard is justified against the drain case.
- The pin is red before and green after on each dialect; the normal and drain paths stay green; the mutants show the intended reds.
- Per-dialect skips are read and skip-ledger fragments are present; `gofmt`, `go vet`, the touched packages' tests, the guards.

CONTRACT.md is binding and wins where this file and it disagree.
