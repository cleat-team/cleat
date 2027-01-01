cleat#5402: Tier 1 on a develop push failed TestRealTrapIsStillLabelledATrap — diagnose (flake or defect) and fix

Read cleat#5402 (develop push run 52911458686, commit `596f54dfe8`, failed jobs **Tier 1 Engine Shard 2/8** and **Tier 1 Gate**, failing test `TestRealTrapIsStillLabelledATrap`), `engine/guest_error_not_trap_test.go` (the test is the control at :79-120: a `spin` fixture with a 2 s `WithDefaultWorkflowTimeout` budget and 100 billion iterations must be interrupted by wasmtime's epoch and keep `wasm trap` in its error; its partner `TestGuestReturnedErrorIsNotLabelledATrap` must not), `engine/`'s trap-label path (`resolveWasmTrap` and the executor's error labelling) and `scripts/` / the workflow that runs the Tier 1 shards. Note: the Push on develop run for `2eee868f` (2027-01-01 07:49Z) succeeded, so the failure is not reproducing at head.

**For this task.** ONE PR to `develop`, READY, `Closes #5402`, branch `feature/cleat-5402-tier1-trap-test`:

1. **Read the failing log first.** Pull the failed job logs of run 52911458686 (`gh run view 52911458686 --repo cleat-team/cleat --log-failed` or the job log of Tier 1 Gate and Shard 2/8) and quote the exact failure message and the assertion line it came from in the PR body. The two candidates differ: a timeout that fires before the guest starts (e.g. `expected the execution-time limit to fire`, or a missing `wasm trap` label under a loaded runner where the 2 s budget is consumed by instantiation/scheduling), or a real labelling defect. Also look for the same failure in earlier runs (gh run list, the last 20 develop Push runs).
2. **Reproduce** with the shard's own invocation and with repetition/load: `go test ./engine -run 'TestRealTrapIsStillLabelledATrap|TestGuestReturnedErrorIsNotLabelledATrap|TestGuestReturnedErrorPreservesTheChain' -count=...` (state the count and any load you generated; quote result lines). If it reproduces, record the failing message; if not after honest effort, say so.
3. **Fix.** If it is a real defect: fix the engine's labelling/execution-limit behaviour and add the regression test. If it is a flake: make the test deterministic with the smallest change that keeps what it asserts — e.g. a budget that cannot be consumed by instantiation under load, or an explicit synchronisation point before the spin starts — and do NOT weaken the assertion that a genuine epoch trap is labelled. Prove it: the deflaked test green at high `-count` under load, and a mutant that removes the trap label (or the limit) still makes it red, restored.
4. **Verify** (each command with its result line): the touched tests, `go test ./engine` (the package), the Tier 1 shard invocation the workflow uses if a shard script exists; `bash scripts/lint.sh`; `scripts/check-changelog.sh origin/develop HEAD` (a fragment only if the change is user-visible).
5. **Not in scope:** the Tier 1 Gate's report-only policy, other tests' flakes, `engine` behaviour outside the label path.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5402` on its own line; body: the failing log's message quoted, the diagnosis, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant, Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
