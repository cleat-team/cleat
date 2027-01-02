# Contract: cleat-5407-mssql-session-cancel-unmeasured (SQL Server session-context cancel: measure the three UNMEASURED items from #3647)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/a_cancelled_call_that_sets_the_session_context_is_not_seen_by_the_next_pool_use_test.go` (the RCS-on blocker/test or subtest; the header comment)
- a new `engine/*_test.go` beside it only if the RCS-on case is its own file (name it)
- `scripts/skip-ledger.d/a-cancelled-call-that-sets-the-session-context-is-not-seen-by-the-next-pool-use.tsv` only if the skip wording changes
- `scripts/skip-ledger.d/5407-*.md` only if a conditional skip or fixture triggers one
- `changelog.d/5407-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: production code (`auth/`, `engine/` non-test, `engine.MSSQLStore`), `docs/audits/`, new module dependencies in `go.mod`/`go.sum`, other SQL Server tests, other #3647 items.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- Item 2: a blocker that actually blocks a `READ_COMMITTED_SNAPSHOT`-on reader is stated and measured; the SQL Server run's log line is quoted (test passes and is pinned, or the exact UNMEASURED reason and the skip-ledger/comment updated to match). The existing RCS-off run is unchanged.
- Item 1: measured only if a second driver/pooler is reachable in existing deps; otherwise UNMEASURED with the reason — no new module dependency.
- Item 3: the setter-sites audit lists each site outside `auth` and `engine.MSSQLStore` with `file:line` and found / not found (a policy read without its own context); any real gap found is named on the issue/PR for its own task rather than fixed here (say).
- Evidence: the per-dialect test commands with result lines (mssql RCS off and on), `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #5407` on its own line; body: for each item what was measured and the result, the RCS-on blocker and log line, the audit table, each command with its result line, per-claim status, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-5407-mssql-session-cancel-unmeasured` and nothing else. Merge is by the agent; never merge on red.
