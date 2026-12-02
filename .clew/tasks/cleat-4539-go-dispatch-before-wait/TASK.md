cleat#4539: the Go SDK dispatches updates before WaitForEvent (step 1 of 2; it does not fix the engine cause)

A Go workflow that calls `WaitForEvent` does not handle an update that is already pending until the wait returns, because the Go SDK, unlike its siblings, does not dispatch updates before that call. This task adds the one dispatch and corrects the documentation. It is deliberately not the engine fix: the issue has a second cause that this task does not touch.

## For this task

**Deliverable: one small PR to `develop`** (`Refs #4539`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4539" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **The Go SDK's `HostCallsImpl.WaitForEvent` dispatches pending updates before it makes its call, as `AwaitSignals` already does, and the documentation says so.**

**This PR does NOT fix #4539, and neither its text nor its changelog may say it does.** The issue has two causes (READ at `develop` 96eefcf5; confirm at your head):
1. **The poll never reaches the frontier.** `wait_for_event` is a host loop (`engine/wait_for_event.go`): each iteration records a `plugin_call` (the claim) and then an `await_signals` slice. The SDK's `poll_update` runs before the host call, so on every wake it lands at the history's FIRST `plugin_call`, however many pairs follow, and there it answers "nothing found" without consuming anything (`ForeignFirst`, `engine/updater.go`; `engine/step_dispatcher.go`). The hook that lets a poll cross a wait row, `pollOverWait` (`engine/an_update_interrupts_a_wait.go`), returns `overWaitNone` at a row that is not a wait row, and a `plugin_call` is not one. **This cause affects every SDK and is NOT touched by this PR.**
2. **Go does not dispatch before the call at all.** `HostCallsImpl.WaitForEvent` (`cleat/runtime_signals.go`) has no `h.DispatchUpdates()`; `AwaitSignals` has one as its first statement, and `docs/reference/sdk-api.md` states the omission ("the Go SDK does not dispatch at its event or webhook waits"). **This is the only cause this PR fixes**, and only for an update that is **already pending when the call is made** (the poll then runs at a frontier). An update that arrives during the wait is still handled only when the wait returns, as before.

**What to build:**
1. `h.DispatchUpdates() // dispatch point; see DispatchUpdates` as the first statement of `HostCallsImpl.WaitForEvent` (`cleat/runtime_signals.go`), the comment the other waits carry. **Read the function to its end first:** it has a fallback path composed from hooks (when `h.waitForEvent` is nil); say in the PR whether that path already reaches a dispatch point (so a second poll happens there) and what that means for the history it records. A poll that finds nothing records nothing (`RecordsNothing`, `engine/updater.go`: READ), so a run with no pending update writes the same rows as before; confirm it for this call.
2. **The documentation:** correct `docs/reference/sdk-api.md` where it lists the dispatch points per SDK and says the Go SDK does not dispatch at its event waits. **Say exactly what is true:** Go now dispatches at `WaitForEvent` (and which Go calls still do not: read the file and the code, and do not widen the sentence to calls you did not read), and **that this covers only an update pending before the call, with the pointer to #4539 for the rest.** Do not touch `docs/how-to/wait-for-a-webhook.md` unless it says something the change makes false (it says nothing about updates or dispatch: READ; grep it).
3. **One changelog fragment** for the change (read `changelog.d`'s rules for the section; it is a fix to a documented limit). It says what an operator sees, **and says in its own sentence that an update that arrives while the run is inside `WaitForEvent` is still handled only when the wait returns, and that #4539 stays open**.

**The tests (write each, then falsify each: remove the fix or apply the stated mutant, watch it go red, read why):**
- **T1, the fix.** A Go guest with an update handler, an update pending BEFORE it calls `WaitForEvent`: the update is handled before the claim plugin call (check the order from the recorded history, not from a time). **Mutant:** delete the `DispatchUpdates()` line; the test goes red because the update stays pending, and the failure must name the pending update, **not a compile error or a harness timeout** (read the failure text and say what it was). Use the lowest-cost shape that can show it. Read `testdata/updatedispatch/main.go` and `engine/an_update_that_arrives_in_a_wait_is_delivered_test.go` first: if a test with a fake store can show it, do that; use a real worker and a PostgreSQL container only if nothing cheaper can, and say why.
- **T2, replay.** An OLD-shape history (a claim, an await, then an update delivered at the NEXT dispatch point) replays with identical answers on the new code: the new poll meets the claim row and answers "nothing" exactly as the old code did at the next dispatch point. **This is UNMEASURED until the test runs; show its output.**
- **T3, the limit, so that nobody reads this PR as the fix.** A test, or a recorded measurement in the PR body, that an update which arrives DURING the wait is not handled until the wait returns, on the new code. **If this cannot be shown cheaply, say so in the PR body and give the reasoning from the code, labelled READ.** A test that passes by asserting the limit must be marked in its name and comment as pinning a known limitation of #4539, so the engine fix can remove it deliberately.
- A **new `testdata` Go fixture** is covered by two tree-scanning guards (`cmd/cleat/every_go_fixture_survives_verification_test.go` and `scripts/skip-baseline.txt`'s derived baseline): run `scripts/check-skips.sh` and the fixture test BEFORE the first push, and say what they printed.

**Before the first push:** the whole-package runs of `cleat`, `engine` and `cmd/cleat-worker` that your change touches, with no database DSN set where the tests allow it (0 failures, 0 package failures, 0 `build failed`), the pinned lint, and the repository's other tree-scanning guards. Any test written for one dialect is run once with only that dialect's DSN set, its skip names are read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit.

**What the PR body must say:** the two causes as above and which one this fixes; that #4539 stays open and why; each test with its mutant and the output that went red; what is UNMEASURED (a real guest against a real claim-shaped plugin: no fixture in the tree does that); and the risk that **this is 0.7.0 only**: 0.6.1 shipped without it, and its release notes name `wait_for_event` as still affected.

**Out of scope, and each named in the PR body as not done:**
- **Step 2: the engine fix** for the poll that lands at the loop's first `plugin_call` (a choice among designs that change the engine, the ABI or every SDK; a maintainer decides it after a spike). Do not prototype it, do not name a preferred design in the code or the docs, and do not add the end-to-end fixture of that spike here;
- the recheck schedule (`eventRecheckMs`, `eventRecheckMaxMs`), `Plugins::await_event` and `Plugins::await_webhook` (documented as not dispatching: a separate decision), the other SDKs, and cleat#4535 (a different defect on the same replay path);
- any workaround for the issue (a guest's own loop of `AwaitSignals` slices around the claim).

**Which files:** `cleat/runtime_signals.go`, `docs/reference/sdk-api.md`, the new tests (and a `testdata` fixture only if T1 needs a guest), one changelog fragment, `scripts/skip-ledger.d/` fragments if a dialect-specific test is added.

## Acceptance

- The change the task describes is made, and **nothing else**: the PR says which files it touched and why each is needed.
- Each new test is shown **red on the code before your change and green after**: name the test, the command, and the failing line you saw. A red for an unrelated reason proves nothing.
- Every claim in the PR body is READ, MEASURED or UNMEASURED, with its place or command.
- The pre-push guards above were run, and the PR body lists each with its result line.
- Every container you started is gone (`docker ps -a` shows none of yours), and the PR body says so.

CONTRACT.md is binding and wins where this file and it disagree.

## Every task in this repository

- **Read `CLAUDE.md` first, and its section "Rules every PR follows (including clew tasks)" in full.** It is binding. In short:
  - the repository is public: no internal paths, no commercial or strategy words, no exploitation detail, no names of people or internal sessions;
  - every claim is labelled (below);
  - a user-visible change needs a `changelog.d` fragment, anything else a `no-changelog: <reason>` line.
- **Develop only.** The PR targets `develop`, milestone 0.7.0. Nothing touches `release/v0.6.1` or any release branch.
- **This machine is shared.** Never run `go clean -cache`, `-modcache` or any prune. Never touch a container you did not create, and never a `ws1-*`, `ws-cleat-*` or `wt*` container. **Start at most one database container at a time, PostgreSQL only,** name it `cleat-<this task id>-<random>`, and remove it with `docker rm -f -v` when you are done, and on every exit path. **Disk gate: do not start the container if free disk is below 55 GiB** (read it with `df -k /System/Volumes/Data`), **and if it falls below 50 GiB while the container runs, remove the container and stop**, and say so in the PR body. Say in the PR body what you created and that you removed it. No MySQL or SQL Server container, no matter what a test would like.
- No `.github/workflows/` edit: the token can't push one.
- Commits keep their `Signed-off-by` line. Add no other trailer.

## How claims are marked, and how the review treats an unmarked one

Every statement in the PR body, in a code comment you add, and in a test's name or comment that says what the system does is labelled one of:

- **READ**: you read it in the code at the head you branched from, and you name the file and the function or line;
- **MEASURED**: you ran it, and you say the date, the command, and what it printed (the failing line, then the passing line);
- **UNMEASURED**: you did not run it, and you say what would measure it.

**A claim without one of these labels is a BLOCKER in review.** So is a MEASURED that names no command, and a READ that names no place. A "the test fails without the fix" that you did not see fail is UNMEASURED, not MEASURED.

## How the review gate works, so you can finish in one round

Two reviewers read the PR. A round loops back to you only when any reviewer raises a **BLOCKER**, or when the reviewers together raise **more than 3 SHOULD_FIX**. Up to 3 SHOULD_FIX pass and are carried forward. A task that is still blocked after 3 rounds is escalated to a person and stops. So: fix **every** BLOCKER in the round it is raised, with the change the reviewer asked for or with an argument the reviewer can check, and do not leave more than 3 SHOULD_FIX open. Do not answer a BLOCKER with a longer explanation of the same unmarked claim.

## Run these before the FIRST push

CI scans the whole tree, and a targeted `go test` does not. Before the first push, run all of these on your branch and put each command and its result line in the PR body:

1. `scripts/ci-check.sh`;
2. `scripts/check-plan-references.py --self-test` and `scripts/check-plan-references.py` (the Lint job's "Plan cross-reference guard"; a document or comment that names a file, test or section that does not exist fails it);
3. `scripts/check-skips.sh`, `scripts/check-skip-budget.sh` and `scripts/check-test-only-code.sh`;
4. the repository's pinned lint, at the version the Lint job pins (read it from the job);
5. every package whose test files you touched, whole (`go test ./<pkg>/ -count=1`), not only `-run` of your new test;
6. **for any test that ranges over `registeredBackends` or is written for one dialect:** run it once per dialect that you can run **with only that dialect's DSN set**, read the skip names it prints, and add the 4-line `scripts/skip-ledger.d/` fragment in the same commit. A test that skips in the multi-database job skips there for a reason you must name.

A guard you could not run is UNMEASURED: say so, and say why.

