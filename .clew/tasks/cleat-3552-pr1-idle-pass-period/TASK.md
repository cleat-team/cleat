cleat#3552: the idle backoff counts completed passes over the tenant list, with a configurable period (30 s by default)

An idle worker with many tenants sleeps after every chunk of tenants it polls, so a pass over the tenant list takes minutes of sleeping and a lone busy tenant starves. This task makes the backoff count completed passes, with a configurable period, as the design chosen on the issue says. It is a change to the worker's dispatch loop and one flag, with four tests and no store, migration or engine change.

## For this task

**Deliverable: one PR to `develop`, `Refs #3552` (item 6, part 1), milestone 0.7.0, and the PR body says "Closes nothing."** (Never write "does not close #3552" or any negated closing reference: the Closing Reference Check reads it as closing the issue and fails.) **A worker's idle backoff counts completed passes over the tenant list instead of ticks, a pass that is not finished goes straight on to the next chunk of tenants with no sleep, and the sleep after a finished empty pass is a new setting, `--idle-pass-period`, 30 s by default.** A maintainer chose this design; the decision and the measurements behind it are in two comments on the issue, https://github.com/cleat-team/cleat/issues/3552#issuecomment-7331705118 and https://github.com/cleat-team/cleat/issues/3552#issuecomment-7343331803 (read both first; **where they differ, the later comment wins: it drops the listener condition of point 1 of the earlier one**; this text does not repeat the argument).

**The scope sentence, exact, for the flag help, `docs/reference/worker-config.md`, the changelog fragment and the PR body:** "`--idle-pass-period` applies to PostgreSQL and SQL Server. It has no effect on MySQL, which is single-tenant and claims only its own tenant." The PR must not list MySQL among the beneficiaries.

**The defect (READ at `develop` 96eefcf5; confirm each place at your head and say in the PR what differs from this text).** `dispatchLoop` backs off per tick: every empty tick sleeps `idleTicks x --poll`, up to `maxIdleTicks` (6) times the poll (`cmd/cleat-worker/setup.go`: the constant near line 3300, the idle branch near lines 3484 to 3545). With `--claim-across-tenants` (the default) a tick polls only `--claim-tenants-per-tick` (16) tenants (`claimRotating`, `cmd/cleat-worker/rotating_claim.go`), so one pass over N tenants takes N/16 ticks and their sleeps. **MEASURED on the issue (N=200, PostgreSQL, `develop`):** the first notice of a new run in an idle tenant takes a mean of 23.95 s (worst 38.41 s, one run) without a wake, and a lone busy tenant gets 2 runs in 60 s (3 repeats), because every other chunk's empty tick sleeps. You do not need to reproduce these numbers; they are why the change exists.

**Mode:** by-pass mode is on only when ALL of these hold: `--idle-pass-period` is greater than 0, `claimAcrossTenants` is on, and the rotating claim actually ran (not the fallback). In every other case (period 0, `--claim-across-tenants=false`, MySQL, sharded workers, no factory) the loop runs today's code path unchanged, including its constants. **By-pass mode does not depend on the PostgreSQL NOTIFY listener at all** (a maintainer decided this; see "Considered and not taken" below).

**What to build** (READ each place at your head first):
1. **Pass accounting in `tenantRotation`** (`rotating_claim.go`, the type that holds `lastServed`): add `visited int` and `incomplete bool`, `recordTick(visited, total int, foundWork bool)` and `passIncomplete() bool`, both under the existing mutex (about 30 lines). `claimRotating` counts the tenants it visited and calls `recordTick(visitedN, len(tenants), len(claimed) > 0)` after `advance(lastSeen)`. A tick that finds work resets the streak; an empty tick adds its visits; reaching the list length completes the pass. When `claimRotating` returns `errRotatingClaimUnavailable` (MySQL, sharded workers, no factory: READ `cmd/cleat-worker/config.go` near the `--claim-across-tenants` help and the fallback in `setup.go` near lines 9650 to 9700) it never calls `recordTick`, so `passIncomplete()` stays false there; with one tenant a pass completes in one tick. Both behave as today.
2. **The loop** (`setup.go`, the `if len(wfs) == 0` branch): its first line becomes `if byPass && w.tenantRotation.passIncomplete() { continue }` (no sleep, `idleTicks` unchanged). Then `idleTicks++` and the sleep: in by-pass mode the same six rungs (`idleTicks x poll` for `idleTicks < maxIdleTicks`) and then `w.idlePassPeriod` for `idleTicks >= maxIdleTicks` (a ladder that kept climbing one poll per rung would take minutes to reach the period). Otherwise today's expression. **Extract the sleep choice into a pure function**, for example `idleSleep(idleTicks, poll, period, byPass)`, so a unit test needs no 30 s wait. The `CountRunnableWorkflows` check at `idleTicks == maxIdleTicks` is pinned by `runnable_count_cost_test.go` ("asked once per streak"): that property must hold, and in by-pass mode the streak's last rung is still `maxIdleTicks`.
3. **Wakes are unchanged.** `parentWakeCh`, `notifyCh` and `timerWakeCh` still set `idleTicks = 0`, so a wake takes the next chunk. Do not touch `cmd/cleat-worker/notify.go` or the listener wiring in `main.go`.
4. **The setting:** `--idle-pass-period` (duration, default `30s`; `0` means today's behaviour everywhere). Declare it next to `pollInterval` in `cmd/cleat-worker/config.go`, add a `Worker` field next to `claimTenantsPerTick` (`setup.go` near line 2178), and wire it in `main.go` next to where `claimTenantsPerTick` is wired. The Worker's zero value is 0 (today's path): the default of 30 s lives in the flag, not in the struct. Validate at boot like the other durations: a negative value stops the worker, and the help says so. **There is no flag for the ladder's rungs**: the six rungs stay `maxIdleTicks`.
5. **Docs and flag help:** `docs/reference/worker-config.md` (`### --poll` says "progressive backoff up to 6x this value": correct it; add `### --idle-pass-period` after `### --claim-tenants-per-tick`), `docs/operations/tuning.md` (Poll interval), `docs/explanation/execution-engine.md` (step 7), `docs/design/resident-suspended-runs.md` (the "up to 3 s" descriptions; the timer-nudge text stays true), and the comments in `cmd/cleat-worker/dispatch_nudge.go`. Every one of them carries the scope sentence where it describes the setting, and says plainly what a long period costs: **on SQL Server, and on PostgreSQL when the listener is down or disabled, a new run in an idle tenant waits up to one period** (MEASURED on the issue: PostgreSQL without a wake, N=200: mean 16.1 s, worst 29.8 s, ONE run; SQL Server: mean 16.4 s, worst 29.4 s, 3 repeats; against `develop`'s 38.4 s and 38.5 s). **On PostgreSQL with the listener up** the same wait applies to a notification the listener lost, to a timer due in a tenant another worker suspended, and to a restart. State that the idle cost grows as N divided by the period (DERIVED, not measured: about 130 statements per second at N=1,000 and 30 s on PostgreSQL, against `develop`'s flat 21.8; on SQL Server 7 batches per tenant visit x N / period, so about 46 batches per second at N=200 in the steady state (about 1.3x `develop`'s flat 36) and about 230 at N=1,000 (about 6x)), and that a deployment that wants `develop`'s flat cost sets a longer period.
6. **One changelog fragment**, `changelog.d/3552-the-idle-backoff-counts-passes.md`, `section: changed` (not `upgrade`: the setting's default is the measured behaviour), one line saying that idle polling of other tenants is now every 30 s on PostgreSQL and SQL Server, plus the scope sentence.

**The tests (write each, then falsify each: remove the fix or apply the stated mutant, watch it go red, read why):**
- **T1, `tenantRotation` unit, no database.** A table: a tick that found work resets; an empty tick of 2 visits of 6 leaves the pass incomplete; three empty ticks of 2 complete it; a changing total; `total <= 0`. **Mutants:** a `recordTick` that never sets `incomplete`; one that never resets on found work.
- **T2, the loop with a mock store, no database.** `newRotatingWorker` in `the_rotating_claim_shares_the_batch_test.go` gives a worker with N empty tenants; drive `dispatchLoop` the way `TestAnIdleDispatchLoopPollsAgainWhenATimerWakeArrives` does, with `pollInterval = time.Hour`. Six tenants, 2 per tick, by-pass on: each tenant is claimed exactly once (3 ticks) before the first sleep, and then there is NO further claim within 300 ms (the control that the loop really sleeps). The same worker with `idlePassPeriod = 0`: exactly 1 tick. One tenant: 1 tick either way. `errRotatingClaimUnavailable` (no factory): 1 tick, never continues. **Mutants:** delete the `continue`; make by-pass ignore a zero period (the period-0 case must go red).
- **T3, `idleSleep` unit.** Rungs 1 to 5 are n x poll; rung 6 and later are the period when by-pass is on and 6 x poll when it is off; period 0 is today's behaviour (a table over by-pass on and off, period 0, polls of 500 ms and 3 s). **Mutant:** use the period at rung 1.
- **T4, config.** The default of `--idle-pass-period` is 30 s, `0` is accepted, a negative value stops the worker at boot, and the Worker's zero value is 0.
- **The existing tests must pass UNCHANGED:** `TestDispatchLoop_ProgressiveBackoff` (`worker_daemon_test.go`), `TestTheRunnableCountIsAskedOnlyAtFullBackoff`, `slot_freed_wake_test.go`, `dispatch_nudge_test.go`. They build a `Worker` whose `idlePassPeriod` is its zero value, which is today's path; **if one needs editing, the change has leaked into the default path and that is the bug.** Run `cmd/cleat-worker` whole to find any that pin the old behaviour: a keyword search does not.
- `passIncomplete` is worker-local state read by the loop: run these tests with `-race`.
- **Before the first push:** the whole-package run of `cmd/cleat-worker` with no database DSN set (0 failures, 0 package failures, 0 `build failed`), the pinned lint, `scripts/check-skips.sh`, and the repo's other tree-scanning guards. These tests need no database; if you think one does, say why in the PR and follow the container rule in the contract.

**The PR body must say, in addition to the labels:**
- **The scope sentence** above, and that MySQL is a no-op by construction (READ): `MySQLStore` does not implement `engine.TenantLister`, so `claimRotating` returns `errRotatingClaimUnavailable` and the worker claims its own tenant; an existing test pins this (`TestARotatingClaimOnMySQLFallsBackToTheWorkersOwnTenant`). No MySQL number appears anywhere.
- **Considered and not taken:** a "listener live" flag, so that a down listener falls back to today's tick. It was not taken because it makes PostgreSQL and SQL Server behave differently when the wake is gone, needs a per-dialect "has a wake" fact the code lacks, and a PostgreSQL worker with a failed listener would keep `develop`'s 38 s notice and starved lone tenant. A PostgreSQL worker with a down listener (or `--notify-channel ""`) therefore behaves like a SQL Server worker. **The 16.1 s mean and 29.8 s worst for that case come from ONE run: say so.**
- **Risk 1, the no-sleep continuation removes the "k queries per tick" bound for the length of a pass.** At N=200 a pass is a burst of about 13 ticks (DERIVED, about 0.3 s from the 3 s row on the issue); at N=10,000 about 625 back-to-back ticks (DERIVED, about 15 s of one connection's continuous work every 30 s). **Not measured: say DERIVED.** A bound (a minimum gap between continued chunks) is the follow-up cleat#4712 (it also holds the period proportional to N): do not build it and do not file it.
- **Risk 2, the cost of the period:** the idle cost grows as N divided by the period (DERIVED, not measured; on SQL Server 7 batches per tenant visit x N / period: about 46 per second at N=200 in the steady state, about 230 at N=1,000, against `develop`'s flat 36), and it adds to the reaper and heartbeat load.
- **Risk 3, no wake** (above): a new run in an idle tenant waits up to one period on SQL Server and on PostgreSQL without a listener. **The SQL Server first-notice figures (mean 16.4 s, worst 29.4 s) are all-trials figures: most of the idle trials ran under host load above 4 (4 clean trials of 24 pooled over 3 repeats).** Say so next to them, and say the PostgreSQL figures come from one run.
- **Risk 4:** several workers' rotations start at the same tenant and overlap (MEASURED on the issue: a 1.3x improvement with 3 workers against 3x ideal). Not fixed here.
- **Not measured by this PR:** the load rows (first notice of a new run in an idle tenant, a lone busy tenant, idle statements per second, three workers, each dialect) **run after the merge, by a maintainer, on a harness that is not in this PR.** The PR says so and claims none of them; the numbers it quotes are the issue's, with their source (the two comments above, the later one winning where they differ).

**Out of scope, do not build, do not name in the flag help:**
- a second claim round for the tenant list, the random per-worker start offset, and the work of cleat#4684 (a different change to the same function; whoever merges second rebases);
- any change to `claimRotating`'s share, the reaper and heartbeat loops, `maxBatchSize`, or MySQL behaviour;
- a period proportional to N for dialects without a wake, and a bound on the no-sleep burst (both are cleat#4712), and "continue without sleep only after a tick that found work" (an UNMEASURED idea, neither run nor built);
- any flag for the ladder's rungs;
- the `notify.go` listener and its tests, which stay as merged.

**Which files:** `cmd/cleat-worker/rotating_claim.go`, `cmd/cleat-worker/setup.go`, `cmd/cleat-worker/config.go`, `cmd/cleat-worker/main.go` (the flag wiring only), the new tests, `docs/reference/worker-config.md`, `docs/operations/tuning.md`, `docs/explanation/execution-engine.md`, `docs/design/resident-suspended-runs.md`, the comments in `cmd/cleat-worker/dispatch_nudge.go`, and one changelog fragment. About 60 lines of product code and about 300 lines of tests.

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

