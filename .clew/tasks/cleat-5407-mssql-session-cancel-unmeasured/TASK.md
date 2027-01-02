cleat#5407: SQL Server session-context cancel — measure the three items left UNMEASURED (RCS-on blocker, another driver/pooler, the setter-sites audit)

Read cleat#5407 (three UNMEASURED items split from #3647 after the nit-cleanup re-run of the pinned tests on go-mssqldb v1.12.0), `engine/a_cancelled_call_that_sets_the_session_context_is_not_seen_by_the_next_pool_use_test.go` (its header's list of what is measured and what is left, and the blocker at the UNMEASURED path around `:228`), `auth/tenant_drop.go` and `engine.MSSQLStore`'s `sp_set_session_context` usage, `docs/audits/open-issue-audit-pass-1.md` (the setter-sites list), `scripts/skip-ledger.d/a-cancelled-call-that-sets-the-session-context-is-not-seen-by-the-next-pool-use.tsv`, and the repo's SQL Server test DSN/containers (`go.mod` carries only `github.com/microsoft/go-mssqldb`).

**For this task.** ONE PR to `develop`, READY, `Closes #5407`, branch `feature/cleat-5407-mssql-session-cancel-unmeasured`:

1. **Item 2 — `READ_COMMITTED_SNAPSHOT` on.** The current blocker is a table lock, which a snapshot reader does not wait for, so the cancel never arrives mid-call. Build a blocker that blocks under RCS on (say what it is and why it blocks a snapshot reader — e.g. a write blocked by another transaction's exclusive lock, or an explicit wait inside the procedure), run the test against a SQL Server database with RCS **on** and record the measured result (pass/fail/UNMEASURED with the exact log line). If it passes, pin it as its own test or subtest in the same file (name it); if it honestly stays UNMEASURED, say exactly what blocks it and update the skip-ledger/comment wording to match.
2. **Item 1 — a driver or pooler other than go-mssqldb.** Check whether one is reachable within the repo's existing dependencies without adding a module; only if one is, run the test through it and record the result. Otherwise record **UNMEASURED** on the issue with what would measure it (a second driver/pooler dependency) — do not add a new module dependency.
3. **Item 3 — the setter-sites audit.** From the audit's setter list, check every site outside `auth` and `engine.MSSQLStore` that sets a session context for a path that reads a policy table without setting its own context; record each site with `file:line` and found/not-found. Put the audit result (and items 1–2's outcomes) in the PR body — the PR closes #5407 on merge, so the PR is the record — not in the historical audit doc.
4. **Verify** (each command with its result line): the test per dialect the repo runs it on (focus the mssql commands; `TestACancelledCallThatSetsTheSessionContextIsNotSeenByTheNextPoolUse` on SQL Server with RCS off and on), the package's tests, `make lint` (parts triggered), `scripts/pre-push-guards.sh` for the changed paths, `python3 scripts/check-changelog-fragments.py` (test/audit only: a fragment only if the guard requires one — say).
5. **Not in scope:** the production session-reset behaviour, other SQL Server tests, `docs/audits/` edits, new module dependencies, other #3647 items (closed).

## Safety

- **This machine is shared.** Never run `go clean -cache`/`-modcache`; never prune Docker or Go caches; never stop or remove a container you did not create; never delete files this task did not create. Check `/Users/Shared/localssd/rcownie/DISK-LOW` before heavy work. Kill only a process you started, by its pid.
- Use your own `git worktree`; never force-push; never seek or print a credential. **Review phases read and think:** they start no container, run no test, no build and no benchmark, and do not check out the branch.

PR: READY; `Closes #5407` on its own line; body: for each of the three items what was measured and the result (READ / MEASURED / UNMEASURED), the RCS-on blocker and its run's log line, the setter-sites audit table, each command with its result line, Deviations (or none), Not done, containers created (or none).

CONTRACT.md is binding and wins where this file and it disagree.
