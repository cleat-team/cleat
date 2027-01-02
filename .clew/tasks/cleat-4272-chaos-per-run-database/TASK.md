cleat#4272: tests/chaos — a per-run database name (dropped in cleanup) so the dbwrite fault's REVOKE cannot hit another harness run

Read cleat#4272 (every chaos run shares one fixed database `cleat_chaos` on `CLEAT_CRASH_DB`'s server and the `dbwrite` fault runs `REVOKE INSERT ON event_history FROM cleat_app, cleat_tenant_…` for `CLEAT_CHAOS_DBHOLD` — a table privilege in the shared database, so a second harness run on the same server in that window has its workers' event writes refused; the suggested fix: a per-run database name `cleat_chaos_<random>`, dropped in cleanup, keeping the `cleat_app` role shared) and `tests/chaos/env_test.go` (`chaosDatabase = "cleat_chaos"` at `:49`, `appDSN`/`startWorker` deriving from it, the create/drop and migration path around `:100`–`:140`, the dbwrite fault around `:611`).

**For this task.** ONE PR to `develop`, READY, `Closes #4272`, branch `feature/cleat-4272-chaos-per-run-database`:

1. **Make the database name per run** (e.g. `cleat_chaos_<unique suffix>`, built like the repo's other scratch databases — name is quoted/restricted so nothing can inject), created and migrated as today, and **dropped in cleanup** whether the test passes or fails (state how cleanup is registered). Keep the shared `cleat_app` role. Check every place that assumes the fixed name (`chaosDatabase` is the one constant per the issue — verify at your head).
2. **Prove it**: two harness runs started together against one server (two `go test ./tests/chaos/...` processes on the same `CLEAT_CRASH_DB` with a `dbwrite` case and a window overlapping `CLEAT_CHAOS_DBHOLD`) both pass after the fix; show the pre-fix failure as the known-positive if it reproduces (or say it did not reproduce and what you observed). Also show a passing run leaves no `cleat_chaos_*` database behind.
3. **Verify** (each command with its result line): the chaos tests you ran (which cases; the harness needs `CLEAT_CRASH_DB`/its Postgres — name the DSN setup), `gofmt`, `make lint` (go vet, parts triggered), `scripts/pre-push-guards.sh` for the changed paths, `python3 scripts/check-changelog-fragments.py` (test-only: a fragment only if the guard requires one — say).
4. **Not in scope:** tests/crash, the engine's RLS tests, other harnesses' `cleat_app` use, the dbwrite fault's logic, production code.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4272` on its own line; body: the per-run name and cleanup, the concurrent-run proof and the leftover check, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
