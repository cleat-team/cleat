cleat#4553 (MySQL, producers): the change feed's counter, switch and row triggers on MySQL, with the feed OFF and its counter cost measured; the read route is the next task

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task edits a new `migrations/mysql/0NN_*.sql` (the next free number at your head), new `engine/mysql_change_feed*.go` files, `engine/mysql_lifecycle.go` and `engine/mysql_publish_query_state.go` (the retry wiring only), `engine/store_change_feed.go` (the shared interface neighbourhood only), the new tests under `engine/`, `docs/operations/change-feed.md`, `docs/design/change-feed.md` (ONE sentence of section 6, named in the task), `scripts/skip-ledger.d/` fragments, one `changelog.d/` fragment. It must not run beside another task or pull request that changes any of those files: if you find one open when you start, stop and say so in your result.** **It also edits one sentence of `docs/design/change-feed.md`, which cleat-4742 and PR #4760 edit too: it must not run beside a task or pull request that edits that file either. It must not run beside the SQL Server producers task (cleat-4553-mssql-feed-producers) either: both edit the feed documents, the tenant-drop test lists and the neighbourhood of `engine/store_change_feed.go`.** It does not depend on slice 0 (MySQL has no `OUTPUT` clause).

## Background (READ at `develop` `a3a70265`, 2026-12-03; the design is `docs/design/change-feed.md`, written at `12b949a5`: confirm each place at your head and say in the PR what differs)

**What is merged for PostgreSQL (the shape to mirror, READ):** migrations `014`..`017` under `migrations/postgres/`, `engine/store_change_feed.go`, `store_change_feed_sweep.go`, and the tests `engine/the_change_feed_*_test.go` (start with `the_change_feed_producer_harness_test.go`, `the_change_feed_is_written_by_every_producer_path_test.go`, `the_change_feed_claims_and_unchanged_states_emit_nothing_test.go`, `the_change_feed_concurrency_test.go`, `the_change_feed_switch_waits_for_writers_test.go`). The PostgreSQL route answers `501` for a store that is not a `ChangeFeedReader`: **MySQL stays 501 in this task.**

**The owner's decision (design question 7): MySQL is offered, through a counter table, as tier 2 until the counter's cost is measured.** Read the design's sections 4, 5, 9, 10 and 11 in full first. What is MySQL's:
- **Single tenant (READ):** `workflow_instances` carries `tenant_id char(36) DEFAULT '00000000-0000-0000-0000-000000000000'`; the store is single-tenant by construction and has no row-level security. The feed row copies the run's `tenant_id`. **No RLS and no cross-tenant test on MySQL: say so in the PR; do not invent one.** `DropTenantDatabase` drops the database: the tenant drop needs no change (READ, and say so).
- **Position (section 4):** a counter table `change_feed_counter`, bumped by `UPDATE change_feed_counter SET pos = pos + 1` in the trigger and held to commit. Total order equals commit order and no visibility bound is needed (INFERRED, InnoDB row locking: **this task is the first to run it**). It serialises every *emitting* transaction in the database.
- **The switch (section 10) is a table of its own, `change_feed_switch`, separate from `change_feed_counter`:** an emitting trigger takes a **shared** lock on the switch row (`SELECT enabled FROM change_feed_switch ... LOCK IN SHARE MODE` or `FOR SHARE`: say which MySQL 8.4 accepts inside a trigger; UNMEASURED) **and then** the exclusive lock on the counter row; the enabler takes only the exclusive lock on the switch row. **A shared lock followed by an exclusive lock on one row is the S->X upgrade section 5 rejects (two concurrent writers would deadlock): the two tables are the point.** Enabling waits for in-flight writers, flips `enabled` and generates a new epoch (a feed-owned UUID in a `change_feed_meta` row; the epoch's server identity, `@@server_uuid`, is the read side's: not this task).
- **Triggers (section 5):** row triggers `AFTER INSERT`, `AFTER UPDATE`, `AFTER DELETE` on `workflow_instances`. Which updates emit (question 4): every state change; create; delete; every status change except one whose old and new values are both in {`ready`, `running`}. **No coalescing on MySQL** (no cheap transaction identity: section 4): its finalize and publish are each one statement (READ), so each emits once. **Whether any MySQL path writes one run's status and state in separate statements of one transaction is NOT established** (section 5): run the design's two census commands restricted to `engine/mysql_*.go` (`git grep -n -E "SET[[:space:]]+status[[:space:]]*=" -- 'engine/mysql_*.go' | grep -v _test`, and the same for `query_state[[:space:]]*=`), list every site in the PR with file:line and what it writes, and say whether any can emit an intermediate combination. State comparison: `NOT (OLD.query_state <=> NEW.query_state)` (JSON equality is semantic: READ `engine/mysql_publish_query_state.go` and `migrations/mysql/014_query_state_carries_a_version.sql` for how the version bump compares). **Nothing is sealed on MySQL (READ `engine/mysql_store.go`): no digest.**
- **The limits of a trigger (section 5, INFERRED, MySQL semantics):** a cascaded foreign-key action does not fire triggers. READ at your head that no foreign key deletes or updates a `workflow_instances` row by cascade (at `a3a70265` the six foreign keys onto it are child tables with `ON DELETE CASCADE`, so none does), say what you read, and run `git grep -n -i -E 'truncate|session_replication_role' -- engine cmd migrations | grep -v _test` for a writer outside the trigger's reach.
- **Trigger creation and the binary log:** a MySQL server with the binary log on may refuse `CREATE TRIGGER` without `SUPER` or `log_bin_trust_function_creators` (UNREAD here). The tree already creates a trigger (`migrations/mysql/003_procedures.sql`, `tenants_org_id_immutable`) and routines with `DELIMITER ;;`: READ how the migration runner and the docs handle it, say what the new migration needs from the server, and put the requirement in `docs/operations/change-feed.md`.
- **The deadlock cycle the counter creates (section 5, "MySQL's counter is outside that argument"):** `finalize_workflow_status` updates the child's `status` (the trigger takes the counter), then updates the **parent** row; a parent's own publish or finalize holds the parent row and waits on the counter: child holds the counter and waits on the parent, parent holds the parent and waits on the counter, and InnoDB rolls one back (error 1213). **No run-row lock order removes it.** The design's decision: the counter path must be **retried like the other MySQL lock failures**. READ: `isDeadlockError` and `isLockWaitTimeout` (`engine/mysql_store.go` about 32 and 40) and `finalizeWorkflowSegmentRetrying` (`engine/mysql_lifecycle.go` about 1710), which already retries the whole finalize on 1213/1205; **whether `PublishQueryState` (`engine/mysql_publish_query_state.go`) and every other MySQL writer of `status` or `query_state` is retried is NOT established.**

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing."** (Never write "does not close #4553" or any negated closing reference.) The feed is **off** when it merges; nothing reads it on MySQL yet.

**Order (commit and PUSH after each; A must be mergeable alone):**
- **A. Tables, counter, switch, enable/disable (the PG 014/015 shape), triggers NOT installed.** The migration (next free MySQL number; idempotent; run `scripts/check_migration_numbers.py` and `scripts/check-migration-versions.sh` before pushing; **never edit an applied migration**), a forward-only test (copy `the_change_feed_migration_is_forward_only_test.go`'s shape), enable/disable tests (the epoch changes, the tables are cleared, a repeated call also changes it, the switch refuses a missing meta row as PG 015 does).
- **B. The triggers and the producer tests (the PG 016 shape).** Tests, each **falsified by a named mutant** (`-run` naming only that test, short timeout; the red test name goes in the PR body):
  1. every producer path emits **exactly one row per transaction that changes a run**: create, publish, finalize, admin force-fail and force-complete, parent-close terminate, retention delete (find the MySQL statements in `engine/mysql_ops.go` and `engine/store_admin.go`). Mutant: drop one trigger;
  2. **claims and heartbeats emit nothing** (a `ready`<->`running` status change; the heartbeat statements) and every claim still works with the triggers installed. Mutant: make the status rule emit on `ready`->`running`;
  3. an unchanged JSON state emits none; a changed one emits. Mutant: drop the comparison;
  4. **`pos` is gapless and strictly increasing in commit order** with many concurrent emitting writers (INFERRED by the design; MEASURED here or UNMEASURED). Mutant: read the counter before taking the switch lock, or allocate `pos` outside the transaction: red;
  5. **the lock order:** concurrent emitting writers **plus an `enable`** over many rounds: **no deadlock** and the enable completes. Mutant: take the exclusive lock on the counter and the shared lock on the SAME row (the S->X upgrade): the test goes red with a deadlock (1213), shown;
  6. **the cycle and the retry:** a child finalize and its parent's publish concurrently, over many rounds: **both commit after retry, `pos` gapless**. **Prove the retry is reached:** a mutant that removes the retry from the publish path (and one from each other writer you wired) makes the test red with 1213; a classifier with no caller reads as done (CLAUDE.md rule 5). Wire the retry for `PublishQueryState` and name, in a table in the PR body, **every other MySQL writer of `status` or `query_state` (file:line), whether it is retried today (READ) and what you did**: a writer you did not wire is named under "Not done" as a known risk (it can now fail with 1213 where it could not before) and the feed stays off and tier 2 until it is;
  7. **tenant drop** is unaffected (READ + one test that a database drop with feed rows present succeeds), the **mixed configuration** (a writer that read "off" holds its transaction; enable waits for it and changes the epoch).
- **C. The counter-cost measurement (section 9 rows "claim throughput", "heartbeat cost", "publish and finalize p50/p99", "trigger overhead when the switch is off", "the MySQL counter's serialisation"): MEASURED or UNMEASURED.** A measurement-only test (gated so no CI job runs it: no `*_measure_test.go` is on `develop` at `a3a70265`; the open PR #4757 adds `cmd/cleat-worker/held_runs_*_measure_test.go`: if it has merged at your head, copy how it is gated; otherwise gate on an environment variable with `t.Skip` when unset, which then **needs the skip-ledger fragment**) running `PublishQueryState` and finalize at 1, 16 and 64 writers, feed **off** (triggers installed, switch off), feed **on**, and no triggers; claims and heartbeats feed off vs triggers absent. **Alternate A/B at least three times in the SAME container; report the median and the spread, never one run; say the machine, the container's platform, the MySQL version and settings, and that it is one machine.** This is the number that decides whether MySQL stays tier 2. If you cannot make a stable comparison, report UNMEASURED and what stopped you.
- **D. Docs:** `docs/operations/change-feed.md` gains a MySQL section: what is produced, that it is **off, nothing reads it and nothing sweeps it on MySQL yet, so do not switch it on outside a test** (a feed that is on and never swept grows without bound: say so in its first paragraph), the server requirement for triggers, the counter's serialisation of emitting writers (with your measured number or "UNMEASURED"), tier 2. READ how `tiers.yaml` records a feature's tier (it has no change-feed entry at `a3a70265`); write nothing you cannot place and say what you found.

- **Design-document sentence (this task also edits `docs/design/change-feed.md`: that ONE paragraph/sentence only).** PR #4760 adds to section 6 a paragraph starting `**Heads.**` that says, READ at `307cec13`, that this is PostgreSQL's sweeper, the only one built, and that `migrations/mysql` and `migrations/mssql` have no change-feed table. **That sentence becomes false for MySQL the day this PR merges: update it.** Say what it becomes, naming ONLY MySQL (so it stays true whichever of the two producers tasks merges first), e.g. "`migrations/mysql` now has the change-feed counter, switch, tables and row triggers (this change, READ at <sha>); the sweeper, the read method and the retention setter for MySQL are NOT built, and the feed stays off there." The sentence carries the status labels of this repository (READ at the sha of your head, not run), and **you do not edit any other sentence of the document**. Before and after, print and paste into the PR body: `grep -n 'have no change-feed table' docs/design/change-feed.md` (the "after" may print nothing or the SQL Server-only wording: say which). **If #4760 has not merged when you start, the paragraph does not exist: say so under "Deviations" and do not add one.** This file is also edited by cleat-4742 (the "tombstone heads" correction; merged by the time this task runs): re-read it at your head.

**If by about minute 110 B is not written, stop after A, open the PR with A only, and name B, C and D under "Not done":** state the elapsed time in the plan.

**Not for this task:** the read method, the route, `cmd/cleat-worker/`, the epoch (`@@server_uuid`), the sweeper, the retention setter, `reset-epoch`, SQL Server, PostgreSQL, `tiers.yaml` beyond what a guard forces (say what), a sealed-state digest, a coalescing mechanism for MySQL.

**Skip ledger and guards:** every new test over `registeredBackends` or one dialect is run once with ONLY the MySQL DSN set, its skip names are read, and the 4-line `scripts/skip-ledger.d/` fragment goes in the same commit (CLAUDE.md rule 1); run `scripts/check-skips.sh`, the migration guards and the whole-package guards of `engine/` BEFORE the first push.

**Time:** the implementation phase has a hard limit of 180 minutes: **estimate in the plan and CUT in this order**: A; B items 1, 2, 5, 6; then 3, 4, 7; then C (UNMEASURED if cut: then the PR names it and a maintainer decides whether MySQL's tier can be set); then D.

**Acceptance, in addition:** the design-document sentence names only MySQL, is labelled READ at your head's sha, and the `grep -n 'have no change-feed table' docs/design/change-feed.md` before/after output is in the PR body (or the Deviations line says #4760 had not merged).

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
