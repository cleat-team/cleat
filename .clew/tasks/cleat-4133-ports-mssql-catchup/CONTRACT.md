# Contract: cleat-4133-ports-mssql-catchup (dbos-transact-py on mssql catch_up timeout: diagnose cleat, fix if cleat is at fault)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/mssql_schedules.go`, `engine/schedules.go` (the catch_up schedule path on SQL Server; only what the diagnosis shows needs changing)
- `engine/mysql_ops.go`, `engine/cron.go`, `engine/schedule_idempotency.go`, `engine/store_lifecycle.go`, `engine/step_dispatcher.go` only if the diagnosis names the fault there (name the change)
- the regression test: an existing schedule/cron dialect test file or a new one beside them (engine or tests/conformance; name the file in the PR)
- `changelog.d/4133-*.md` only if `scripts/check-changelog.sh origin/develop HEAD` requires a fragment
- **Not**: `cleat-team/cleat-ports` (another repository; read-only), the durabletask-go sweep (cleat-ports#284), other nightly legs, `go.mod`.

## Reviewer hot spots

- The PR body quotes the latest failing nightly leg's evidence and the cleat-ports test's own wait/bound; the diagnosis (cleat defect or harness) follows from a measured repro on the real SQL Server harness, compared with PostgreSQL.
- If cleat is fixed: the mutant (revert) is red then restored; the dialect tests run on all three dialects the repo runs; `Closes #4133` appears only with the verified cleat fix.
- If cleat is not at fault: no closing line, the evidence and the cleat-ports change needed are under Not done, and the issue carries the findings.
- Every claim carries READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4133` on its own line only when the cleat fix is the answer; body: evidence, diagnosis, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4133-ports-mssql-catchup` and nothing else. Merge is by the agent; never merge on red.
