cleat#4574: deflake TestATerminatedOrCancelledRunDoesNotActAfterItsSleepWhetherOrNotItIsHeld's "run was not asleep" precondition

Read cleat#4574 (the intermittent `PRECONDITION FAILED: with residency OFF the run was not asleep when it was settled, so the control measured nothing` at `a_terminated_held_run_does_not_act_test.go:287`, seen on a PR that does not touch the area; measured 2026-11-29: 8 rounds on head and merge-base each, one failure in the same round on both, 77 s and 59 s), `cmd/cleat-worker/a_terminated_held_run_does_not_act_test.go` (`runTerminatedWhileSleeping` :111, `heldRunOptions` / `heldAtTerminate` :77, the scenario compile arm at :264-300, the other held-run tests :305-445 that share the fixture), and how the test decides the run is asleep and how it waits.

**The problem.** The test's precondition is that the run is asleep when it is settled; under load the wait is too tight (or reads the row before the sleep is observable), so the precondition fails and the case measures nothing. The issue's proposal: make the precondition wait for the run to be observably suspended (status `ready` with a future `next_wake_at`, or whatever `heldAtTerminate` reads) with a bounded poll, and report UNMEASURED rather than fail when the bound passes, per the repository's rule that a check that could not establish its precondition reports that, not a verdict.

**For this task.** ONE PR to `develop`, READY, `Closes #4574`, branch `feature/cleat-4574-deflake-held-run-precondition`:

1. **Read the wait logic first** and state which interval/read is too tight (the PR body says what the test waits on and why a loaded machine misses it).
2. **Deflake it** with the smallest honest change: wait for the observable suspended state with a bounded poll (or the issue's UNMEASURED-on-timeout reporting where the harness has that convention — follow what the file/repo uses; a precondition that cannot be established must not be a red on an innocent PR and must not silently pass either). Keep the assertion the test actually guards (a settled suspended run does not act after its sleep; the held case is measured) and do not weaken it. If the same fixture's other tests (:305, :326, :436) share the tight wait, fix them the same way; say which.
3. **Prove it.** Run the test (and the file's tests) at high `-count` under load (state the count and the load you generated; e.g. `go test ./cmd/cleat-worker -run 'TestATerminatedOrCancelledRunDoesNotActAfterItsSleepWhetherOrNotItIsHeld|TestAHeld' -count=...` on the repo's database containers); quote the result lines. Show the mutant (restore the old tight wait, or break what the test guards e.g. let a settled run reach its next call) still fails, then restore.
4. **Verify** (each command with its result line): the touched tests and the package subset; `make lint` (go vet, parts triggered); `scripts/pre-push-guards.sh` for the changed paths; `python3 scripts/check-changelog-fragments.py` (test-only: a fragment only if the guard requires one — say).
5. **Not in scope:** the engine's residency/suspend behaviour, other flakes, the test's scenarios.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4574` on its own line; body: the wait logic read and the too-tight spot, the change, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant, Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
