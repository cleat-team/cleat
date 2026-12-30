# Contract: cleat-5292-wazero-race-classes (engine: close the remaining wazero race classes from #5288 — mod.Close vs a live _start, CallExportWithSuspend's memory-instance access)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`engine/runtime.go`, `engine/executor.go`, `engine/runtime_test.go`, `engine/wazero_kill_defers_test.go`, a new test file in the same directory if needed (name it in the PR body), one `changelog.d/` fragment only if the repository's changelog-fragment checker requires one for engine paths.

**Not**: `go.mod`/`go.sum` (no wazero bump in this task), `engine/testutil/`, the schedule-coverage tests (#5307), the replay-refusal test `TestAReplayOfATruncatedStateIsRefusedBeforeAnyGuestCall`'s assertions, other engine code. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- The race measurement is quoted before and after (command, `-count`, observed races); a surface that could not be provoked says so with the wazero lines cited.
- The fix orders close and export calls against the guest goroutine without removing InitModule's grace or the replay-refusal refusals; no test is skipped, loosened or deleted.
- `gofmt -l` empty; `go vet ./...` clean; the targeted `-race` runs and the broader `-race` run (or the bounded target) with wall time; `bash scripts/lint.sh`; any skip-ledger fragment before the first push; only the listed files changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Start your own database container if the reproduction needs one (only that dialect's DSN; removed on every exit path); never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: the measured race, the fix, the tests and mutant, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5292-wazero-race-classes` and nothing else. Merge is by the agent; never merge on red.
