cleat#4747: measure whether a run held by the resident set takes the update wake of a WaitForEvent (test-only)

The host-side interruption of a `WaitForEvent` (cleat#4539) is tested only on runs the worker parks. A worker can instead hold a run resident while it waits, and the design says only a signal wakes a held signal wait, not an update. This task measures what a held `WaitForEvent` does with an update, and pins the answer, with no product code changed.

## For this task

**Serial hold, first line: this task adds NEW test files in `engine/` (beside the resident-set tests and the `WaitForEvent` interruption tests) and one changelog-free documentation edit; it changes NO product code. It must not run beside another task that edits `engine/resident.go`, `engine/park.go` or the `WaitForEvent` interruption files (`engine/wait_for_event_interrupt.go`, `engine/wait_for_event.go`). If you find another open pull request that changes one of those files when you start, stop and say so in your result.**

**Deliverable: one PR to `develop`** (`Refs #4747`, `Refs #4539`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4747" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It answers one question with a measurement: when a run is HELD by the resident set while it waits in `WaitForEvent`, and an update arrives, when is the update handled, for an update that arrives inside a slice (check I) and for one pending when a slice expires (check F)?** Whatever the answer, the PR states it with the numbers; a surprising answer is a RESULT, not a failure of the task.

## Background (READ at `develop`; confirm each place at your head and say in the PR what differs)

- **The issue is cleat#4747** (read it first). The design's own line: `docs/design/wait-for-event-update-delivery-spike.md` line 18, "UNMEASURED: whether a worker that holds the run resident takes the same wake ... A worker test with a wake source would measure it."
- **What a held run is** (`docs/design/resident-suspended-runs.md`, its status line and the section on holding a signal wait): a run in a durable sleep or in `await_signals` can stay resident in memory instead of suspending; **only timers and signal waits can be held; promises, children and updates are not** (`engine/resident.go` lists the update kind among those with no wake source, refused for its kind). A held signal wait is woken by a **recheck inside one hold**: the call supplies `parkRequest.Recheck`, a pure non-consuming read (`PollSignal` for each awaited name); the hold runs it once at once and then every `RecheckInterval` (the worker's `--poll`), and returns `parkWoke` only when it finds a delivery. The default window is `max(10 s, 10 x 500 ms)`, so at the defaults only a wait with a timeout up to about 10 s is held.
- **Why this matters for the interruption.** One slice of a `WaitForEvent` is one `await_signals` (the design says `wait_for_event`'s wrapper funnels into `DurableAwaitSignals`: READ it, `TestEverySignalWaitIsBuiltByTheOneStepThatSuppliesItsRecheck`). **INFERRED, NOT MEASURED:** a held slice is woken by a signal delivery, not by an update, so an update that arrives during a HELD slice does not wake the run; the run wakes at the slice's own deadline, and at that wake check F (part 2, cleat#4746) is what hands the update to the guest. If that is right, the interruption inside a held slice behaves as check F does, up to one slice late (READ the recheck schedule in `engine/wait_for_event.go` for the slice length), and **check I never fires for a held run**. The task measures this; it does not assume it.
- **The two checks** (READ `engine/wait_for_event_interrupt.go`, `ABI.md` section 2.61): check I (inside a slice: the await row is the last visible row, unanswered and unexpired, no update open in this execution, the worker not stopping); check F (at the frontier: a slice has expired and an update is pending, before an await is recorded). Both are for a guest that links `cleat_wait_for_event_resumable`.

## For this task

**What to do, in this order (READ each place at your head first; commit and PUSH after each item, so a stopped phase loses at most one):**
1. **READ how the existing resident-set tests build a held run and a wake source without a database**, and how a test drives a `WaitForEvent` guest on the engine (`engine/a_held_signal_wait_rechecks_the_store_inside_one_hold_test.go`, `engine/a_woken_held_run_is_gated_test.go`, `engine/an_await_signals_parks_test.go`, `engine/a_held_run_meets_its_own_limits_on_real_wasmtime_test.go`, and part 1's and part 2's drivers: `engine/an_update_during_a_wait_for_event_waits_for_the_wait_test.go`, `engine/check_i_interrupts_a_wait_for_event_test.go`, `engine/check_f_interrupts_a_wait_for_event_test.go` if merged at your head). Say in the plan which harness you will use and why. **Prefer no database** (a fake store with a wake source, or the in-memory store the existing tests use); one PostgreSQL container only if the held path cannot be driven without a real store, said in the plan first.
2. **Measure, in this order, and record each result as a number (the virtual or real time of each event):**
   a. A held `WaitForEvent` (residency on, the window large enough to hold the slice) with **no update**: it is held, a signal (the awaited event) wakes it in place, and it returns the event. (This shows the harness holds a `WaitForEvent` at all: if it does not (the wait is refused for a reason: READ the refusal label), that is the answer for the whole task: record the refusal reason and stop measuring the rest.)
   b. **An update arrives inside a held slice** (check I's case): when is it handled: at its arrival, at the slice's end, or at the wait's end? How many `update_received` events; does the wait still end at its original deadline?
   c. **An update pending at the instant a slice expires** (check F's case) on a held run.
   d. The same three on a PARKED run (residency off) in the same harness, as the control.
3. **Pin each result as a test.** For every row, write the test with the behaviour the design intends (the update is handled at the wake that follows it, the wait ends at its original deadline). **If the held-run result differs, do NOT change product code and do NOT leave a red test:** convert that row to a **known-limit pin** in the style of `TestKnownLimitCleat4539...` (it asserts the measured behaviour and its comment names the intended behaviour and cleat#4747), so the suite stays green and the gap is visible. State per row: INTENDED = MEASURED, or the gap.
4. **Document the result** in one place: a short section in `docs/design/wait-for-event-update-delivery-spike.md` ("Held runs, measured 2026-12-03": the table of rows with the times, replacing the UNMEASURED lines 18 and 42's held-run part with a pointer to it), and nothing else in `docs/`. **If the result is a gap, file nothing yourself: the PR body ends with a proposed issue title and body for the maintainers.**

**The tests, each with its mutant (apply the mutant to the working tree only, watch the test go red for the stated reason, restore it and show it green):**
- **a (held, no update):** mutant: residency off in the harness (the run suspends instead of holding): red.
- **b and c (held, update):** the test must fail if the update were handled at the wrong moment: mutant: delay the update's delivery by one slice in the harness: red. **Mutant: check I off (part 1) and check F off (part 2):** the rows that depend on each go red or are shown not to depend on it (state which).
- **d (control, parked):** equals part 1's and part 2's measured results; mutant: check F off: red.
- **No new `t.Skip`, no committed binary, no product code.** Run `scripts/check-skips.sh`, `scripts/check-test-only-code.sh` and the engine whole-package guards BEFORE the first push, and say what they printed.

**The time.** The implementation phase has a hard limit of 180 minutes. **After reading, estimate the total in the plan and CUT to fit 120 minutes** in this order: step 2a and the harness, 2b with its test, 2c, 2d, step 4; say what you cut and mark it UNMEASURED in the PR.

**What the PR body must say:** **a table that says, for EACH of the four rows (a, b, c, d), whether it measured a run really HELD in the resident set (the run is admitted by the resident set and the hold is observed: the held-run gauge or the hold's own admission, said how) or only SIMULATED the held path (a fake that stands in for the hold), so that nobody reads a simulation as the held case; a row that could not be driven with a real hold says so and is UNMEASURED for the held case;** the harness chosen and why; every row's measured times; every test with its mutant and the output that went red; the guards' output; INTENDED versus MEASURED per row; the proposed issue text if there is a gap; every claim READ, MEASURED or UNMEASURED; any container and its removal; and **what is not done: any product-code change, the wake source for updates, a held update wait, the Rust/Java/TypeScript halves.**

**Not in this task (each named in the PR body as not done):** any change to `engine/resident.go`, `engine/park.go`, the wait or interruption files, the SDKs, `ABI.md`, `docs/how-to/*` or `docs/reference/*`; a wake source for updates (that is a design and a separate task if the measurement shows it is needed).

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

