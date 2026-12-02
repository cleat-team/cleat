cleat#4535: replay does not read an operator's audit rows (re-replay, force-fail) as the guest's own records

An operator's `re-replay` of a failed run appends an audit row to the run's history, and replay then reads that row as the guest's own next record: the run fails again with `replay divergence ... expected call, got admin_action`, or an await answers a timeout that never happened. This task makes replay treat the operator's audit rows as invisible to the guest. It is the replay path of every run.

## For this task

**Serial hold, first line: this is replay-core work on the engine. It must not run beside another task that changes the replay path or the update-wait path (`engine/step_dispatcher*.go`, `engine/replayer.go`, `engine/signaller.go`, `engine/updater.go`, `engine/an_update_interrupts_a_wait.go`). If you find one in flight on the repository's open pull requests when you start, stop and say so in your result.**

**Deliverable: one PR to `develop`** (`Refs #4535`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4535" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **A run that an operator re-replayed (or force-failed and then re-replayed) replays its guest from the recorded history without tripping over the operator's `admin_action` audit rows.** This is the engine's replay path of every run: **plan review matters most here; the plan must be complete before any code is written.** Read the issue #4535 and all its comments first.

**Read first:** the issue and its comments; `engine/admin_ops.go` (`ReReplay`), `engine/store_admin_rereplay.go` (the three store arms: PostgreSQL, MySQL, SQL Server) and `engine/store_admin.go` (how the audit event is built: its event type, its `Op`, its timestamp); `engine/replayer.go` (`advanceReplayStep`), `engine/step_dispatcher.go` and `engine/step_dispatcher_run.go` (`replayRun`), `engine/signaller.go` (`DecodeRun`, the polls and their per-position ordinals for cancellation), `engine/updater.go`, `engine/an_update_interrupts_a_wait.go` (`pollOverWait`), `engine/lifecycle.go` (`Now`, `Random`), `engine/stop_at_last_stoppable.go`, `engine/compaction.go` (the `admin_action` arms), and the characterization tests that were merged for this issue: `tests/chaos/a_failed_run_re_replayed_characterization_timing_test.go`.

**What is MEASURED (the merged characterization tests, PostgreSQL, real worker, three repetitions each, identical every time; the issue's own comments add one earlier run; read the tests and their pinned values, do not copy this table as your own measurement):**
- **A3d, the issue's device** (a stored checksum corrupted, then restored): re-replay answers 200 `queued_for_replay` and the run fails again with `replay divergence at step N: expected call, got admin_action`, in two shapes (`call, await, call` at step 2; `call, sleep, call` at step 1). In the await shape the await takes its MISS branch: a timeout that never happened.
- **A3b, a force-failed run re-replayed:** the history is `[call A, await, admin_action force_fail, admin_action re_replay]` and replay meets BOTH audit rows; it fails again with the same divergence. **So the rule cannot be "skip the re-replay row": it covers the force-fail row too.**
- **A3a, a run that failed on a recorded call error:** re-replay fails again with the SAME recorded error and does not perform the earlier calls again. That is the recorded error replaying and is **not** this defect: it must keep failing that way after the fix.
- **A3c (the wall-clock ceiling) could not be reached** on that head (UNMEASURED); do not claim it.
- Not measured at all: MySQL, SQL Server, a second re-replay of a run that already failed again, a run held in memory, any other history shape.

**The cause, READ (confirm each at your head and say in the PR what differs):** `ReReplay` resets the run to `ready` and appends ONE `admin_action` audit row after the last recorded row. Replay is positional. A single-record call reads `history[stepCount]` and, on a row that is not its own, reports the divergence. A multi-record call (every await) reads its whole run forward (`replayRun`); the audit row is a foreign row that ENDS the await's run, and `DecodeRun` answers that as a timeout that never happened, a wrong ANSWER and not only a divergence. The polls for cancellation, for an update, and the await's no-wait poll answer "nothing here" at an audit row without consuming it and without leaving replay: a run re-replayed with a cancel requested is told "not cancelled" by every poll between its last recorded call and its next recording call. **Read the polls and say whether that last sentence is true at your head.**

**The design to build (a design, not a measurement; the plan may propose something better, and must say why):** **an operator audit row is invisible to the guest.**
1. **One choke point for the cursor, EAGER.** After a record is consumed, and once at the start of a session, any run of operator audit rows that a re-replay can leave behind the cursor is consumed too, with the full bookkeeping `advanceReplayStep` does (step count, checksum chain, the step callback) **except that it does not move the durable clock** (the audit row's timestamp is the operator's wall clock, possibly hours later: it must not become the "previous row" for `Now()` and must not set `nowMs`). **Eager, not lazy:** fresh rows are written at the step the cursor is on, so a step that could record at the frontier, including a poll that answers true, must already be past the audit row; and the poll ordinals are counted per step position, so skipping lazily inside one poll moves later polls to a new position in the middle of a run and a later replay would answer a poll differently from the execution that wrote the history. **The plan must work that case through with the real ordinal code (`poll1; sleep; poll2; call`, the audit row at the history's end) and the PR must show the test.**
2. **The set of rows.** **Read the stored operation constants** (`adminActionReReplay` and the force-fail one: the stored values print with an underscore, `re_replay` and `force_fail`; **do not copy a string**), and **read whether `force_complete` and the audit row of a resolved step can be met by a re-replay at all** (say what you read; if one can, include it; if one cannot, say how you know). **A row that is mid-history, not only trailing, is real** (a re-replay that gets part-way and fails again, then a second re-replay: `[..., audit1, new rows..., audit2]`): a "strip trailing audit rows at load" shortcut does not handle it.
3. **One helper for look-ahead** (`nextVisible`), used by every reader that looks AHEAD of the cursor: `replayRun`'s loop, `pollOverWait` (it tests that the wait row is the LAST row and reads the row after it: a trailing audit row must not stop an update being delivered over a re-replayed wait), the `OverPending` path, the `unreadAtForeign` count, and `Now()`'s previous-row read. **The plan lists EVERY reader of `s.history[` and of `stepCount` in `engine/` (a table: file, line, kind: cursor reader / look-ahead reader / writer, and what the change does at it), produced by a search whose command is in the PR body, and the PR shows that search again at the final head.** Single-record readers are covered by the choke point; say which.
4. **Nothing new is persisted:** no event type, no field, no migration, no compaction code. A re-replay audit row already stored by an older version must be read correctly by the new code; a history written by the new code must be read as before by an old worker (the audit row was always there). **Read the compaction arms for `admin_action` and say whether the row keeps its operation through expansion.**
5. **`Random`:** it is seeded from the workflow id and the step count; after an eager skip every replay agrees with every other, and the re-replay execution's values between the last record and the next differ from the failed execution's. Nothing recorded depends on them. **Say what you READ and pin the actual behaviour with a characterization test, labelled as one.**

**The tests (write each, then falsify each: remove the fix or apply the stated mutant, watch it go red, read why):**
- **T1, the differential property test (the test that finds the site nobody listed).** For every golden history the engine tests already carry, replay it once as written and once with a re-replay audit row inserted after row i, for EVERY i including the end, and with two audit rows. The guest-visible sequence (every answer, every recorded row, the final result) must be IDENTICAL; `Now()` and `Random` between rows are compared in T4. Mutants: (m1) remove the cursor choke point; (m2) keep it and delete the look-ahead helper from `replayRun`; (m3) delete it from `pollOverWait`. **Each must go red in a DIFFERENT case, and the failure text must name the site and the i.**
- **T2, the measured shapes on a real worker (PostgreSQL).** The merged characterization tests are the known-positive: **run them first on `develop` and show they reproduce `expected call, got admin_action`.** After the fix the A3d and A3b shapes complete (re-pin them DELIBERATELY: the characterization file says a fix must change its pins on purpose; change the pins, keep their reproduction commands, and say in the PR body what each pin was and is). A3a must still fail with the same recorded error and without performing A and B again. The two-update `AwaitSignals` loop, which completed before, must still complete.
- **T3, polls.** (i) A cancel requested, the run failed with the history ending at k, re-replayed: the first cancellation poll answers TRUE and records ONE `cancellation_observed`; a later replay answers the same. (ii) The ordinal case: `poll1; sleep; poll2; call` with the cancel requested between the polls, replayed twice: the answers must be identical. **Mutant: skip lazily inside the poll step; case (ii) must go red on the second replay.** (iii) An update pending with a re-replayed wait is delivered. Mutant: drop the helper in `pollOverWait`.
- **T4, the clock.** `call A; sleep 4s; call B`: the re-replayed run's sleep is anchored on A's timestamp and not on the audit row's (show the measured delay; with the audit's clock fed in, an immediate re-replay would wait a fresh 4 s). `Now()` before and after the audit is unchanged.
- **T5, compaction.** A history with an audit row inside a compacted region, expanded and replayed, identical to the uncompacted history; include a `cancellation_observed` in the same history.
- **T6, every dialect.** `AdminReReplay` has three store implementations. A real-store test over `registeredBackends`: re-replay a run, claim it, complete it. **Run once with only the PostgreSQL DSN set and read the skip names; MySQL and SQL Server run in the pull request's CI jobs: quote each job's line and its skip names, and do not call a dialect passing before its job has run.** Add the 4-line `scripts/skip-ledger.d/` fragment for each dialect-bound test in the same commit.
- **T7, a second re-replay:** `[..., audit1, new rows..., audit2]` completes.

**Before the first push:** the whole-package runs of `engine`, `cmd/cleat-worker`, `tests/chaos` build (untagged and with the `chaos timing` tags compile) with no DSN set (0 failures, 0 package failures, 0 `build failed`), the tree-scanning guards (`scripts/check-skips.sh`, the fixture tests), the pinned lint. **A replay benchmark:** if the repository has one (read `benchmarks/` and the engine's `Benchmark` functions), run it before and after on the same machine and put the two numbers in the PR body; the change adds one comparison per consumed record: if there is none, say so and mark the cost UNMEASURED.

**What the PR body must say:** the cause and each READ with `file:line`; the table of readers of `s.history[` and `stepCount` and the search that produced it (twice); the decisions of item 2 and what you read for `force_complete`; each test with its mutant and the output that went red; what the characterization pins were and are; per dialect what ran; the risks (the replay hot path of every run; behaviour between the last record and the next differs from the failed execution by design, for `Now()` and `Random`; 0.7.0 only); and **what is not done.**

**NOT in this change (each named in the PR body as not done):** moving the audit row out of the history (an audit table) or changing what `re-replay` writes; changing what a force-failed run should do beyond "replay does not break on its audit row"; making `re-replay` refuse more; the update-during-wait defect of #4539 (a different change on the same replay path: your helper must make a re-replayed wait deliverable, and that is all); the dashboard's display of the row; MySQL and SQL Server behaviour beyond the CI evidence.

**Which files:** `engine/` (the replay path files named above, and one helper file if you need it), the new tests, the characterization file's pins, one changelog fragment (`section: fixed`; it says what an operator sees and that a run re-replayed before this change may still fail), `scripts/skip-ledger.d/` fragments. **Not** `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/rotating_claim.go`, any migration, any SDK, `.github/workflows/`.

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

