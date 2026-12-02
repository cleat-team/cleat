cleat#4539: step 2 spike: an end-to-end known-positive for an update that arrives during WaitForEvent, evidence on the two candidate engine designs, and a prototype of one

Step 1 of #4539 (the Go SDK dispatches updates already pending before `WaitForEvent`) has merged. What is left is the engine's own cause: an update that arrives during the wait is handled only when the wait returns. There are two candidate designs and a maintainer will choose between them. This task is a spike that gives that choice evidence: it shows the problem end to end for the first time, measures what each design would cost, and prototypes one against the same test. It does not fix the issue and does not choose.

## For this task

**Serial hold, first line: this task works on the engine's replay, poll and wait path (`engine/wait_for_event.go`, `engine/an_update_interrupts_a_wait.go`, `engine/updater.go`, `engine/step_dispatcher.go`, `engine/step_dispatcher_run.go`, `engine/replayer.go`, `engine/signaller.go`). It must not run beside another task that changes any of them. If you find another open pull request that changes one of those files when you start, stop and say so in your result.**

**Deliverable: one PR to `develop`** (`Refs #4539`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4539" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **It is a SPIKE: the PR carries tests, a fixture and a results document, and NO change to the engine or any SDK source.** The prototype lives on a pushed branch that is NOT merged and has no pull request. **It does not fix #4539, and neither its text nor its changelog entry (if one is needed) may say it does.** Its purpose is to let a maintainer choose between two engine designs with evidence. **It does not choose.**

**Background, READ first (and confirm at your head; say in the PR what differs).** Read issue #4539 and the merged pull request #4722 (step 1: the Go SDK's `WaitForEvent` now dispatches updates that were already pending BEFORE the call). What is left is the issue's first cause: `wait_for_event` is a host loop (`engine/wait_for_event.go`), each iteration records a `plugin_call` (the claim) then an `await_signals` slice, and the SDK's `poll_update` runs before the host call, so on every wake it lands at the history's FIRST `plugin_call` and answers "nothing found" without consuming anything (`ForeignFirst`, `engine/updater.go`; `engine/step_dispatcher.go`). The hook that lets a poll cross a wait row (`pollOverWait`, `engine/an_update_interrupts_a_wait.go`) fires only when the poll's NEXT row is a wait row, and a `plugin_call` is not one. **An update that arrives while a run is inside `WaitForEvent` is therefore handled only when the wait returns; nothing end to end has ever shown it, because no fixture drives a real guest against a claim-shaped plugin** (the issue says so: its measurement is hand-built histories).

**The two designs (describe them in your results as designs; do not name a preferred one anywhere):**
- **P, engine-only.** Extend the `OverWait` hook so a poll crosses a loop prefix `[plugin_call found:false, await_signals]*` that ends in an unanswered, unexpired `await_signals`, consumes it, and delivers at the frontier recorded with the existing `UpdateInterruptsWait` marker; the replay arm crosses a variable number of pairs; the carried deadline becomes the loop's deadline and attempt count.
- **H, host-side interruption.** At each wake the host loop checks for a pending update; if there is one it returns an "interrupted: update pending" outcome to the SDK together with the REMAINING budget and next attempt number; the SDK then runs its ordinary `DispatchUpdates()` (a poll at the real frontier) and calls the host again with the remaining budget. On replay the host decides from the history and never reads the store for a recorded decision.

**What to do, in this order (each item's result goes in the PR body, labelled READ, MEASURED or UNMEASURED):**
1. **The wake path, by reading, first.** READ how an update's arrival wakes a run that is suspended inside a long `await_signals` slice (the insert path, `CreateUpdateRequest` in `engine/store_promises.go`, and what makes the run claimable again, on each dialect). **If an arrival does NOT wake a run suspended in a slice, the defect is bigger than the issue says (the run would not even replay): say so first in the PR body, before anything else, because it changes what any design must do.**
2. **T0, the end-to-end known-positive, on `develop`.** A purpose-built Go guest fixture (READ `testdata/updatedispatch/main.go` and `engine/an_update_that_arrives_in_a_wait_is_delivered_test.go` first, and reuse their style) that registers an update handler recording the update, then calls `WaitForEvent` against a claim-shaped test plugin (a function that answers `{"found":false}` until a flag is set) with signal names it owns and a timeout of 60 s. **The update must arrive DURING the wait, after the run has suspended in it** (step 1 already covers an update pending before the call). Measure the time from the update's creation to the moment its handler runs and its promise resolves, with the wait's own timeout as the upper bound. **Rows: (a) one slice (the update arrives during the first wait); (b) several slices (the update arrives after the recheck schedule has produced at least three expired slices; use a short schedule through an existing TEST seam if one exists. **If no such seam exists, that row is UNMEASURED, you say why, and you add NO seam to production code: this is a spike with no engine change, and a row that would need one stays unmeasured.)** Use the lowest-cost shape that can show it: READ how the engine's own end-to-end tests drive a guest with a fake or in-memory store; use a real worker and one PostgreSQL container only if nothing cheaper can show it, and say why. **On `develop` T0 must show the limit (the update waits for the wait to return, or for its timeout); that number is the known-positive for everything below. If it does NOT show the limit, say so first in the PR body: the issue is then different from what it says.**
3. **Keep T0 in the PR as a test that pins the limit**, named and commented as pinning a known limitation of #4539 so a later engine fix removes or inverts it deliberately, passing on `develop`. Its measured times are printed, and its timeout and any wait are bounded: it never sleeps to "let it settle".
4. **The hazard in P, shown without building P.** A guest that polls (at any dispatch point), then makes its OWN `PluginCall` claim followed by its OWN `AwaitSignals`, leaves rows `[plugin_call found:false, await_signals]` that the loop in `wait_for_event` also writes. **Show, with a test on `develop`, that the two histories carry the same rows (what differs, if anything, in the recorded fields)**, so that a hook that crosses "any such pairs" could not tell the guest's own call from the loop's. If a field does tell them apart, say which and why P could use it.
5. **A prototype of H against T0, on a pushed branch that is NOT merged** (name it `feature/cleat-4539-spike-h-prototype`; open no PR for it; the PR body names the branch and the commit). **Host half in the engine, and the Go SDK half only** (Rust, Java and TypeScript are READ, not built). **If the push of that branch is refused (it is not your task's own branch), item 5 is CUT: say so in the PR body and mark everything it would have shown UNMEASURED. Do not work around a refused push with a pull request, a different repository, or a branch carried inside the PR branch.** The same T0, with its expectation inverted for the prototype, **is red on `develop` and green on the prototype: show both outputs.** Then the deadline test: an update that arrives at 40 s of a 60 s wait; the wait still ends at 60 s of the ORIGINAL start, not 100 s (**mutant: drop the remaining-budget argument; show it red**). Then: **a guest built without the new outcome, run on the prototype's host, is never handed it, even with an update pending (the update then waits as today)** (mutant: always return the new outcome; show the old guest fail visibly).
6. **The guards H must pass, on the prototype.** Run `engine/abi_pack_property_test.go`, the SDK parity guards (`java_sdk_stop_bit_parity_test.go`, `stop_correspondence_guard_test.go`, and any other guard that counts stop sites or ABI regions: grep for them), and the whole `engine` package with no database DSN (0 failures, 0 package failures, 0 `build failed`; the tests that need a backend report `no backend ran`, and you say which). **For each guard say what it does to H as built: passes, or fails and why.** Say whether an iteration that returns mid-call interacts with `refuseIfSuspendedWith` and the defer-segment paths (READ, and a test if the prototype can show it).
7. **What P would need (READ only, no prototype):** every file and guard P touches that H does not (a new persisted field or marker, `engine/store_events.go`, `engine/compaction.go` in both directions, the three dialects), and what an old worker does with a history that carries it (the rollback property).

**What the results document must say:** the wake-path finding; T0's numbers; the hazard result; for each design, **what it changes, what it risks, what it costs in files and guards, and what is UNMEASURED**, side by side; the prototype's evidence; and **that a maintainer chooses between P and H, and who deletes the prototype branch and when: a maintainer deletes `feature/cleat-4539-spike-h-prototype` after that choice is made, so an unmerged branch is not left orphaned**. **Do not state a preference in the document, a code comment, a test name or the PR body.** Report the evidence that favours each, and the evidence that is missing for each.

**Not in this task (each named in the PR body as not done):** merging any engine or SDK change; the P prototype; the Rust, Java and TypeScript halves of H; the recheck schedule (`eventRecheckMs`, `eventRecheckMaxMs`); `Plugins::await_event` and `Plugins::await_webhook`; any workaround for the issue; cleat#4535 (a different defect on the same replay path, merged).

**Before the first push of the PR branch:** the whole-package runs of `engine` and any package your tests touch, with no database DSN set where the tests allow it (0 failures, 0 package failures, 0 `build failed`), the pinned lint, and the repository's tree-scanning guards. **A new `testdata` Go fixture is covered by two guards (`cmd/cleat/every_go_fixture_survives_verification_test.go` and `scripts/skip-baseline.txt`'s derived baseline): run `scripts/check-skips.sh` and the fixture test BEFORE the first push, and say what they printed.** Any test written for one dialect is run once with only that dialect's DSN set, its skip names are read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit.

**Time.** The implementation phase has a hard time limit of 180 minutes, and a stopped phase loses everything not committed. After T0 (item 2) **estimate the total wall time in the plan and CUT the list to fit 150 minutes, in this order of importance: items 1, 2, 3, 4, then 5, then 6, then 7; say what you cut.** **Commit and PUSH after each item** (the PR branch for items 1 to 4, 6's results and 7; the prototype branch for 5), so a stopped phase loses at most one item. If the phase is cut, the PR body says which items are missing and marks them UNMEASURED.

**Which files (PR branch):** the new fixture and the new tests, one results document (READ `docs/` for where design records and measurement records of this kind live, and name the place you chose), and `scripts/skip-ledger.d/` fragments if a dialect-specific test is added. **No file under `engine/`, `cleat/` or any SDK directory other than new test files and the fixture.**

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

