cleat#4539: an update pending when a wait's slice expires is handled at that wake (host-side interruption, part 2: check F, the held run, replay)

**Serial hold, first line: this task works on the engine's wait and replay path (`engine/wait_for_event_interrupt.go`, `engine/wait_for_event.go`, `engine/an_update_interrupts_a_wait.go`, `engine/step_dispatcher.go`, `engine/step_dispatcher_run.go`) and on `ABI.md`. It must not run beside another task that changes any of them. If you find another open pull request that changes one of those files when you start, stop and say so in your result. It does NOT edit `docs/how-to/call-an-update.md`, `docs/reference/sdk-api.md` or any SDK source.**

## For this task

**Deliverable: one PR to `develop`** (`Refs #4539`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4539" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **After it, an update that is pending at the moment a slice of a `WaitForEvent` EXPIRES (before the loop records its next await) is handled at that wake, not when the whole wait returns, for every guest that links `cleat_wait_for_event_resumable`.** It is the host side only: no SDK source changes, and `ABI.md` changes only where it states the check.

**What part 1 (merged, cleat#4737, commit `5a499358`) already is, READ at your head and confirm:** `ABI.md` section 2.61 defines the import `cleat_wait_for_event_resumable` (13 parameters: the eight of `cleat_wait_for_event`, `timeout_ms`, `deadline_ms`, `start_attempt`, `out_ptr`, `out_max_len`; return packing as `cleat_call`). It returns **call-error code 9** with `errCode` 0 when the host interrupts the wait, and then the buffer holds `D,K` in decimal text: `D` the absolute durable deadline (unchanged however many times the wait is interrupted), `K` the attempt to continue from. The host interrupts only inside a slice (check I: the claim found nothing, the await row is the last visible row, unanswered and unexpired, no update is open in this execution, the worker is not stopping). The SDK's job is a loop: call; on code 9 dispatch the pending updates (a poll at the real frontier, which lands on the wait's own await row); call again with `deadline_ms = D` and `start_attempt = K`; any other outcome is the wait's result. The Go SDK's loop is `cleat/runtime_signals.go`, `WaitForEvent`. **The old import `cleat_wait_for_event` still exists and never returns code 9**, so a guest built before this change runs on a new worker unchanged and keeps the old behaviour; a guest built WITH the new import needs a worker of this release (the host registers only the imports a module asks for): part 1's changelog fragment `changelog.d/4539-a-go-guest-built-with-this-sdk-needs-a-worker-of-this-release.md` says that for Go, and each half says it for its SDK.

## Background (READ at `develop`; the prototype is `origin/feature/cleat-4539-spike-h-prototype`, b86e70b7: read it, do not merge or cherry-pick it)

- **Check F, from the prototype** (`engine/wait_for_event_interrupt.go` there, the function `interruptForUpdate`): at the FRONTIER, a fresh claim answered `found:false` and a request is pending, so the loop returns code 9 **before recording an await**, and the SDK's poll is a plain fresh poll. On replay the decision is read from the history, never from the store: F is "the claim is followed by an `update_received`" (compare check I: the claim is followed by an `await_signals` followed by an `update_received` marked `UpdateInterruptsWait`). Part 1 built check I and left F's slot: the file's own header says "There is no check at the frontier here ... that is the next part of cleat#4539, and its slot is the spec's Fresh, which answers 0".
- **The one thing part 1 says part 2 must change:** "Part 2 will reorder check I's gate (`rec.EventType != EventTypeAwaitSignals` returns before F's `update_received` case could be read)" (part 1's PR body, Not done). READ `peekWaitInterrupt` in `engine/wait_for_event_interrupt.go` and the spec in `engine/step_dispatcher.go` (the `Peek` hook part 1 added, and the refusals `validate()` makes of a Peek spec) and decide the smallest change that lets F read a replayed `update_received` at the step without breaking check I. Do not change check I's behaviour.
- **What F must not do:** it applies only to a resumable call, only when no update is open in this execution, the worker is not stopping, and the run is not in a defer segment (the same refusals check I makes: reuse the same helper, do not copy the conditions). A wait made inside an update handler is not interrupted by its own request.
- **The held-run case (the spike left it UNMEASURED):** a run held by the resident set (READ `engine/park.go` and `docs/design/resident-suspended-runs.md`) takes the same wake: an update that arrives while the run is held must be handled at its wake, with the wait's original deadline kept.
- **The replay extras part 1 left:** a history written by the new code replays to the same outcome and the same checksum chain **with the store emptied** (the decision is read from the history, not the store), for check I and for check F; and with the store holding a DIFFERENT request than the one that interrupted.

## For this task

**What to do, in this order (READ each place at your head first; commit and PUSH after each item, so a stopped phase loses at most one):**
1. **Check F** in the engine, and the reordering of check I's gate it needs. The `D,K` buffer, the `K` and the deadline are exactly what part 1 returns for check I (READ how `K` is derived; F's `K` is the attempt the next call starts at, and the SDK's loop is unchanged).
2. **The held-run test,** database-free if it can be built (READ what the resident-set tests use: a worker-level test with a wake source and a fake store); if a real store is unavoidable, say so in the plan, then one PostgreSQL container under CONTRACT.md's rule; if neither can be done in the time, say UNMEASURED in the PR and do not claim the held case.
3. **The replay tests** (emptied store; a different request in the store), for I and F.
4. **`ABI.md` section 2.61** (state check F, and where it applies and does not) and **one changelog fragment**: `ABI.md` and the changelog are the only documents this task edits.

**The tests (write each, then falsify each: apply the stated mutant, watch it go red for the stated reason, restore it and show the unmutated test green; mutants are applied to your working tree only).** Put them in the style of part 1's tests (`engine/an_update_interrupts_a_wait_for_event_test.go`, `engine/check_i_interrupts_a_wait_for_event_test.go`):
- **Check F end to end:** an update created at +5900 ms into a `WaitForEvent` whose slice expires at +6000 ms is handled at the +6000 wake, not at the wait's end; the wait still ends at its ORIGINAL deadline. **Mutant: F disabled: red.**
- **F does not fire when it must not:** an open update in this execution, a stopping worker, a defer segment, a non-resumable call (the old import: never handed code 9). **Mutant: each gate removed in turn: red.**
- **Check I is unchanged:** every part-1 test stays green, unedited; **mutant: the gate reordering swapped back: F's replay case unreachable: red.**
- **The held run:** as item 2. **Mutant: the interruption skipped on the held path: red.**
- **Replay:** the history with the store emptied replays to the same outcome and checksum chain for I and for F; with a different request in the store it is unchanged. **Mutant: the replay arm reads the store: red.**
- **No new `t.Skip`, no committed binary over a few hundred KiB.** Run `scripts/check-skips.sh`, the stop-site and ABI guards (`engine`, `wasm`, `cmd/cleat`) and `scripts/check-doc-consistency.sh` BEFORE the first push and say what they printed.

**The time.** The implementation phase has a hard limit of 180 minutes. **After reading, estimate the total in the plan and CUT to fit 150 minutes** in this order: item 1 with its F end-to-end and gate tests, the replay tests, item 4, then the held-run test; say what you cut and mark it UNMEASURED in the PR.

**Every claim in the PR body is READ (a place), MEASURED (a command and its output) or UNMEASURED.** The PR body states, with the output, the whole-package results and the guards run, each test with its mutant and the red line it produced, and what is not done. **What is not done: the Rust, Java and TypeScript halves, the Python binding, design P, any workaround, and the shared documents `docs/how-to/call-an-update.md` and `docs/reference/sdk-api.md` (a docs task follows the SDK halves).**

**Not in this task (each named in the PR body as not done):** any SDK source; `docs/how-to/call-an-update.md`, `docs/reference/sdk-api.md`, `docs/how-to/design-an-application-on-cleat.md`; the other waits (`AwaitSignals`, `Sleep`, `AwaitPromise`); any change to `engine/updater.go`, `engine/signaller.go` or the replayer beyond what the history-based decision needs (say which under "Deviations"); any store file or migration.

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

