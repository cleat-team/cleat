wazero: close the remaining race classes from #5288 — mod.Close against a live _start, and CallExportWithSuspend's memory-instance access

Read cleat#5292 and the fix it follows, cleat#5288 (PR #5291, `f35cb5698`: removed the InitModule poll of `mod.Memory().Size()` and moved instantiate/init after the replay refusals). Two wazero surfaces of the same class remain, found by reading and not changed in #5291:

1. **`mod.Close` against a live `_start`.** A Go guest's `_start` runs `main()`, which blocks, so `InitModule` returns at its grace with `_start` still live; the deferred `mod.Close` then runs wazero's `ensureResourcesClosed` (writes `ModuleInstance.Sys`/`FSContext`) while that goroutine is still running guest code. This races inside wazero for any run that goes on to execute the guest; only the named replay-refusal path (`TestAReplayOfATruncatedStateIsRefusedBeforeAnyGuestCall`) is cleared by #5291. Call sites at `96e96e04`: `defer mod.Close(ctx)` in `engine/executor.go` (~:748, ~:992), `engine/runtime.go` (~:386, ~:504 CloseWithExitCode).
2. **`CallExportWithSuspend`** (`engine/runtime.go` ~:536) reads/uses wazero memory-instance state (`mod.Memory()`, `mem.Size`, `mem.Grow`, `mem.Write` ~:549-580) beside guest execution — the same pattern as the removed InitModule poll.

Both are properties of wazero v1.12.0 as used today. One fix direction is to serialize or avoid the shared memory-instance/module close against a running guest (or bump wazero if a release addresses it); measure the `-race` rate before and after.

**For this task.** ONE PR to `develop`, READY, `Closes #5292`, branch `feature/cleat-5292-wazero-race-classes`.

1. **Reproduce and measure first.** Write a test (or harness) that gets each race to show under `-race` (a race needs a window: state how you forced it or how many runs it took, e.g. `go test -race -count=N -run '<test>' ./engine/`). If a surface cannot be provoked on demand, say so and quote the closest evidence you could get (wazero source lines it races on). Read wazero's pinned version in `go.mod` and whether a newer release addresses either; **do not bump wazero in this task** — if a bump is the only fix, stop and report it in the PR body (Not done / proposed follow-up).
2. **Fix** by making the close and the export call ordered against the guest goroutine (e.g. one owner that waits for `_start`/the export to finish before closing, a per-module lifecycle, or a snapshot of memory state taken before guest execution where `CallExportWithSuspend` only needs it at entry). Keep the replay-refusal path and InitModule's grace behaviour intact; do not remove the `-race` tests or skip them.
3. **Tests.** The reproduction tests pass under `-race` after the change and fail before it (name the mutant or the reverted hunk that turns them red). Run them with enough `-count` to show the rate is gone; report the counts.
4. **Verify** (each command with its result line): `gofmt -l`; `go vet ./...`; the targeted `-race` runs; `go test -race -count=1 -timeout 45m -p 1 -skip ... ./engine/` once at the end or a bounded target if the full suite does not fit the time — say which you ran and how long; `bash scripts/lint.sh`; if a test is dialect-gated or skipped anywhere, its skip-ledger fragment before the first push. One `changelog.d/5292-<slug>.md` if `scripts/check-changelog-fragments.py` requires one for `engine/` paths (`section: fixed`); otherwise say so on its own line.
5. **Not in scope:** the replay-refusal path already cleared by #5291; a wazero bump; unrelated engine concurrency; the engine-race scheduled-run connection-slot failure (#5307 — another task).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5292` on its own line; body: the measured race before/after, the fix and why it is ordered, the tests and mutant, each command with its result line, Deviations (or none), Not done; every claim carries READ, MEASURED or UNMEASURED.

CONTRACT.md is binding and wins where this file and it disagree.
