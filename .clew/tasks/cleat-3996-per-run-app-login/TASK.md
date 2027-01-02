cleat#3996: per-run cleat_app principal in the MySQL/SQL Server dialect test helpers, so two suites on one server do not drop each other's login

Read cleat#3996 (the hazard: the test helpers that serve a worker "as the app login" `CREATE USER 'cleat_app'@'%'` / `DROP USER IF EXISTS 'cleat_app'@'%'` on MySQL and `CREATE LOGIN cleat_app` / `DROP LOGIN cleat_app` on SQL Server — a server-global principal created and dropped at test end, so two suites on one shared server rotate each other's password and drop each other's login mid-test; the helpers in `tests/typescript/typescript_dialect_test.go` are adapted from `cmd/cleat-worker`'s `TestAWorkerBootsAndServesAsTheAppLoginOnEveryDialect`; the suggested fix of a per-run principal name for MySQL and SQL Server), `tests/typescript/typescript_dialect_test.go`, `cmd/cleat-worker/an_app_login_cannot_write_deployment_secrets_test.go`, `cmd/cleat-worker/the_shipped_app_role_scripts_actually_work_test.go`, and the shipped app-role SQL (`deploy/` role scripts — read only).

**For this task.** ONE PR to `develop`, READY, `Closes #3996`, branch `feature/cleat-3996-per-run-app-login`:

1. **Per-run principal name** for the MySQL and SQL Server test helpers (e.g. `cleat_app_<unique-per-run>`, dropped by that exact name and nothing shared), created with the same grants as today (MySQL: the same database-name pattern grant; SQL Server: the login joins the fixed database role `cleat_app_role`, so the login name can vary — confirm at your head). Keep PostgreSQL untouched (say why, per the issue). If a helper is shared by more than one test file, change it once in the helper.
2. **Prove it with two suites on one server**: the issue's own done-when — run two of these suites concurrently against one MySQL server and one SQL Server server: the pre-fix helper run (as the known-positive) drops/rotates the other's login and fails, the post-fix run passes; record both commands and their outcomes. If you cannot run the concurrent pair for a dialect, say exactly what blocked it and what is UNMEASURED.
3. **Verify** (each command with its result line): the dialect tests you touched on MySQL and SQL Server (per dialect), the package's tests; `gofmt`, `make lint` (go vet, parts triggered); `scripts/pre-push-guards.sh` for the changed paths; `python3 scripts/check-changelog-fragments.py` (test-only: a fragment only if the guard requires one — say).
4. **Not in scope:** the shipped app-role SQL under `deploy/`, production code, PostgreSQL's `cleat_app` handling, the chaos/crash harnesses, other suites' helpers beyond the two named above.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #3996` on its own line; body: the per-run naming and grants per dialect, the concurrent pre/post-fix proof per dialect (or what is UNMEASURED), each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
