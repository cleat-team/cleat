# Contract: cleat-5344-pre-push-guards (scripts/pre-push-guards.sh + make guards: run the existing check-* guards on changed paths before the first push)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

`scripts/pre-push-guards.sh` (new), `scripts/pre-push-guards_test.sh` (new, if a separate test file is the repo's convention), `Makefile`, `CLAUDE.md`, and a CI workflow step only if the repo's self-test wiring requires one (name the workflow file in the PR body; prefer none). No `changelog.d/` fragment unless a guard requires one (tooling-only; say so on its own line in the PR body).

**Not**: `.githooks/pre-push` (shared hooks directory), any existing guard script, any new rule, `checks.json`-style checklists, the clew TASK.md boilerplate. Anything else it needs, name it in the PR body. **CONTRACT.md wins where this file and the task disagree.**

- Every claim about behaviour carries READ, MEASURED or UNMEASURED. **Data boundary (SECURITY.md):** no credential, token, key or secret value in a test, a log, a response or the PR body.

## Reviewer hot spots

- The timing table names each guard's measured wall time; the mapping (or run-all choice) follows from it.
- Every guard wired in exists at the head and is one CI runs or one with a `--self-test`; guards needing a database/container are listed with the reason they are skipped.
- `--self-test` covers: a path triggers the expected guards, an unknown path triggers none, a failing guard makes the script exit non-zero naming it.
- `bash -n`, `make lint-sh`/shellcheck, `bash scripts/lint.sh`, only the listed files changed.

## Safety

- **This machine is shared.** Never run `go clean -cache` or `go clean -modcache`, never prune Docker or Go caches, never stop or remove a container you did not create, never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work.
- Never touch the dogfood box, `clew-runner`, `clew-stranger` or any `ws1-*`, `ws-cleat-*` or `wt*` container. Kill only a process you started, by pid.
- Use your own `git worktree`; never force-push. **Review phases read and think:** no container, no test, no build, no benchmark, no checkout.

## Other

- PR body: the timing table, the mapping, each command with its result line, per-claim status, Deviations (or none), Not done. Commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5344-pre-push-guards` and nothing else. Merge is by the agent; never merge on red.
