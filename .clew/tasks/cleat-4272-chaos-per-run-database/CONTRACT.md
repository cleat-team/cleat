# Contract: cleat-4272-chaos-per-run-database (tests/chaos: per-run database name so the dbwrite fault's REVOKE cannot hit another run)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `tests/chaos/env_test.go` (the `chaosDatabase` constant, the create/migrate/drop path, `appDSN`, `startWorker`, cleanup registration, the dbwrite fault's REVOKE/GRANT)
- another `tests/chaos/*_test.go` only if it names the database (name it)
- a `scripts/skip-ledger.d/4272-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/4272-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: tests/crash, the engine's RLS tests, other harnesses' `cleat_app` use, the dbwrite fault's logic, production code.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- The database name is per run, built from a restricted charset, created and migrated as today, and dropped in cleanup on pass and failure; the `cleat_app` role stays shared; no fixed-name assumption remains.
- Proof: two harness runs concurrently on one server both pass after the fix (pre-fix as known-positive if it reproduces, or say it did not); a passing run leaves no `cleat_chaos_*` database.
- Evidence: the chaos test commands and result lines, `gofmt`, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4272` on its own line; body: the per-run name and cleanup, the concurrent-run proof and leftover check, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4272-chaos-per-run-database` and nothing else. Merge is by the agent; never merge on red.
