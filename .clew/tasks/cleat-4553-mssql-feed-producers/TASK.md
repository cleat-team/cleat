cleat#4553 (SQL Server, producers): the change feed's tables, switch and triggers on SQL Server, with the feed OFF; the read route is the next task

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits a new `migrations/mssql/0NN_*.sql` (the next free number at your head), `engine/store_change_feed.go` and new `engine/mssql_change_feed*.go` files (the producers' store side only), `cmd/cleatctl/droptenant_mssql.go`, `internal/tenantdrop/`, the new tests under `engine/` and `cmd/cleatctl/`, `docs/operations/change-feed.md`, `docs/design/change-feed.md` (ONE sentence of section 6, named in the task), `scripts/skip-ledger.d/` fragments, one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It starts only after the slice-0 task (cleat-4553-s0-mssql-output-rewrite: the four `OUTPUT` statements on `workflow_instances` rewritten with `INTO`, and its guard) has merged: if that is not on your base, stop and say so: the task was started too early.** **It also edits one sentence of `docs/design/change-feed.md`, which cleat-4742 and PR #4760 edit too: it must not run beside a task or pull request that edits that file either. It must not run beside the MySQL producers task (cleat-4553-mysql-feed-producers) either: both change `engine/store_change_feed.go`'s neighbourhood, the feed documents and the tenant-drop lists.**

## Background (READ at `develop` `a3a70265`, 2026-12-03; the design is `docs/design/change-feed.md`, written at `12b949a5`: confirm each place at your head and say in the PR what differs)

**What is merged for PostgreSQL (the shape to mirror, READ):** migration `014_the_change_feed_tables_exist_and_are_off.sql` (the four tables, `admin.change_feed_enable` / `_disable`, grants, row-level security), `015` (the switch refuses a missing meta row), `016_the_change_feed_is_written_by_triggers.sql` (`change_feed_capture()`, coalescing, the digest, lock namespace 1668047718), `017` (retention setter, reset-epoch); the store side `engine/store_change_feed.go` and `store_change_feed_sweep.go`; the tests `engine/the_change_feed_*_test.go` (start with `the_change_feed_producer_harness_test.go`, `the_change_feed_is_written_by_every_producer_path_test.go`, `the_change_feed_claims_and_unchanged_states_emit_nothing_test.go`, `the_change_feed_concurrency_test.go`, `the_change_feed_switch_waits_for_writers_test.go`, `the_change_feed_tables_are_tenant_isolated_test.go`). PostgreSQL's route `GET /api/workflows/changes` (`cmd/cleat-worker/changes_route.go`) answers 501 for a store that is not a `ChangeFeedReader`: **SQL Server stays 501 in this task.**

**The owner's decision (design questions 3 and 7): SQL Server gets the feed, by the slice-0 rewrite.** This task is the SQL Server producer half. **Read the design's sections 4, 5, 8, 9 and 10 in full first;** the parts that are SQL Server's are:
- **Row and position (section 4/5):** `workflow_changes` with `pos rowversion` (no `xid`, no `seq`); read side (a later task) takes rows with `pos > @cursor AND pos < MIN_ACTIVE_ROWVERSION()`. The writer side must make the **premise** true, and the premise is INFERRED by the design: *a row written or updated by an open transaction has a `rowversion` at or above `MIN_ACTIVE_ROWVERSION()` until that transaction commits, and updating a row gives it the update's new `rowversion`*. **This task is the first to run either: each is a MEASURED test or it is UNMEASURED.**
- **Producer (section 5):** statement triggers `AFTER INSERT` / `AFTER UPDATE` / `AFTER DELETE` on `workflow_instances`, set-based over `inserted`/`deleted`; a run's status, state and `def_name` are on one row. **Which updates emit (question 4):** every state change; create; delete; every status change except one whose old and new values are both in {`ready`, `running`}. **No result set from a trigger body** (a bare `SELECT` would break the claim callers): `SET NOCOUNT ON`, `INSERT ... SELECT`, `UPDATE` only. **Compare `query_state` with the same binary collation `migrations/mssql/022_query_state_carries_a_version.sql` uses** (`Latin1_General_100_BIN2`), with NULL compared explicitly: READ 022's reasoning and mirror it. Nothing is sealed on SQL Server (READ `engine/mssql_store.go`), so there is **no digest**: say so in the migration header.
- **Coalescing (section 5):** one row per run per transaction: the head row records the transaction that last emitted (`CURRENT_TRANSACTION_ID()`); a trigger that finds its own transaction there **updates** the outbox row it already inserted. The design states the assumption that the id may repeat after a restart and says "compare the head's `changed_at` with the transaction's start time, or use a non-repeating token; not measured". **Decide, say which, and show why with a test; READ whether the per-tenant role may read `sys.dm_tran_current_transaction` (it may need `VIEW SERVER STATE`: UNREAD here; if it may not, use the other option).**
- **The switch (section 10):** one per-database value; a writer takes **`sp_getapplock` in Shared mode, owner Transaction**, after the transition test, then reads `enabled`; enable/disable take the **Exclusive** lock, wait for in-flight writers, flip `enabled` and generate a new epoch, and clear the three tables. READ the two precedents (`engine/library_prefix.go` about line 102, `engine/secret_key_gate.go` about 328) for how this repository calls `sp_getapplock` and checks its return code, and for the lock timeout it uses. Whether `TRUNCATE` is allowed on a table a security policy covers is UNREAD: measure, or use `DELETE` through a context the policy admits (READ how `admin.` procedures and `droptenant_mssql.go` do it).
- **Row-level security (section 8):** a `TenantFilter_` security policy on `workflow_changes`, `workflow_change_heads`, `workflow_change_marks`. **`migrations/mssql/003_procedures.sql` is generated and drops and recreates every `TenantFilter_*` policy first (error 3729 otherwise); `engine/testutil` restores the plain predicate by replaying it.** READ `docs/contributor/migrations.md` and `engine/testutil/mssql_admin_predicate_restore_test.go` and say how a policy created in a **new** migration is dropped and restored by the test helper (UNREAD whether it is: if it is not, that is a finding and a test must cover the new policy).
- **Grants (section 5, "SQL Server grants"):** a DML trigger runs in the caller's security context and ownership chaining did not cover it (READ `engine/testutil/mssql_row_disappearance.go`, measured 2026-09-16): the per-tenant role needs explicit `INSERT`/`UPDATE`/`SELECT` on the feed tables. **Every producer test runs through a per-tenant pool, not `sa`** (READ `openMSSQLTenantStore`, `engine/store_backends_test.go` about 159).
- **Tenant drop is a producer path (section 5):** `internal/tenantdrop.MSSQLTables` is derived from a query, so the new tables appear in it; `cmd/cleatctl/droptenant_mssql.go` deletes table by table: **the feed tables go AFTER `workflow_instances`**, so the tombstones the drop's own delete emitted go too. The existing pins (`cmd/cleatctl`'s `TestThePreviewNamesEveryTenantOwnedTable`, `engine`'s `TestEveryTenantOwnedTableIsEmptiedByDropTenant`) will go red until their lists gain the tables: expected.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4553" or any negated closing reference.) The feed is **off** when it merges; nothing reads it on SQL Server yet.

**Order (commit and PUSH after each):**
- **A. Tables, switch, tenant drop (the PG 014/015 shape), triggers NOT yet installed.** The migration (next free SQL Server number; idempotent; take the number guards' advice: run `scripts/check_migration_numbers.py` and `scripts/check-migration-versions.sh` before pushing), the switch procedures, the policy, grants, the tenant-drop change and its two pins, the forward-only test (copy `the_change_feed_migration_is_forward_only_test.go`'s shape), a cross-tenant known-positive on the tables. **This commit must be mergeable alone.**
- **B. The triggers and the producer tests (the PG 016 shape).** The three triggers, the coalescing, the switch read. Tests (each **falsified by a named mutant, run with `-run` naming only that test, a short timeout**; the red test name goes in the PR body):
  1. every producer path emits **exactly one row per transaction that changes a run**: create, publish, finalize, admin force-fail and force-complete (`engine/store_admin.go`: find the SQL Server statements), parent-close terminate, retention delete. Mutant: drop one trigger; that path's test goes red for that reason;
  2. **claims and heartbeats emit nothing** (a status change that is both-in-{ready, running}; the heartbeat statements) AND the **claim path, both defer-phase statements and every other `workflow_instances` update still work with the triggers installed, through a per-tenant pool** (this is the slice-0 dependency: show it green; if red with Msg 334, slice 0 is not on your base: stop). Mutant: make the status rule emit on `ready`->`running`: the count test goes red;
  3. an unchanged state emits none (the `BIN2` comparison; a state that differs only in key case DOES emit: say which way it goes and why, as 022 does). Mutant: compare with the default collation: red;
  4. **the premise tests (MEASURED or UNMEASURED):** (i) while a transaction that emitted is open, `MIN_ACTIVE_ROWVERSION()` read from another connection is at or below the row's `pos`; the row's `pos` is above it until commit; (ii) a coalesced row's `pos` after the update is greater than before. Mutant: emit in a separate statement transaction (`autonomous` is not available: say how you built the mutant) or state UNMEASURED;
  5. coalescing: finalize that writes status and state in the same statement yields one row `(done, new state)`; a second transaction on the same run yields a second row; the id-reuse case from the Background (a head whose stored transaction id equals the current one but whose time differs does NOT coalesce). Mutant: drop the time comparison: red;
  6. the switch: a writer that read "off" holds its transaction, `change_feed_enable` waits for it and changes the epoch; with the feed off nothing is written; enable/disable clear the tables. Mutant: take the lock in Update mode instead of Shared: the concurrency test goes red (or say why it cannot);
  7. concurrency: concurrent publish, finalize, force-fail and retention delete on one run over many rounds: no deadlock, `pos` strictly increasing for one run's rows (on SQL Server the per-run order follows the head lock: INFERRED, your test is the first to run it);
  8. **tenant drop** with runs and feed rows present leaves zero rows in all three feed tables; cross-tenant known-positive (a principal of tenant B reads nothing of A's feed, and the same test as A shows the data);
  9. RCSI: run the tests above **once with `READ_COMMITTED_SNAPSHOT` ON and once OFF** (the test containers run with it OFF, production with it ON: READ `docs/reference/database-backends.md` section 8.5): `ALTER DATABASE ... SET READ_COMMITTED_SNAPSHOT ON` in the test's own database. Say which tests were run in which mode.
- **C. Docs:** `docs/operations/change-feed.md` gains a SQL Server section (what is produced, that it is off, that **nothing reads it and nothing sweeps it on SQL Server yet, so do not switch it on outside a test**: a feed that is on and never swept grows without bound: say so in the first paragraph); the tier is **not** set here (READ: `tiers.yaml` has no change-feed entry at `a3a70265`; read how the PostgreSQL slices record their tier, say what you found and write nothing you cannot place).

- **Design-document sentence (this task also edits `docs/design/change-feed.md`: that ONE paragraph/sentence only).** PR #4760 adds to section 6 a paragraph starting `**Heads.**` that says, READ at `307cec13`, that this is PostgreSQL's sweeper, the only one built, and that `migrations/mysql` and `migrations/mssql` have no change-feed table. **That sentence becomes false for SQL Server the day this PR merges: update it.** Say what it becomes, naming ONLY SQL Server (so it stays true whichever of the two producers tasks merges first), e.g. "`migrations/mssql` now has the change-feed tables and statement triggers (this change, READ at <sha>); the sweeper, the read method and the retention setter for SQL Server are NOT built, and the feed stays off there." The sentence carries the status labels of this repository (READ at the sha of your head, not run), and **you do not edit any other sentence of the document**. Before and after, print and paste into the PR body: `grep -n 'have no change-feed table' docs/design/change-feed.md` (the "after" may print nothing or the MySQL-only wording: say which). **If #4760 has not merged when you start, the paragraph does not exist: say so under "Deviations" and do not add one.** This file is also edited by cleat-4742 (the "tombstone heads" correction; merged by the time this task runs): re-read it at your head.

**If by about minute 100 the triggers (B) are not written, stop after A, open the PR with A only, and name B under "Not done":** a follow-up task takes B. State the elapsed time in the plan.

**Not for this task:** the read method, the route, `cmd/cleat-worker/`, the epoch probes (`recovery_fork_guid`), the sweeper, the retention setter, `reset-epoch` (each is a separate SQL Server task after this), any change to a non-SQL-Server migration or store file beyond the shared lists named in the files line, MySQL, `tiers.yaml`, a sealed-state digest (nothing is sealed here).

**Skip ledger and guards:** every new test over `registeredBackends` or one dialect is run once with ONLY the SQL Server DSN set, its skip names are read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit (CLAUDE.md rule 1); run `scripts/check-skips.sh`, the migration guards and the whole-package guards of `engine/` BEFORE the first push.

**Time:** the implementation phase has a hard limit of 180 minutes: **estimate in the plan and CUT in this order**: A (alone mergeable); B items 1, 2, 6, 8; then 3, 4, 5; then 7 and 9 (mark each cut one UNMEASURED); then C.

**Acceptance, in addition:** the design-document sentence names only SQL Server, is labelled READ at your head's sha, and the `grep -n 'have no change-feed table' docs/design/change-feed.md` before/after output is in the PR body (or the Deviations line says #4760 had not merged).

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
