cleat#4044: deflake TestForeignSessionsAnswersUnderPostgresConnectionExhaustion — the exhaustion precondition must not race a shared server

Read cleat#4044 (recurrence of #2012; seen in `Tier 1 Engine Shard 2/4` on #4037, a PR touching no `engine/` file: `openProbeConnection succeeded despite holding 97 connections against a database that just refused one -- the exhaustion is not real`, `engine/testutil/foreign_sessions_reservation_test.go:84`), the test's own header comment (`engine/testutil/foreign_sessions_reservation_test.go` — it says the test now runs only where its own suite does, against servers nothing else on the runner draws from; the #2012/#3935 history), `engine/testutil/foreign_sessions.go` (`ForeignSessions`, `reserveProbeConnection`, `openProbeConnection`), `engine/testutil/scratch_database.go`, and the Tier 1 engine shard job in `.github/workflows/tier1-gate.yml` (the `postgres` service the shard's `CLEAT_TEST_POSTGRES` names — what `max_connections` it has — and every client in the job that shares it).

**The problem.** The test manufactures exhaustion by holding raw connections until the server refuses one, then requires the next probe to fail (else "the exhaustion is not real"). On the shard's shared Postgres server another client in the same job can free a slot between the refusal and the probe, so the test's own precondition fails on unrelated PRs. The issue names the routes: its own server or database with a known `max_connections` (as #2014 gave `./engine/...`), or a run where nothing else in the job is connected; and asks for a count of how often it recurs.

**For this task.** ONE PR to `develop`, READY, `Closes #4044`, branch `feature/cleat-4044-deflake-foreign-sessions`:

1. **Measure first, and say what you saw**: run the test at high `-count` under shard-like load against one Postgres (state the count, the load and the DSN), and say whether the precondition fails locally; read `tier1-gate.yml` to name the server's `max_connections` and what shares it; count recent `Tier 1 Engine Shard` failures of this test over a stated window if you can get them (`gh run list`/artifacts) — otherwise UNMEASURED.
2. **Fix it honestly, on one of the routes the issue names** (pick it in the plan and say why):
   - **its own connection budget** — the test runs against a server only it can move (its own throwaway Postgres with a known `max_connections`, as #2014 added; started by the test or the suite when Docker is available, and a documented verdict when it is not — a conditional skip needs its `scripts/skip-ledger.d/4044-*.md` entry and the baseline update the guards require); or
   - **a shared server made safe** — when the probe unexpectedly succeeds, the test keeps holding, opens more connections until the server refuses again and probes again, bounded (state the bound), failing honestly if never established; or the job gives the package a server nothing else shares.
   The assertion the test exists for is unchanged: the reservation lets `ForeignSessions` answer while a fresh connection fails. Mutant: make `ForeignSessions` open a fresh connection instead of using the reservation → the test goes red, then restore.
3. **Prove it**: the loaded high-`-count` run before/after (count and load stated), the mutant red then restored, `go test ./engine/testutil/...`.
4. **Verify** (each command with its result line): the touched tests and `go test ./engine/testutil/...`; `make lint` (go vet, parts triggered); `scripts/pre-push-guards.sh` for the changed paths; `python3 scripts/check-changelog-fragments.py` (test-only: a fragment only if the guard requires one — say); any guard the change to a script/workflow triggers.
5. **Not in scope:** the production `ForeignSessions`/`reserveProbeConnection` behaviour, other flakes, other tests' databases, the Tier 1 shard layout beyond what this fix needs.

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #4044` on its own line; body: the measurement and count, the route chosen and why, each command with its result line, per-claim status (READ / MEASURED / UNMEASURED), the mutant, Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
