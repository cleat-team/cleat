cleat#4684: a held run must not occupy a --concurrency slot (the gated wake)

A held (parked) run occupies a `--concurrency` slot for its whole hold, so with `--concurrency` held runs a worker claims nothing. This task fixes that, as the design chosen on the issue says. It is a change to the worker's dispatch loop and to the resident set's wake path, with five tests.

## For this task

**Deliverable: one PR to `develop`** (`Refs #4684`, milestone 0.7.0, and the PR says it does not close the issue: the load measurements below run after the merge). **A held (parked) run stops counting against `--concurrency`, and a held run that wakes waits for a free executing slot before it resumes.** A maintainer chose this design ("option 3") over the alternatives on the issue.

**Read first, in this order:** the issue #4684 and **the design comment** https://github.com/cleat-team/cleat/issues/4684#issuecomment-7315541404 (the argument and the options rejected; this text does not repeat it), then `docs/design/resident-suspended-runs.md` section 4.7 ("Accounting", which already says the intended behaviour: count executing and resident runs separately and admit claims on the executing count; the heartbeat half is implemented, the count half is not).

**The defect (READ at `develop` 1354429b; confirm each line at your head):** `dispatchLoop` computes `free := w.memoryController.DynamicConcurrency() - count`, where `count` is every entry of `w.inflight` (`cmd/cleat-worker/setup.go` around line 3410), and when `free <= 0` it calls `waitForSlot()` (line 3413) and claims nothing. A held run never leaves `executeWorkflow`: it sits in `ResidentRun.Wait` (`engine/resident.go:416`, called from `parkOrSuspend`, `engine/park.go`), so its `w.inflight` entry (stored near `setup.go:3578`, deleted by `deregisterExecution` near `:3642`) lasts the whole hold. **MEASURED on the issue** (single tenant, a Linux arm64 container with `--memory 2g`, `postgres:16`): with `--concurrency 10`, 10 held runs leave 0 of 1,000 other runs done in 125 s (`release/v0.6.1`) and in 306 s (`develop`); 5 held: 16 s; 9 held: 45.6 s; residency off: 15 s. You do not need to reproduce these numbers; they are why the change exists.

**What to build** (all in `cmd/cleat-worker/setup.go` unless named; **READ each place at your head first, and say in the PR what differs from this text**):
1. **A held count**: one atomic counter next to `w.inflight`. **`w.inflight` must keep the held run.** Three things depend on it: `heartbeatAndFenceInFlight` (ranges `w.inflight`), the drain (`inflightCount() == 0` at the two drain sites, around lines 2871 and 3323), and `ResidentSet.Drain()` / `EvictAll` (`engine/resident.go:322`). **Subtract; do not delete the entry.**
2. **The claim count** (around lines 3405 to 3410) becomes `free := DynamicConcurrency() - (count - held)`. `maxBatchSize` (20, around line 3307) still caps one claim, so `free` never exceeds `DynamicConcurrency()`.
3. **Two new hooks on `engine.ResidentRunInfo`** (`engine/resident.go:373`; wired around `setup.go:4318` to `4334`): one called when a hold is admitted (held++, and signal `slotFreedCh` the way `deregisterExecution` does), one called when the wake is due. **They must NOT ride on `MarkHeld` / `ClearHeld`:** those are optional (the fast reclaim, cleat#4275; the comment at `setup.go` around `4331` says either being nil means "held with no marker"). A worker with the fast path off must still release the slot.
4. **The wake gate** (the design decision a maintainer accepted: "gated"). Without it every due held run starts executing at once, and executing runs can exceed `--concurrency` by the number of held runs due together (1,000 timers of 8 s started in one second; one NOTIFY waking every held signal wait). `MemoryController` throttles only claims, not a wake (READ). The gate:
   - sits inside `Wait`, **before** `resume(true)` (`engine/resident.go` around line 516, after `delete(s.parked, slot)`), so the wait for a slot is not charged to the limits that restart there;
   - keeps the `parkOrSuspend` order `publishForHold` -> `markHeld` -> `Wait` -> `clearHeld` -> `claimCheck` (`engine/park.go`, around lines 154 to 177);
   - a woken run blocks until `executing < DynamicConcurrency()`, **counts as executing while it waits** (so the claim loop cannot take the slot it is waiting for), and is served before new claims;
   - a gate error or a cancelled context ends in a suspend (the always-safe direction: one replay), never a resume.
5. **No deadlock (this is UNMEASURED until you test it, T5):** a run blocked on the gate waits only for executing runs, and an executing run leaves by finishing, suspending or entering a hold, none of which waits on a woken run.
6. **Before you change anything, grep for a test that pins "a held run occupies a slot"** (search `cmd/cleat-worker/*_test.go` and `engine/*_test.go` for `inflight` with `Resident`, `held`, `park`, and read every test that drives `dispatchLoop`: `residency_test.go`, `slot_freed_wake_test.go`, `dispatch_nudge_test.go`, `runnable_count_cost_test.go` and the others that name it). **One test is known to read `dispatchLoop`'s source: `TestEveryPathThatDrainsTheWorkerSendsTheHeldRunsBack` in `residency_test.go` (READ: it asserts the drain paths call `Drain` and `EvictAll`); your change must keep it green.** If any test does pin the old count, change it deliberately and say in the PR which test, what it pinned and why the new behaviour is right. Run `cmd/cleat-worker` and `engine` whole to find them: a keyword search does not.

**The tests (write each, then falsify each: remove the fix or apply the stated mutant, watch it go red, read why):**
- **T1, the dispatch loop with a mock store, no database (the fast test).** Same shape as `TestTheDispatchLoopClaimsAgainWhenASlotIsFreedWithAnHourlyPoll` in `slot_freed_wake_test.go` (a `mockStore`, `newTestWorkerWithConcurrency`, driving `dispatchLoop` itself): concurrency N, N entries in `w.inflight`, all N reported held through the new hold hook; assert the loop CLAIMS (`claimStickyWorkflowsFn` / `claimWorkflowsFn` called, with `limit` equal to N or `maxBatchSize`, whichever is smaller). **Known-positive:** without your change the loop claims 0 times (the issue's behaviour). **Negative control:** N entries all executing (not held) must still claim 0.
- **T2, the gate at the engine level.** A `ResidentSet` with a gate of capacity C; 3C held runs due in the same instant; a counter of simultaneous returns from `Wait`. The maximum simultaneous count is at most C. **Mutant:** remove the gate and the counter must exceed C. Also: a cancelled context and a gate error each end in `parkSuspend`, never a resume.
- **T3, a real store, every registered dialect.** Concurrency 4; 4 runs of a guest that `h.sleep`s and is held (use `testdata/residentsleep` or the `IdleHeld` shape the issue's measurement uses); then 100 quick runs from the same tenant. **Assert that all 100 complete while the 4 are still held** (give the held runs a sleep much longer than the 100 runs need, and fail the test if any held run wakes first, so the test is causal and compares no wall-clock times across builds); known-positive: without your change none of the 100 completes. Report, in the PR body, the same scenario's time with residency off on the same build (MEASURED, not asserted). Iterate `registeredBackends`. The dispatch loop is upstream of the store, so the three dialects check that held-run bookkeeping does not depend on the store, not three different gates.
- **T4, heartbeat and drain keep the held run.** With a run held and not counted: `heartbeatAndFenceInFlight` still renews its lease; a worker drain still waits for it, and `EvictAll` still sends it back. **Mutant:** delete the held run from `w.inflight` instead of subtracting it, and these must fail.
- **T5, no deadlock.** All C slots executing, N woken runs waiting on the gate, the executing runs finish: every woken run proceeds (or suspends), none hangs. A bounded-time test that dumps goroutines on timeout.

**The skip ledger, and the dialects you can run.** This task runs **one PostgreSQL container** (the rules below). **MySQL and SQL Server run in the pull request's CI** (the required jobs `Test MySQL` and `Test SQL Server`). So for T3: run it once with only the PostgreSQL DSN set and read the skip names it prints; write the 4-line `scripts/skip-ledger.d/` fragment in the same commit as the test, **before the first push**; run the whole-package guards before the first push as the rules below say (`scripts/check-skips.sh` and the tree-scanning guards, not only your targeted test). After the push, read the two other jobs' results with `gh pr checks` and quote each job's line and its skip names in the PR body. **A dialect you did not run locally is UNMEASURED until that job has run: say so in the PR body, and do not call T3 "passing on three dialects" before the CI jobs show it.** If a CI job fails because of the test, fix it in the next push and say what failed.

**Docs and the changelog:** update section 4.7 of `docs/design/resident-suspended-runs.md` from a plan to a description of what the code now does, and the `--concurrency` flag help (`cmd/cleat-worker/config.go`, around line 75: "Max concurrent workflow executions"; a held run no longer counts) and every document that repeats the old wording (search `docs/` for it). One `changelog.d/cleat-4684-held-slot.md` fragment saying what an operator sees, and that the known issue the 0.6.1 release notes carry for cleat#4684 is fixed in this release. **Do not edit `release/v0.6.1` or its notes.**

**What the PR body must say, in addition to the labels:**
- **Risks (state each; the numbers are UNMEASURED unless you measure them):** more held runs can exist than today, bounded only by `--resident-max-runs` and the memory budget (about 17 on 2 GiB, 136 on 16 GiB and 530 on 64 GiB: arithmetic from the flag's own figures, not measured); thread count and store load at a high held count are UNMEASURED; the gate adds wake latency when slots are saturated by executing runs (UNMEASURED).
- **The load measurements are not in this PR.** The rows on the issue (the 10-held row and its variants), and the new ones (a second tenant starved by parked runs, a simultaneous wake of 17 or more held runs against `--concurrency`, wake latency with the gate against residency off, thread count at 16, 64 and 256 held, store load at 256 held signal waits, Python and C# charges, and the interaction with the second claim round of cleat#3552) run **after merge**, by a maintainer, on a harness that is not in the repository. The PR says so and claims none of them.
- **Not decided** (below), as a list.

**Not decided: do not build, do not choose, and do not close these.** A maintainer has not decided (b) a per-tenant hold budget (today the hold budget is per worker, so one tenant can fill it and other tenants' waits then suspend: a replay cost, not starvation; READ), or (c) a separate thread ceiling for held runs. List both under "Not decided" in the PR body, and if your design needs either, say what you need and why; do not add a flag, a default or a limit for them.

**Out of scope:**
- any change to how `limit` is split across tenants (`claimRotating`) or to the second claim round (cleat#3552);
- a per-tenant cap or a reserve (options 1 and 2 on the issue; rejected there);
- evicting a held run to make room (option 4: a fallback only);
- raising `--resident-max-runs` or the memory-budget defaults;
- `w.inflight` semantics, the heartbeat, the drain, `MarkHeld` / `ClearHeld`: unchanged;
- the release notes on `release/v0.6.1` (cleat#4700).

**Which files:** `cmd/cleat-worker/setup.go`, `engine/resident.go`, `engine/park.go` (only if the gate needs it), the tests, `docs/design/resident-suspended-runs.md`, `cmd/cleat-worker/config.go` (the flag help), `scripts/skip-ledger.d/` fragments, and one `changelog.d/cleat-4684-held-slot.md` fragment.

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

