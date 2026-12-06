cleat#4796: bind the change-feed sweeper's step-2 ORDER BY to the table's `xid8` column, prove it with a differing-digit-length test, and re-measure the scan the fix changes

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits `engine/store_change_feed_sweep.go` (step 2's SELECT and ORDER BY only), a new test in `engine/` (the differing-digit-length known-positive), `docs/benchmarks/change-feed-sweeper-scan.md` (the re-measured bars), ONE sentence of `docs/operations/change-feed.md` if the numbers change the advice there, `scripts/skip-ledger.d/` fragments, one `changelog.d/` fragment, and — ONLY IF the re-measurement says so — one new PostgreSQL migration. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.**

**No start gate beyond the file hold.** READ the issue (cleat#4796) and PR #4795 in full before planning.

## The defect this fixes (MEASURED, from PR #4795's plans)

`engine/store_change_feed_sweep.go` step 2:

```sql
SELECT xid::text, seq FROM workflow_changes
 WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
 ORDER BY xid DESC, seq DESC LIMIT 1
```

`workflow_changes.xid` is **`xid8`** (`migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql:51`) and `idx_workflow_changes_poll` is `(tenant_id, def_name, xid, seq)` (`:57`). The SELECT-list expression `xid::text` carries the output label **`xid`**, and PostgreSQL resolves a bare `ORDER BY` name against output column names first (SQL standard §7.5). So the sort is on the **text** cast, not the column: the plan is a `Sort` over a `Parallel Seq Scan`, and the row picked as P can be numerically BELOW the true maximum among the eligible rows (decimal-string order, where `'9' > '100'`). The direction is bounded — the pick is always one of the eligible rows, so the error is an under-sweep, never an over-delete — but it makes the sweep do less work per pass AND makes the existing index unusable for this statement.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4796` on a line of its own, whose body says "Closes nothing."** **Estimate the total in the plan.** This slice is small and its whole risk is in the measurement discipline.

**Every claim you write in the PR body, a document or a code comment about behaviour carries one status, in words a reader sees: READ (read in code or a document at a named place, not run), MEASURED (you ran it: the command and its output are in the PR body), or UNMEASURED (not measured: say what would measure it).** A claim a design document marks INFERRED stays UNMEASURED until your PR shows the command. **Never upgrade a status** another PR or the design gave a claim.

**What to do, in this order (commit and PUSH after each item):**
1. **The fix, minimal and explicit.** Make the `ORDER BY` bind to the table's `xid8` column. The two acceptable shapes: alias the SELECT-list expression (`xid::text AS xid_text`) so `ORDER BY xid DESC, seq DESC` resolves to the COLUMN, or order by `(xid::text)::xid8 DESC` explicitly. Do not change any other part of step 2's predicate, and do not touch steps 3 or 6. Say which shape you chose and why.
2. **The test that would have caught it.** Seed `workflow_changes` for one tenant with xids of DIFFERING decimal lengths that the eligible predicate admits (e.g. a row at xid 9 and one at xid 100, or 999 and 1000 — pick values Postgres accepts as `xid8` literals) and assert step 2 returns the NUMERICALLY highest eligible position. State in the plan how you seed xids deterministically (a test helper, or an explicit `pg_current_xact_id()` ordering); if you cannot control xid values, say so and use the smallest seeded set that still distinguishes the two orders, MEASURED. **Mutant:** revert the alias/cast to the text order; the test goes red by picking the shorter string.
3. **The plan-shape test.** With the index present, assert step 2's plan is a backward index walk over `idx_workflow_changes_poll` (or an index-only equivalent) rather than a `Sort` over a scan. **Mutant:** drop the index in the test database after the migration path; the plan test goes red. Say in the PR body which plan node you asserted and quote it.
4. **Re-measure PR #4795's three bars on the SAME setup it used** (1,000,000 rows, one tenant, 7-day retention, method and generator in `docs/benchmarks/change-feed-sweeper-scan.md`): statement 2's execution time, the whole sweep transaction, and statement 2's buffers. Put the before/after table in the page and the PR body. **The index decision follows the SAME bars and the same rule #4740 fixed in advance:** if a bar is now met, say which and what it implies; if the fixed query is fast enough WITHOUT the index, the answer is still Shape A and you add NO migration — do not invent a bar after the fact.
5. **If, and only if, the bars say an index is needed:** ONE new `migrations/postgres/025_<name>.sql` (025 is the first number neither applied, pinned, nor cited — **024 is pinned by cleat-3707-tp-s4a, which dispatches before this task**; **020 and 023 are cited numbers and the citation guard refuses them** — run `check_migration_numbers.py`, `check-migration-versions.sh` and `check-postgres-migration-citations.py` and say what they printed; if 025 is taken at your head, take the next number that passes all three), forward-only, `CREATE INDEX IF NOT EXISTS`, never edit an applied file, with its plan test.
6. **The other dialect arms (READ, and MEASURED if cheap).** Check whether the MySQL and SQL Server sweep statements have the same shadowing shape (a SELECT-list expression whose output name shadows a column used in `ORDER BY`). Report each arm as READ (with the statement quoted) or MEASURED; change only what is actually wrong, and one dialect's fix must not change another's statement.
7. **Skip ledger and guards.** Any dialect-gated test runs once per dialect with ONLY that dialect's DSN set, its skips are read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit; run `scripts/check-skips.sh` and the pinned lint before the first push.
8. **A changelog fragment**; the PR body says which measurements are MEASURED and which are READ, with commands and summary lines.

**What this slice does NOT do:** change the sweep's semantics beyond the ORDER BY binding, touch the change-feed read route or the switch, add the MySQL/SQL Server feed read (other tasks), or edit any applied migration. Say so under "Not done".

**Time.** The implementation phase has a hard limit of 120 minutes: **estimate in the plan and CUT in this order**: (6) to READ-only claims; then (3)'s mutant to a named UNMEASURED; then (5), by concluding Shape A with the numbers. **Never cut:** the fix, the differing-digit-length test and its mutant, or the re-measured three-bar table.

## Acceptance

- What the task below asks for is built, or the PR says which part is not, and why.
- Tests that fail without the change and pass with it. Show that they fail: revert the fix, or disable
  the new arm, and name the test that went red and why (a red for an unrelated reason proves nothing).
- The Go modules you touched build, vet and test; for `dashboard/`, its tests and build pass.
- The PR body says what you ran, with each command and its summary line, and labels each claim
  measured, derived or read from the code.
- **Nothing here is promoted or deployed.** Live checks are operator steps after a promotion; list them.

CONTRACT.md is binding and wins where this file and it disagree.

- **Changelog:** a change users or operators can see adds one fragment, `changelog.d/<task id>.md`, as `changelog.d/README.md` says. Never edit `CHANGELOG.md`: it changes only at a release.

## Every task

- **No task changes the settings of `cleat-team/clew`**, **and no task touches
  `cleat-team/clew-public-feedback`** at all.
- **The session's PAT can't push `.github/workflows/`.**
- **clew-service stores no sensitive content.** Don't add a stored field that holds content.
- **No node waits on a deploy or an agent release.** Live checks are operator steps after promotion,
  listed in the PR.
- Fetch git refs without `--depth` (#547).
- **This machine is shared.**
  - Never run `go clean -cache` or `-modcache` or any prune.
  - Never delete outside your worktree and your own temp directories.
  - Never stop or remove containers or VMs you didn't create.
  - **Never connect to `ws-cleat-*` containers** (cleat's own test databases).
  - **Don't run `deploy/staging.sh`.** If the change needs a staging proof, say what it is under
    "Operator steps" in the PR.
  - **Before heavy work** (a full build, a test run, starting containers), check that
    `/Users/Shared/localssd/rcownie/DISK-LOW` does not exist. An hourly job writes it below 30 GB free.
    If it exists, don't start the work: stop, and say in your result that the machine is low on disk.
  - Containers you start for tests publish to ephemeral host ports (`-p 127.0.0.1::5432`, or
    testcontainers' random ports), never a fixed one, and you remove them when you finish.
  - **Start at most one database container at a time, PostgreSQL only** (the disk and the Docker VM are shared).
  - **Remove every container you create with `docker rm -f -v`** (the `-v` removes its anonymous volumes,
    which otherwise stay behind and fill the disk), also after a failed run, and say in your PR body what you
    created (names, images) and that each is gone.
