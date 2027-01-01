# Contract: cleat-4979-mysql-poolcap-check (MySQL pool-capability CHECK and the served-ids test's positive control)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- a new MySQL migration `migrations/mysql/031_*.sql` (the next free number; name it) — or `migrations/mysql/026_the_pool_records_which_capabilities_a_worker_serves.sql` only if the repo's rule allows editing an applied migration (say which and why)
- the MySQL dialect test for the constraint (an existing migration/pool test file or a new one — name it)
- `cmd/cleat-worker/served_calls_are_only_call_ids_test.go`
- `scripts/skip-ledger.d/4979-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/4979-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: `migrations/postgres/028_*`, `migrations/mssql/043_*` (they already have it), other slice-3 items, the served-calls filter's behaviour.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- The MySQL constraint mirrors the siblings' exact bound and style; the version the dialect tests run on enforces CHECK; the empty-id insert is refused and a valid row accepted (result lines), red before the migration, green after.
- The served-ids test has a positive control and a red-before (a narrower filter fails it); the mutant run is quoted.
- `make lint` parts, `scripts/pre-push-guards.sh` (migration guards included), the changelog guard; every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4979` on its own line; body: the migration, the MySQL test result, the served-ids mutant, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4979-mysql-poolcap-check` and nothing else. Merge is by the agent; never merge on red.
