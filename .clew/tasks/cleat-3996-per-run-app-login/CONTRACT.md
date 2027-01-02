# Contract: cleat-3996-per-run-app-login (per-run cleat_app principal in the MySQL/SQL Server dialect test helpers)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `tests/typescript/typescript_dialect_test.go`
- `cmd/cleat-worker/an_app_login_cannot_write_deployment_secrets_test.go`
- `cmd/cleat-worker/the_shipped_app_role_scripts_actually_work_test.go` only if it shares the helper (name the change)
- a shared helper test file beside either, only if the helper lives there (name it)
- `scripts/skip-ledger.d/3996-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/3996-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: the shipped app-role SQL under `deploy/`, production code, PostgreSQL's `cleat_app` handling, tests/chaos, tests/crash, other suites' helpers.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- MySQL and SQL Server helpers create and drop a per-run principal (dropped by that exact name, nothing shared); grants equal today's; SQL Server joins `cleat_app_role` as today; PostgreSQL unchanged with the reason stated.
- Proof: two suites concurrently on one MySQL server and one SQL Server server — pre-fix fails (known-positive), post-fix passes; or the exact UNMEASURED reason.
- Evidence: the per-dialect test commands and lines, `gofmt`, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #3996` on its own line; body: the naming and grants per dialect, the concurrent proof per dialect, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-3996-per-run-app-login` and nothing else. Merge is by the agent; never merge on red.
