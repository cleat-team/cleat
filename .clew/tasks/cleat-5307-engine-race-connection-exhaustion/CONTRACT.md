# Contract: cleat-5307-engine-race-connection-exhaustion (engine-race scheduled run: the engine tests exhaust the PostgreSQL connection slots; a restricted login gets 53300)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`engine/the_schedule_coverage_evidence_keeps_runtime_read_only_test.go`, `engine/schedule_coverage_lifecycle_test.go`, `engine/schedule_coverage_enrollment_test.go`, `engine/testutil/` (only the test harness helpers the measurement names), `.github/workflows/engine-race.yml` (only if the measured bound genuinely needs it, with the peak quoted in the PR body). One `changelog.d/` fragment only if the repository's changelog-fragment checker requires one for these test-only paths (it should not; say so on its own line in the PR body).

**Not**: production code under `engine/` outside `engine/testutil/`; the tests of #4044, #4574, #4364; the workflow's timeout or skip list; unrelated tests. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- The measurement is quoted: `max_connections`, the suite's connection peak and what held the slots, before and after; the fix does not merely raise `max_connections` unless that is shown to be the correct bound.
- The new test fails before the fix (name the mutant); existing tests are not loosened, skipped or removed.
- `gofmt -l` empty; `go vet ./...` clean; `bash scripts/lint.sh` passes; the targeted tests per dialect with only that DSN, skips read; the whole `./engine/... -race` run reported with wall time; any dialect-gated new test has its skip-ledger fragment before the first push.
- Only the listed files changed; test-only change stated as no-changelog on its own line.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Start your own PostgreSQL container for the reproduction, one at a time, removed on every exit path; never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: the measured failure, the fix, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5307-engine-race-connection-exhaustion` and nothing else. Merge is by the agent; never merge on red.
