cleat#4719: a reclaim wakes an idle worker's dispatch loop, and the crash and chaos suites run at the default idle-pass period

A reclaimed run can wait up to one idle-pass period (30 s by default) on an idle surviving worker, because the reaper wakes no dispatch loop; to keep the crash and chaos suites green the harnesses were pinned to period 0, so no suite runs the shipped cadence. This task makes a reclaim wake the loop and puts the suites back at the default. It is a release blocker.

## For this task

**Serial hold, first line: this change edits `cmd/cleat-worker/setup.go`. It must not run beside another task that edits `setup.go` or `rotating_claim.go`. If you find another open pull request that changes either file when you start, stop and say so in your result.**

**Deliverable: one PR to `develop`** (`Refs #4719`, milestone 0.7.0, and the PR body says "Closes nothing." Never write "does not close #4719" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails). **When a worker's reaper reclaims a stale run, that worker's idle dispatch loop wakes at once and claims it, instead of waiting out the idle sleep; and the crash and chaos test suites run at the default idle-pass period again, with a test that a reclaim wakes an idle worker.** Read the issue #4719 and the body of the merged pull request #4714 (item 5: "A reclaim wakes no loop") first. This is a release blocker for 0.7.0.

**Why (READ at `develop` 2e073edf; confirm each place at your head and say in the PR what differs):** since #4714 the idle sleep after a finished empty pass over the tenant list is `--idle-pass-period` (default 30 s). A run reclaimed from a dead worker therefore waits up to one period, on top of the roughly 47 s reclaim window, before an idle surviving worker claims it. The reaper (`reapOnce`, `cmd/cleat-worker/setup.go`: it logs `Reaper: reclaimed stale instances` when `reaped > 0`) signals none of the channels the dispatch loop's idle `select` reads (`parentWakeCh`, `notifyCh`, `timerWakeCh`). The only measurement is CI: the crash suite failed at the default period on `TestAWorkerThatCannotDecryptAReplayReleasesTheRun` (job `143523639034`, "the wrong-key worker never logged ... within 1m0s", 66.88 s: the reclaim lands at about 47-57 s and the survivor's next claim could come up to 30 s later); with `--idle-pass-period 0` it passes in about 58 s. To stay green, the crash and chaos harnesses were pinned to period 0 in that change, so **no binary-level crash or chaos case now runs the default cadence.**

**What to build** (READ each place first):
1. **Find the dispatch loop's idle wait and say how many dispatch loops a worker runs.** READ `dispatchLoop` (the `select` over `w.parentWakeCh`, `w.notifyCh`, `w.timerWakeCh` and `time.After(sleep)`), how `sleep` is computed now (the idle ladder and the idle-pass period), and **whether a worker runs one dispatch loop or several** (per tenant, per claim shard, rotating claim): **say which loop or loops a reclaim must wake and why waking that one is enough.** The text asks for one wake, not a broadcast: if you find more than one loop that can sleep while reclaimable work exists, say so in the plan and decide with the reasons.
2. **Which channel.** `parentWakeCh` is documented as "a workflow reaches a terminal status"; `timerWakeCh` as read only by the idle backoff for a timer coming due (`timerNudge`, `dispatchNudger`); `notifyCh` is fed by PostgreSQL NOTIFY. **Reusing one of them for a reclaim mixes meanings; a new channel (one token, non-blocking send, like the others) read by the same `select` is the straightforward choice.** Decide by reading, name the channel in the plan, and say why. **A worker built without it must not break** (a nil channel in a `select` is never ready: READ how `timerWakeCh` documents it).
3. **The signal.** In `reapOnce`, when the count of reclaimed instances is above zero (own tenant and other tenants: READ `reapStore` and `reapOtherTenants` and say which counts feed `reaped`), send one non-blocking token. **Wake only after the reclaim has committed** (the count is returned after the store call: confirm), so the woken loop finds the run. Add nothing else to the reaper: no new query, no second timer.
4. **What the woken loop does:** it resets its idle backoff and polls now, as it does for the other three channels. **READ that the claim it makes can take the reclaimed run (the rotating claim over tenants, the held-run marker, the claim limits) and say whether anything else could stop it,** and do not edit `rotating_claim.go`.
5. **The harnesses.** Remove the `--idle-pass-period 0` pin that #4714 added to `tests/crash/harness_test.go` (near the base args of `startWorkerProcess`) and to `tests/chaos/env_test.go`, with a comment saying why it is gone. **Both suites must pass at the default period**: show the crash test that failed (`TestAWorkerThatCannotDecryptAReplayReleasesTheRun`) passing at the default, in CI and locally, and **read every other test in both suites that waits for a reclaim and say whether its budget still holds** (a test that sleeps for a reclaim window or a fixed duration may depend on the old cadence). A budget that is wrong at the default is raised with a comment saying what it measures, not removed.

**The tests (write each, then falsify each: remove the fix or apply the stated mutant, watch it go red, read why):**
- **A reclaim wakes an idle worker (the test).** At the default idle-pass period (30 s), an idle worker whose reaper reclaims a stale run claims it within a bound that is well under the period (choose the bound from what you measure: the reclaim moment to the claim, with the margin stated and the reason), and **a mutant that drops the signal makes it go red because the claim then waits for the idle sleep.** Prefer a test with a fake or in-memory store at the `Worker` level (READ the existing worker-level tests for the reaper and for `timerWakeCh`, cleat#4491, which is the closest precedent: its test shows how a wake is observed without waiting out the period); use a real database only if nothing cheaper can show it, and say why.
- **The signal is not sent when nothing was reclaimed.** A reaper pass that reclaims zero does not wake the loop (mutant: signal unconditionally; red because the idle backoff is reset on every tick, which would turn an idle fleet into a polling one).
- **The signal is non-blocking and coalesces:** many reclaims in one tick leave one token and never block the reaper.
- **The two harness suites at the default period.** The crash test that failed passes (CI is the authority; say what you ran locally and what you did not).

**Before the first push:** the whole-package runs of `cmd/cleat-worker` and the crash and chaos packages' build (untagged and with their build tags: they compile) with no database DSN set (0 failures, 0 package failures, 0 `build failed`), the tree-scanning guards (`scripts/check-skips.sh`, the fixture tests), the pinned lint; any test written for one dialect is run once with only that dialect's DSN set, its skip names read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit. If a real-database test is added, MySQL and SQL Server run in the pull request's CI jobs: quote each job's line and its skip names.

**What the PR body must say:** the READ items with `file:line`; which loop is woken and why one is enough; the channel decision; each test with its mutant and the output that went red; that both suites pass at the default period (CI job names and results); the reclaim-to-claim time you measured; and **what is not done.**

**NOT in this change (each named in the PR body as not done):** changing `--idle-pass-period`'s default or the idle ladder; waking other workers in the fleet (only the worker whose reaper reclaimed is woken: say what you read about which worker claims the run first in a fleet, and mark it UNMEASURED if you did not measure it); the held-run reclaim window; any change to `rotating_claim.go` or to what a reclaim does to the run.

**Which files:** `cmd/cleat-worker/setup.go` (the signal in `reapOnce`, the channel field, the `select` case), `cmd/cleat-worker/main.go` where the Worker is built (one line for the channel), the new tests, `tests/crash/harness_test.go`, `tests/chaos/env_test.go`, one changelog fragment (`section: fixed`; it says what an operator sees: a reclaimed run is claimed at once by the worker that reclaimed it), `scripts/skip-ledger.d/` fragments if needed.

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

