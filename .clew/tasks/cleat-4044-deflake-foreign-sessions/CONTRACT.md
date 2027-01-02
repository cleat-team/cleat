# Contract: cleat-4044-deflake-foreign-sessions (TestForeignSessionsAnswersUnderPostgresConnectionExhaustion's exhaustion precondition must not race a shared server)

The base is current `develop`. The PR targets `develop`. Nothing touches `release/*`.

## Files

- `engine/testutil/foreign_sessions_reservation_test.go` (the test, its exhaustion/probe loop, its header comment)
- `engine/testutil/testutil_test.go` or a new `engine/testutil/*_test.go` beside it only if a helper lives there (name it)
- `scripts/tier-gate.sh`, `.github/workflows/tier1-gate.yml`, `scripts/skip-ledger.d/4044-*.md` only if the chosen route (its own server, a shared server made safe, or a conditional skip) needs them — name each actually changed file; the skip baseline only if a guard requires a baseline update
- `changelog.d/4044-*.md` only if the repo's changelog-fragments guard requires a fragment
- **Not**: `engine/testutil/foreign_sessions.go` (the production `ForeignSessions`/reservation helpers stay as they are), `engine/testutil/scratch_database.go` unless the route needs its documented helper (name it), other flakes, other tests' databases.

- Run `python3 scripts/check-changelog-fragments.py` (do not edit it); it names the fragment or exemption.

## Reviewer hot spots

- The route chosen is one the issue names (its own connection budget, or a shared server made safe); the PR body says what the Tier 1 shard job's Postgres is, what shares it, the recurrence count (or UNMEASURED), and why the route removes the race without hiding it.
- The test's assertion is unchanged (a fresh connection fails under exhaustion → the occupied reservation lets `ForeignSessions` answer); the mutant (a fresh connection in `ForeignSessions`) is red, restored.
- No silent pass: a precondition that cannot be established either fails honestly or reports UNMEASURED per the repo's convention, with the skip-ledger entry the guards require.
- Evidence: the high-`-count` loaded run, the mutant, `go test ./engine/testutil/...`, `make lint` parts, `scripts/pre-push-guards.sh`, the changelog guard, and any guard a script/workflow change triggers. Every claim READ / MEASURED / UNMEASURED; no secret in a test, log or PR body.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task didn't create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push.
- **Review phases read and think.** They start no container, run no test, no build and no benchmark, and do not check out the branch.

## Other

- PR body `Closes #4044` on its own line; body: the measurement and count, the route chosen and why, each command with its result line, per-claim status, the mutant, Deviations (or none), Not done, containers created (or none).
- Public wording follows CLAUDE.md rule 4; commits end with the trailers CLAUDE.md names (including `Signed-off-by:`), contiguous and last.
- Branch `feature/cleat-4044-deflake-foreign-sessions` and nothing else. Merge is by the agent; never merge on red.
