# The change feed (switching it on, what writes it, retention and resync)

The route that reads the feed, `GET /api/workflows/changes`, is described in [the reference page](../reference/change-feed.md). This page is the operator's side: the switch, what writes the feed, how long it keeps rows, the cost of waiters, and what to do after a `410`.

Migration 014 (cleat#4553) creates the change feed's tables and the functions that switch it, and migration 016 installs the triggers that write them. The switch is off by default, and while it is off the route answers `409 change_feed_disabled` (READ: `migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql`, `016_the_change_feed_is_written_by_triggers.sql`). With the switch off the triggers read it and return, so a run's writes are unchanged and nothing is recorded. The feed is built for PostgreSQL first; SQL Server and MySQL each have every piece (the producers, the read method, the sweeper, the retention setter and `reset-epoch`), with the switch off by default (see [SQL Server](#sql-server) and [MySQL](#mysql) below).

The design is `docs/design/change-feed.md`.

## SQL Server

**SQL Server has all four texts of cleat#4553 merged: the producers (migrations 026 and 031), the read method, the sweeper and the retention setter and `reset-epoch` (migration 032). The switch ships OFF and is not changed by this page.** With the switch off, `GET /api/workflows/changes` reaches a SQL Server store and answers `409 change_feed_disabled` (MEASURED at the store by `TestADisabledSQLServerFeedRefusesEveryRead`). With it on, every SQL Server worker's retention loop sweeps the feed (MEASURED by `TestASQLServerWorkerWithAllRunRetentionFlagsAtZeroSweepsAnEnabledFeed`), so an enabled feed no longer grows without bound. This page says what is measured and what is not; it does not say the dialect is supported: `tiers.yaml`'s `change-feed` entry lists SQL Server as not supported (READ, `SUPPORTED on postgres … NOT on mysql, sql server or a sharded worker`), and promoting it is a maintainer's decision. **Not measured on SQL Server: a restore (and so whether `reset-epoch` is enough after one), the sweep's cost on a large feed, two real sweepers racing (and whether a 2627 can occur), how writers queue behind the setter or `reset-epoch`, a sweep-versus-emitter deadlock, escalation above 6,000 rows, and lock behaviour of the P read.**

Migration 026 (cleat#4553) creates the tables and the switch. Migration 031 installs one `AFTER INSERT, UPDATE, DELETE` trigger on `dbo.workflow_instances`. With the switch on, a run's creation, a change of its `status` or `query_state` and its deletion write one row per run per transaction (a tombstone on delete), with `pos` a `rowversion`, and a heartbeat, a claim of a run that owes no defer phase, or an unchanged state writes nothing. With the switch off the trigger reads it and writes nothing. (READ: `migrations/mssql/026_the_change_feed_tables_exist_and_are_off.sql`, `031_the_change_feed_is_written_by_a_trigger.sql`.)

**Permissions, from the moment migration 031 is applied: no feed-table grant is needed, MEASURED 2026-12-27 UTC (cleat#5087).** On SQL Server 2022 (16.0.4335.5) with all 33 migrations applied (the full set when this was measured; `ls migrations/mssql | grep -c '^[0-9]'` counted 35 on 2026-12-29, and the run was not repeated on them), a login that was in no role and held `SELECT, INSERT, UPDATE, DELETE` on `dbo.workflow_instances` only was refused (Msg 229) a direct `SELECT` on `dbo.change_feed_meta`, a direct `INSERT` into `dbo.workflow_changes` and a direct `INSERT` into `dbo.workflow_state_sort`. The same login changed a run's status and its state with the feed off, and changed a status with the feed on (one `workflow_changes` row and one `workflow_change_heads` row), with no error. The triggers' reads and writes chained: the triggers and every table they touch are owned by `dbo` and name each other statically. Ownership chaining is lost when the trigger writes an object with a different owner, which the same run showed (Msg 229 on an object in a schema owned by another user); nothing in the shipped migrations does that. Migration 031's header says the opposite (a permission error until `SELECT` on `dbo.change_feed_meta` is granted) and is not edited, because a changed byte in an applied migration makes the database refuse to start (`migration/chain_identity.go`); this page is the current statement. `cleat_app_role` still has the grants (migration 026), which do no harm.

**The switch.** `admin.change_feed_enable` and `admin.change_feed_disable` take the row's X lock (waiting for any in-flight writer that read it), flip `enabled`, generate a new epoch and `TRUNCATE` the three tables. The switch itself has no operator CLI; call the procedure directly. `cleatctl change-feed` sets the retention and resets the epoch (below). With the feed off a writer is unaffected beyond the trigger's shared-lock read of the switch row, which the trigger takes only for a statement that changes a status or a state; enabling waits for every such writer that is still in flight.

**Every writer must carry a tenant `SESSION_CONTEXT`.** The trigger runs in the caller's security context with the caller's `SESSION_CONTEXT`, and the feed tables carry a `TenantFilter_*` security policy that blocks an INSERT whose `tenant_id` does not match it (SQL Server error 33504). That applies to `sa` too: a connection with no tenant set is refused, not silently filtered. This is the same requirement `workflow_instances` already has.

**A dropped tenant.** `admin.drop_tenant` deletes the tenant's three feed tables after its `workflow_instances` rows, so the tombstones the drop's own delete will emit are removed too.

**Reading on SQL Server.** The rules are in [the database-tier explanation](../explanation/change-feed-database-tier.md#sql-server-rules). What an operator needs from them:

* **Run with `READ_COMMITTED_SNAPSHOT` on**, as production does (`docs/schema-partitioning-design.md` Decision 5, READ). With it off, a read returned while an emitting transaction was open in every case measured (same definition, another definition, another tenant), but two emitting writers waited on each other (MEASURED once; the lock is UNMEASURED).
* **The epoch probe** reads `recovery_fork_guid` from `sys.database_recovery_status`. A fresh database allowed it for both `sa` and a `cleat_app_role` member (MEASURED). If your login is refused, cannot see the row, or the value is NULL, the epoch is the feed's own UUID alone, the worker logs `change feed epoch probe: <branch>: the epoch is the feed's own UUID, and a restore is not detected` once per connection pool, **and the restore runbook must run `reset-epoch`** (below). If the probe is allowed, whether a restore is detected is INFERRED and UNMEASURED.

### Retention and the sweeper (SQL Server)

**The rule.** Per tenant, the sweep finds P, the highest position among the tenant's rows older than the cutoff **and** below the bound (`MIN_ACTIVE_ROWVERSION()`, read alone and first, so a sweep never passes a row of an open transaction: MEASURED by `TestASQLServerSweepNeverPassesARowOfAnOpenTransaction` and `TestTheSQLServerSweepReadsItsBoundBeforeItsP`), deletes **every** row of the tenant at or below P (newer by time or not: MEASURED by `TestASQLServerSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired`) and sets the tenant's low-water mark to P in the same transaction, never lowering it (MEASURED by `TestASQLServerSweepNeverLowersTheLowWaterMark`; a failure between the delete and the mark leaves neither done: `TestASQLServerSweepThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone`). A head whose run no longer exists and whose `changed_at` is past the cutoff is deleted, and the head of a live run never is (MEASURED by `TestASQLServerSweepDeletesADeadHeadOlderThanTheCutoffAndKeepsTheRest`). A sweep of one tenant touches no other tenant's rows, marks or heads (MEASURED by `TestASQLServerSweepForOneTenantTouchesNoOtherTenantsRowsMarksOrHeads`). The default retention is 7 days (READ, migration 026).

**What the sweep locks, and what is not measured.**
* The rows statements carry `READPAST`, so they skip a row an open emitter holds instead of waiting for it (MEASURED with `READ_COMMITTED_SNAPSHOT` off and on by `TestASQLServerSweepNeverPassesARowOfAnOpenTransaction`, which returns while the open writer's row is still uncommitted).
* **With `READ_COMMITTED_SNAPSHOT` off, the heads `DELETE` waits on an open transaction that holds a run row (MEASURED by `TestASQLServerSweepWaitsOnALiveRunRowAndNeverSweepsItsHead`; its own `READPAST` skip of a locked dead head by `TestASQLServerSweepSkipsALockedDeadHeadAndDeletesTheRest`), and can deadlock with an emitter (INFERRED from the lock order in migration 031; the deadlock is UNMEASURED).** The sweep runs at `DEADLOCK_PRIORITY LOW` on a connection it resets afterwards (MEASURED by `TestASQLServerSweepLeavesItsPooledConnectionAtNormalDeadlockPriority`), so in a cycle with an ordinary session the sweep is the victim, and a 1205 is retried by the engine's existing retry wrapper (READ, `engine/mssql_retry.go`). Production runs with it on.
* **Every `DELETE` is bounded to 2,000 rows a statement** (cleat#2060's bound), so that no statement reaches the roughly 5,000-lock point at which SQL Server escalates to a table lock that would block every tenant's event writes. **MEASURED at 6,000 rows only**: `index_lock_promotion_count` did not move on `workflow_changes` or `workflow_change_heads`, with `READ_COMMITTED_SNAPSHOT` off and on (`TestASQLServerSweepOfMoreRowsThanTheEscalationThresholdTakesNoTableLock`). Escalation above that size, by lock memory or by a scan past the transaction's own deleted rows, is INFERRED and UNMEASURED: all chunks run in one transaction (so the delete and the mark still commit together), which holds an exclusive lock on every row deleted until it commits. The sentence "writers do not wait on a sweep's table lock" is a claim about the two chunked `DELETE`s at that size, not about the P read, whose lock footprint is UNMEASURED.
* **Cost.** No index serves `(tenant_id, pos)` or `changed_at` (READ, migration 026), so finding P and each delete chunk scan the tenant's rows, and later chunks re-scan the rows the same transaction already deleted (INFERRED). The only measurement is the test's own: a sweep of 6,000 rows and 6,000 heads took about a quarter of a second on one machine. The cost on a large feed is UNMEASURED.
* The sweep holds a shared lock on the switch row to commit, as the emitters do, so an operator's `set-retention`, `reset-epoch`, `enable` or `disable` issued during a sweep waits for it, and every emitting writer then queues behind that waiting call until the sweep commits (INFERRED from migration 031; UNMEASURED).

### Setting the retention (SQL Server)

`cleatctl change-feed set-retention 7d --db '<DSN>'` (whole days; `168h` works, `36h` is refused), or `EXEC admin.change_feed_set_retention 7`. A value of zero or below, and a database with no `dbo.change_feed_meta` row, are refused (MEASURED by `TestTheSQLServerRetentionSetterRefusesABadCall`). The next sweep uses the new value (MEASURED by `TestTheNextSQLServerSweepUsesTheNewRetention`). It takes the switch row's exclusive lock, so it waits for in-flight emitters and a running sweep (INFERRED; UNMEASURED).

**Who may call it.** The application is `cleat_app_role` and migration 001 grants `EXECUTE` on the whole `admin` schema to it, so **the application role can change the retention and reset the feed for every tenant of the database; no tenant-level refusal exists or is claimed.** A database user with no grant is refused (MEASURED by `TestTheSQLServerAdminProceduresAreReachableOnlyByTheApplicationRole`), and the same login may not write `dbo.change_feed_meta` directly.

**Which database.** `cleatctl change-feed` acts on the database the DSN's `database=` names, which on SQL Server holds every tenant (READ, `engine/mssql_store.go`). `--schema` is refused with exit 1 before any SQL, because there is no per-tenant database or schema to name (MEASURED by `TestTheChangeFeedCommandOnSQLServerRefusesSchema`). A database without `dbo.change_feed_meta` is refused as not migrated (MEASURED by `TestTheChangeFeedCommandOnSQLServerRefusesAnUnmigratedDatabase`).

### Resetting the epoch (SQL Server)

`cleatctl change-feed reset-epoch [--yes]` (or `EXEC admin.change_feed_reset_epoch`) gives the feed a new epoch and empties the three tables for **every tenant of the database**, leaving the switch and the retention as they were (MEASURED by `TestResettingTheSQLServerEpochEmptiesTheFeedAndKeepsTheSwitch` and `TestTheChangeFeedCommandOnSQLServerResetEpochWithYesEmptiesTheFeedAndKeepsTheSwitch`). Every old cursor then answers `410`. Without `--yes` it asks for a confirmation and a mismatch cancels (MEASURED by `TestTheChangeFeedCommandOnSQLServerResetEpochConfirmationMismatchCancels`). A missing meta row is refused before anything is truncated (MEASURED by `TestResettingTheSQLServerEpochRefusesAMissingMetaRowAndEmptiesNothing`). `TRUNCATE` waits for open transactions on the tables, and writers may queue behind a waiting reset (INFERRED; UNMEASURED). Positions stay monotonic across epochs, because a rowversion is database-wide (MEASURED by the same test).

**Restoring.** After a restore, run `reset-epoch`. The epoch already includes `recovery_fork_guid`, so a restore that changes the fork changes the epoch without it (READ; UNMEASURED end to end). **A restore on SQL Server is UNMEASURED**: the PostgreSQL restore test does not cover it, and what would measure it is a backup, a restore and a cursor compared across them.

## MySQL

**MySQL has all five texts of cleat#4553 merged: the producers (counter, switch, three tenant tables, row triggers), the read method, the sweeper, the retention setter and `reset-epoch`. The switch ships OFF and is not changed by this page.** With the switch off, `GET /api/workflows/changes` reaches a MySQL store and answers `409 change_feed_disabled` (MEASURED at the store by `TestADisabledMySQLFeedRefusesEveryRead`). With it on, every MySQL worker's retention loop sweeps the feed (MEASURED by `TestAMySQLWorkerWithAllRunRetentionFlagsAtZeroSweepsAnEnabledFeed`), so an enabled feed no longer grows without bound. This page says what is measured and what is not; it does not say the dialect is supported: `tiers.yaml`'s `change-feed` entry still lists MySQL as not supported, and promoting it is a maintainer's decision (READ). **Not measured on MySQL: a restore, the sweep's cost on a large feed, how writers queue behind the retention setter or `reset-epoch`, and a sweep racing a real second worker.**

Migration 018 (cleat#4553) creates `change_feed_switch`, `change_feed_counter`, `workflow_changes`, `workflow_change_heads` and `workflow_change_marks`, the `change_feed_capture` procedure and three row triggers on `workflow_instances`. (READ at `2e648da4`: `migrations/mysql/018_the_change_feed_counter_switch_and_triggers_exist_and_are_off.sql`.) With the switch off an emitting write takes the switch row's shared lock and then returns, so a run's writes are unchanged and nothing is recorded.

**What is produced, with the switch on.** One row per run whose row the transaction changes: these are row triggers and MySQL does not coalesce, so a transaction that touches several runs writes one row for each (a parent-close `TerminateWorkflow` that closes three children writes three). Its creation emits, every status change emits except one whose old and new values are both in `ready`/`running`, and every genuinely changed `query_state` emits (compared semantically, so a whitespace or key-order rewrite emits nothing). A deletion emits one tombstone carrying no status and no state. A heartbeat emits nothing, and so does a claim or release that moves a run between `ready` and `running`. **But a claim, reap or release of a run that owes a defer phase moves it between `terminating` and `running`, which is not the exempt pair, so those emit** — the exception the PostgreSQL section below records, MEASURED on MySQL by `TestTheChangeFeedDeferPhaseClaimAndReapEmitOnMySQL`. `pos` is allocated from the counter inside the writing transaction and held to commit, so positions are a contiguous run in commit order.

**The server requirement, and it is a precondition of the migration.** `CREATE TRIGGER` fails with error 1419 for any account without `SUPER` while the binary log is on, which it is by default on 8.4.11 (MEASURED 2026-12-05). The migration account must hold `SUPER`, or the server must set `log_bin_trust_function_creators = 1`. Every worker re-runs this migration on each tenant database it creates, so the requirement applies to every deployment that creates tenant databases, not only to the first one. The requirement is not new to cleat -- 003_procedures.sql already creates a trigger -- but it now gates this file.

**The DEFINER consequence.** A trigger and a stored procedure run as the account that ran the migration, not as the writer, so the application role needs no privileges on the feed tables (the reverse of PostgreSQL). Dropping that account breaks every subsequent write to `workflow_instances`; keep it.

**Apply the migration before the worker serves traffic.** The file is safe to run twice, but a re-run is not free: it drops and recreates `change_feed_capture` and the triggers, and a write in that window either fails with error 1305 (procedure absent) or succeeds while emitting nothing (trigger absent). Both are brief and both are avoidable by migrating first.

**The cost of the counter.** With the switch ON, the counter serialises every emitting transaction in the database. MEASURED 2026-12-05 on one machine and one MySQL 8.4.11 container: three configurations (`absent`, a chain built from migrations 001..017 with no feed tables; `off`, the full chain with the switch at its shipped default; `on`, the full chain after `change_feed_enable()`) **alternated three times in the same container**, 200-operation claim/heartbeat runs and 10 operations per writer otherwise. The tables give the **median of the three alternations and the min..max spread of those three runs**. This machine is shared and was loaded (load average 3.38 at the start, 12 sessions): the spread is the measurement, not an error bar to be ignored.

Throughput, operations per second:

| operation | writers | no feed tables (`absent`) | 018 applied, switch OFF | switch ON |
|---|---|---|---|---|
| `PublishQueryState` | 1 | 543.4 [522.8–674.2] | 639.8 [313.5–703.2] | 549.1 [300.5–601.1] |
| `PublishQueryState` | 16 | 3330.6 [1965.5–3655.0] | 3026.2 [2786.7–3142.1] | **663.9 [401.0–671.3]** |
| `PublishQueryState` | 64 | 1903.6 [585.5–2146.2] | 2105.2 [2091.7–2323.0] | **598.3 [521.3–718.7]** |
| `FinalizeWorkflowSegment` | 1 | 285.8 [257.4–307.2] | 235.2 [195.1–243.4] | 175.4 [175.2–258.5] |
| `FinalizeWorkflowSegment` | 16 | 813.8 [711.3–1023.4] | 905.8 [751.8–974.9] | **401.8 [301.3–460.0]** |
| `FinalizeWorkflowSegment` | 64 | 1031.4 [896.0–1266.4] | 850.7 [813.0–923.0] | **322.8 [40.8–475.2]** |
| claim | 1 | 259.4 [252.4–273.7] | 251.1 [176.6–283.0] | 267.7 [213.6–282.0] |
| heartbeat | 1 | 694.6 [672.9–795.5] | 611.6 [384.3–694.1] | 621.2 [617.3–631.1] |

Latency p50 / p99 in milliseconds, median [min–max] of the three alternations:

| operation | writers | `absent` p50 / p99 | switch OFF p50 / p99 | switch ON p50 / p99 |
|---|---|---|---|---|
| `PublishQueryState` | 1 | 1.4 [1.4–1.5] / 3.3 [1.9–5.5] | 1.5 [1.4–2.2] / 1.8 [1.7–3.5] | 1.8 [1.6–3.1] / 2.2 [2.0–4.6] |
| `PublishQueryState` | 16 | 4.4 [3.9–5.5] / 8.2 [7.7–21.6] | 4.5 [4.5–5.3] / 8.7 [7.8–9.3] | **23.9 [23.1–37.7] / 30.0 [28.9–56.4]** |
| `PublishQueryState` | 64 | 10.0 [7.2–10.5] / 209.6 [208.1–1033.1] | 9.3 [6.7–10.3] / 209.0 [207.2–215.0] | **102.8 [83.1–117.9] / 160.7 [133.0–279.3]** |
| `FinalizeWorkflowSegment` | 1 | 3.4 [3.2–3.8] / 4.2 [3.4–4.7] | 4.0 [3.9–4.2] / 5.7 [5.1–10.9] | 4.1 [3.8–5.5] / 6.4 [5.0–13.4] |
| `FinalizeWorkflowSegment` | 16 | 18.6 [15.0–21.9] / 25.6 [20.4–27.2] | 16.5 [15.8–20.0] / 24.7 [21.4–30.6] | **37.8 [34.1–38.8] / 50.3 [38.8–106.4]** |
| `FinalizeWorkflowSegment` | 64 | 24.3 [24.2–28.0] / 235.3 [229.1–435.1] | 28.3 [24.2–30.8] / 277.9 [250.2–632.3] | **149.6 [134.7–664.1] / 659.3 [144.1–10772.7]** |

Reading the throughput table against the spreads rather than the medians alone:

- **With the switch ON, the cost is real and its size varies by writer count.** At 16 and 64 writers the `on` spread is disjoint from the `off` spread in all four rows, and `on` is **22% to 44%** of `off` — not one fixed fraction, so do not read a single multiplier. It is roughly flat from 16 to 64 writers for `PublishQueryState` (664 → 598/s) and falls about a fifth for `FinalizeWorkflowSegment` (402 → 323/s): the counter is one row every emitting transaction must hold to commit, exactly as the design says.
- **At one writer the switch costs nothing measurable**: the `off` and `on` spreads overlap for both operations, which is what "no contention to lose" looks like.
- **With the switch OFF the trigger overhead is small and only partly resolvable.** Seven of the eight `absent`/`off` pairs overlap. The one that does not is `FinalizeWorkflowSegment` at 1 writer (286 → 235/s), about **18% lower with the switch off**; at 64 writers the medians are 17% apart (1031 → 851/s) but their spreads overlap, so that row does not settle it. So the shipped default is not literally free — a finalize appears to pay roughly a fifth for the switch-row lock and the disabled check — but for the other rows the effect is inside this machine's noise, and it is reported here rather than as "nothing measurable".
- **p99 at 64 writers is dominated by queueing at the offered load, not by the feed.** `PublishQueryState`@64 reads 209 ms p99 with and without the feed tables and 161 ms with the switch on: the `on` run drains the same 640 operations through a serialised counter, so its p50 is 11× worse (103 ms against 9–10 ms) while its p99 is not. Read the p50 column for the counter's cost and treat a lower p99 in the `on` column as slower draining, not as an improvement.

One machine, one container, and a shared one: this is not a production forecast.

**Liveness caveat, UNMEASURED.** An enable waits for in-flight emitting writers (that is the guarantee the shared lock gives), and whether sustained emitting load can hold it past `innodb_lock_wait_timeout` (50 s by default) has not been measured.

**The switch.** `cleatctl change-feed` has no `enable` or `disable` subcommand on any dialect (READ: `cmd/cleatctl/changefeed.go`); call `CALL change_feed_enable()` or `CALL change_feed_disable()` directly, in the TENANT's database (see below), and only against a database you are testing. Every call generates a new epoch and empties the three tenant tables with `DELETE` (never `TRUNCATE`, which would implicitly commit and release the switch lock). The counter is not reset, so positions stay monotonic across epochs.

**A dropped tenant.** A MySQL tenant is a database of its own: `DropTenantDatabase` issues `DROP DATABASE IF EXISTS`, so the feed's tables go with it. There is no per-table delete and no ordering to get wrong. (READ, `engine/mysql_store.go`.)

**Tier.** `tiers.yaml`'s `change-feed` entry says PostgreSQL is supported and MySQL is not, and this change does not edit it (READ). With every text merged the feed is built on MySQL; whether it is supported is that file's to say.

### Reading (MySQL)

**Merged for MySQL: the producers, the read (`MySQLStore.ReadChanges`), the sweeper (`MySQLStore.SweepChangeFeed`), the retention setter and `reset-epoch`. The switch ships off.** `GET /api/workflows/changes` therefore answers `409 change_feed_disabled` on MySQL until it is switched on (READ; MEASURED at the store by `TestADisabledMySQLFeedRefusesEveryRead`).

* **The position is the counter.** `next` is `change_feed_counter.pos` as committed when the read ran. There is no visibility bound. The read takes no lock on the counter and is not held back by an open writer, which is held at the counter's row lock instead (MEASURED by `TestAMySQLFeedReadIsNotBlockedByAnOpenEmitterAndOmitsItsRow`).
* **The read is pinned to `READ COMMITTED`** whatever the server's default isolation (MEASURED by `TestTheMySQLFeedReadIsPinnedAboveReadUncommitted`).
* **Read from the primary** (UNMEASURED, inferred): the counter and `@@server_uuid` come from whichever server answers.
* **`wait` is reachable** on MySQL with no code change, and its per-poll cost there is UNMEASURED.
* **The epoch probe** logs `change feed epoch probe: allowed` or `change feed epoch probe: refused (MySQL error <n>) …` once per pool. A login with the grant shape of `cleat_app` takes the allowed branch (MEASURED for the shape by `TestTheMySQLEpochProbeUnderTheApplicationRolesGrantShape`; UNMEASURED for a deployed `cleat_app`). If it is refused, a restore is not detected, and `reset-epoch` (below) would be needed after one.

### Retention and the sweeper (MySQL)

* **One value per tenant database: `change_feed_switch.retention_days`, 7 days by default, whole days** (READ: migration 018). The default is a proposal, not derived from any measurement.
* **Who sweeps.** Every MySQL worker's retention loop calls `MySQLStore.SweepChangeFeed` once at start and then every 24 hours, whatever the three run-retention flags are (READ: `retentionLoop` and `runRetentionSweepAt` in `cmd/cleat-worker/setup.go`; MEASURED with all three flags at 0 by `TestAMySQLWorkerWithAllRunRetentionFlagsAtZeroSweepsAnEnabledFeed`). **The loop has no early return when the three flags are 0** (READ), so a MySQL worker now reads `change_feed_switch` once per tick. With the feed off that read does nothing and logs nothing (MEASURED by `TestAMySQLWorkerWithTheFeedOffSweepsNothingAndLogsNothing`).
* **A worker sweeps only its own store, the default tenant's database.** There is no other-tenant sweep on MySQL: the rotation reaches other tenants through `engine.TenantLister`, which `*MySQLStore` does not implement (READ: `cmd/cleat-worker/rotating_claim.go`, `engine/tenant_list.go`), which matches MySQL being single-tenant (READ: `tiers.yaml`, `multi-tenancy-mysql`). "Other tenants depend on the worker's own sweep", below, is PostgreSQL's one switch per database and does not apply: each MySQL tenant database has its own switch, feed tables and retention.
* **The rule.** For the tenant, in one transaction: find P, the highest position among its rows older than the cutoff; delete every row at or below P, newer by time or not; set the tenant's low-water mark to P, never lowering it; delete the heads whose run no longer exists and whose `changed_at` is older than the cutoff. A cursor below the mark answers `410`. MEASURED by `TestAMySQLSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired` (a row with a later time and a lower position, and one with an earlier time and a higher position), `TestAMySQLSweepNeverLowersTheLowWaterMark`, `TestAMySQLSweepThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone` and `TestAMySQLSweepThatFindsNoPositionStillReportsTheStoredMark`.
* **No visibility bound is needed.** A writer takes its position under the counter row's lock and holds it to commit, so positions commit in position order, and the sweep reads at `READ COMMITTED`, where `MAX(pos)` sees only committed rows (INFERRED from the counter's design; MEASURED for an open writer's row by `TestAMySQLSweepNeverPassesARowOfAnOpenTransaction`, which fails under a mutant that reads at `READ UNCOMMITTED`).
* **The cutoff is the server's clock** (`NOW(6) - INTERVAL retention_days DAY`), compared in the session's time zone against `changed_at` (READ). `ChangeFeedSweep.Cutoff` reports the same instant in UTC and is not used to decide anything (MEASURED to be about 7 days before now by `TestTheMySQLSweepCutoffIsReportedInUTC`).
* **Lock order.** The sweep takes the switch row's shared lock first, as the producers do, and no counter lock, so a sweep never waits for an emitting writer's switch lock and an emitting write is not blocked while a sweep is open after its `DELETE` (MEASURED by `TestAMySQLSweepInProgressDoesNotBlockAnEmittingWriter`, which fails under a mutant that reads at `REPEATABLE READ`). `change_feed_enable`, `_disable`, `_set_retention` and `_reset_epoch` take the switch row's exclusive lock, so they wait for a running sweep (MEASURED for `disable` by `TestAMySQLSweepInProgressMakesTheSwitchWait`). **A sweep may itself wait for a writer:** MEASURED by `TestAMySQLSweepWaitsForAnOpenTransactionsRowAtTheNextPositionAndFinishesWhenItCommits`, a sweep waits while an open emitting transaction holds a row at the next position, and finishes when that transaction commits (the sweep never passes the row; the mechanism is INFERRED to be InnoDB's end-of-range locking).
* **Heads.** A head is swept when its run no longer exists (`workflow_instances` has no row) and its `changed_at` is older than the cutoff; the head of a live run is never swept (MEASURED by `TestAMySQLSweepDeletesADeadHeadOlderThanTheCutoffAndKeepsTheRest`). A run id reused while the sweep runs keeps its head (INFERRED from READ COMMITTED's re-check of the locked row; UNMEASURED).
* **Isolation.** A sweep touches only its own `tenant_id`'s rows, mark and heads (MEASURED by `TestAMySQLSweepForOneTenantTouchesNoOtherTenantsRowsMarksOrHeads`, with the other tenant's positions interleaved below P). The `tenant_id` column exists on the feed tables (READ: migration 018), though MySQL is single-tenant per database.
* **Retries.** The sweep runs again if InnoDB picks it as a deadlock victim (1213) or a lock wait times out (1205), up to 8 attempts (READ: `retryingLockConflict`; not provoked in a test, UNMEASURED).
* **Cost is UNMEASURED.** Nothing here measures a sweep over a large feed. `workflow_changes` has no index on `changed_at`, so `MAX(pos) ... WHERE changed_at < ?` scans the tenant's rows (READ: migration 018's keys); measure it before switching the feed on in a large deployment.
* **The worker's log keys** `low_water_xid`, `low_water_seq` and `bound` carry the position, `0` and `0` on MySQL (READ; cosmetic).

### Setting the retention (MySQL)

    cleatctl change-feed set-retention 7d [--schema=<database>]
    CALL change_feed_set_retention(7);

The value is whole days: `7d` or `168h`, and `36h` is refused before any SQL runs (MEASURED by `TestChangeFeedRefusesAPartialDayRetentionOnMySQLBeforeAnySQL`). Zero, a negative value and NULL are refused by the procedure with its own message (MEASURED by `TestTheMySQLRetentionSetterRefusesABadCall`; through `cleatctl` zero is refused earlier, by the duration parser). The procedure prints the value it stored, and a second identical call still succeeds (MEASURED by `TestTheMySQLRetentionSetterStoresAndReturnsTheValue`: `ROW_COUNT()` counts rows changed, not matched). It changes neither `enabled`, the epoch nor `changed_at`, and the new value takes effect at the next sweep (MEASURED by `TestTheNextMySQLSweepUsesTheNewRetention`).

**Unlike PostgreSQL's setter it takes the switch row's exclusive lock**, because it updates `change_feed_switch`. It therefore waits for every in-flight emitting writer and for a running sweep (MEASURED by `TestTheMySQLRetentionSetterWaitsForAnInFlightWriter`). Writers that arrive meanwhile queue behind it: INFERRED from InnoDB lock queueing, UNMEASURED. A setter issued during a long sweep stalls emitting writes until the sweep commits (INFERRED).

**Who may call it.** MySQL has no `GRANT` in this migration chain and routines run as their `DEFINER`, so whoever holds `EXECUTE` on the routine may call it; with the shipped grant script that is `cleat_app` (READ: `deploy/mysql/900-app-role.sh`). **PostgreSQL's "a tenant role is refused" has no MySQL counterpart, and no refusal is claimed or tested.**

**Which database.** `cleatctl change-feed` acts on the default tenant's database, `cleat_<tenant id with underscores>`, **never on the database `--db` names**: that one carries an inert copy of the feed tables, and a call there would succeed and change nothing the worker reads (MEASURED by `TestTheChangeFeedCommandOnMySQLActsOnTheTenantDatabaseNotTheBase`, which fails under a mutant that skips the `USE`; the default-tenant dispatch by `TestTheChangeFeedCommandOnMySQLDefaultsToTheDefaultTenantsDatabase`). `--schema=<database>` names another database instead, such as another tenant's `cleat_<id>` (MEASURED by `TestTheChangeFeedCommandOnMySQLWithSchemaActsOnThatDatabase`). Every output line names the database acted on. A database with no `change_feed_switch` is refused as "not migrated" before any call (MEASURED by `TestTheChangeFeedCommandOnMySQLRefusesAnUnmigratedDatabase`). READ: any MySQL `cleatctl` command creates the default tenant's database if it is absent and does not migrate it (`cmd/cleatctl/main.go`).

### Resetting the epoch (MySQL)

    cleatctl change-feed reset-epoch [--yes] [--schema=<database>]
    CALL change_feed_reset_epoch();

It takes the switch row's exclusive lock first, then in one transaction empties `workflow_changes`, `workflow_change_heads` and `workflow_change_marks` and sets a new epoch. **It does not change `enabled` or the retention** (MEASURED by `TestResettingTheMySQLEpochEmptiesTheFeedAndKeepsTheSwitch`, with the feed on and off), every old cursor then answers `410` (the same test), the counter is not reset, and the command prints the switch before and after. It waits for an in-flight writer before it touches any feed table (MEASURED by `TestResettingTheMySQLEpochWaitsForAnInFlightWriterBeforeTouchingTheFeed`, which fails under a mutant that reads the switch without a lock). A failure part way leaves the old state and no open transaction (MEASURED by `TestAMySQLResetEpochThatFailsPartWayLeavesTheOldStateAndNoOpenTransaction`). The command asks you to type `reset-epoch` to confirm unless `--yes` is given, and a mismatch cancels with exit status 0 and changes nothing (MEASURED by `TestTheChangeFeedCommandOnMySQLActsOnTheTenantDatabaseNotTheBase`).

**Restore.** After a MySQL restore, run `reset-epoch` before consumers resync, as on PostgreSQL ("Restoring", below). **Not measured: a restore on MySQL.** The restore tests described below are PostgreSQL's.

## A sharded worker

**READ (`engine/sharded_store.go`, `cmd/cleat-worker/setup.go`):** `engine.ShardedStore` implements neither `engine.ChangeFeedReader` nor `engine.ChangeFeedSweeper`. The retention loop has no feed arm and sweeps no feed rows; run retention still applies. **MEASURED** by `TestAShardedStoreHasNoChangeFeed` and `TestAShardedStoreCannotSweepTheChangeFeed`. The read route answers `501` (**MEASURED** by `TestAShardedWorkerIsRefusedWith501`).

**READ (`cmd/cleat-worker/main.go`, `shardMigrationTargets`):** every shard's database receives the migrations, including the feed tables and switch, initially off. An administrator can enable the feed in any shard's database. Its triggers then write rows there, and a sharded worker neither reads nor sweeps them (READ, `migrations/postgres/016_the_change_feed_is_written_by_triggers.sql`, `engine/sharded_store.go`).

**READ (`cmd/cleat-worker/main.go`):** after migrate-or-verify and before serving, the worker calls `reportChangeFeedOnShards`. **MEASURED** by `TestAChangeFeedSwitchedOnInAShardsDatabaseIsReportedByName`, `TestAShardedWorkerReportsNothingWhenEveryShardsFeedIsOff` and `TestTwoShardsWithTheFeedOnAreReportedInOneErrorWithAStatementEach`: the check reads every shard's `change_feed_meta.enabled`, logs one `ERROR` naming all enabled shards, and returns so startup can continue. It logs nothing when all are off. The diagnostic includes one disable statement per database, even when their schemas have the same name.

Run the statement on **each named shard's database**, using its configured schema:

```sql
SELECT admin.change_feed_disable('<schema>');
```

**READ (`migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql`):** disabling the feed empties its tables and changes its epoch. The diagnostic reports rather than refuses startup because an optional feature's switch must not stop the deployment. It describes what this worker does: a separate non-sharded worker connected to that database could still sweep it (READ, `cmd/cleat-worker/setup.go`).

**MEASURED** by `TestAShardedWorkerReportsAShardItCannotReadAndChecksTheRest`: an unreadable shard produces a `WARN` naming the shard in its `shard` field and the failure in `error`; other shards are still checked. **MEASURED** by `TestTheShardCheckReadsTheSchemaTheShardIsConfiguredWith`: reads qualify the configured schema independently of `search_path`.

**UNMEASURED (startup-only limitation):** an enable after boot is not reported until restart; measure by enabling a feed after a sharded worker starts and restarting it. A periodic check is not built here. **UNMEASURED (design section 10, INFERRED there):** one tenant's runs span shards, so a per-shard feed is partial and serving it needs a per-shard position. A multi-shard tenant integration test would measure that design premise; this change adds neither a reader nor a cursor.

## What the migration adds, on PostgreSQL

| Table | Holds |
|---|---|
| `change_feed_meta` | One row: `enabled` (off), `epoch`, `retention` (a proposal of 7 days, not measured). No tenant data. |
| `workflow_changes` | The outbox: one row per change to a run. No foreign key, so a row outlives its run. |
| `workflow_change_heads` | Per-run bookkeeping, keyed `(tenant_id, run_id)`. |
| `workflow_change_marks` | Per-tenant low-water position. |

The last three carry `tenant_id` and have row-level security forced. `workflow_payloads` gains a nullable `query_state_digest`, which the sealed-state writers on the PostgreSQL store fill; an existing row stays valid with it NULL, and a writer that omits it costs a redundant feed row, never a lost one.

## What writes the feed (with the switch on)

Four triggers, all calling `change_feed_capture()` (READ: migration 016): a run's creation, a change of its `status`, a change of its stored `query_state`, and the deletion of its `workflow_payloads` row (a tombstone carrying the definition name). One row is written per transaction that changes a run: a finalize that sets `done` and a new state writes one row, `(done, new state)` (MEASURED by `TestEveryProducerPathEmitsOneRowPerTransaction`). A claim, a heartbeat, a release, and a write of an unchanged state write nothing (MEASURED by `TestClaimsHeartbeatsAndUnchangedStatesEmitNothing`), **with one exception**: a run that owes a defer phase is in `terminating`, and its claim, reap and release are status changes the design's rule emits for, so they write a row and take the switch lock (MEASURED by `TestADeferPhaseClaimAndReapEmitUnderTheDesignsRule`).

A sealed state is a fresh ciphertext on every write, so a write of an unchanged sealed state is recognised by `query_state_digest`: a keyed hash of the plaintext, bound to the ciphertext it was written with. After a key rotation, the first write of an unchanged state for each run writes one more row (INFERRED: the digest key derives from the current key; not measured).

**What a role that writes a run needs.** The triggers run as the role that wrote the run. With the switch off that role needs `SELECT` on `change_feed_meta`; with it on, also `INSERT`, `SELECT` and `UPDATE` on `workflow_changes` and `workflow_change_heads` and `USAGE` on the sequence. Migration 014 grants these to `cleat_app`, to the default tenant role and to every tenant role created from now on (MEASURED by `TestATenantRoleNeedsTheFeedGrantsToWriteARunOnceTheTriggersExist`).

`cleatctl reseal-payloads` covers `workflow_changes.state`. A reseal rewrites `workflow_payloads.query_state` without a digest, so with the feed on it also writes one redundant row per resealed run (MEASURED by `TestResealPayloadsReachesTheChangeFeedCopy`).

## Waiters: the cap and the poll cost

A request with `wait=<ms>` holds a goroutine on the worker until there is something to answer or the bound passes; it does not hold a database connection between polls. Each poll is a **full feed read** — the epoch probe on the pool and one read transaction, about four round trips and two uses of the pool — so a parked waiter costs database work per poll. That is more than a `min_state_version` or promise wait, which polls one row with one or two short queries.

**The cap is per worker, not per tenant**, and it is a counter of its own: a feed wait cannot starve a promise wait or a `min_state_version` wait, and the reverse. It is `maxChangeFeedWaiters`, **256 — a guess as a number**, the same round figure the other two waits use. The measurement below shows what 256 costs; the cap is shipped at 256 anyway, because a smaller one is an owner decision. Past the cap the route answers `429` with `Retry-After: 1` and `detail: change_feed_waiters_exceeded`; it is not a statement about any run or tenant.

**The measured cost, 2026-12-03** (MEASURED: one machine, 10 cores, PostgreSQL 16.14, Go 1.27.4, one process, one worker store with a 15-connection pool; machine load average 12–22; a 20 s window; `InUse` is the maximum of samples every 100 ms; the harness is in the slice-4 PR for cleat#4553):

| idle waiters | `InUse` max | goroutines | PG activity | worker CPU / 20 s | unrelated read p50 / p95 / max |
|---|---|---|---|---|---|
| 1 | 1/15 | 16 | 2 | 0.68 s | 9.3 / 12.8 / 77.9 ms |
| 16 | 7/15 | 98 | 4 | 2.13 s | 8.8 / 21.7 / 30.9 ms |
| 64 | 15/15 | 364 | 15 | 6.85 s | 8.7 / 54.0 / 123.9 ms |
| 256 | 15/15 | 1326 | 15 | 12.54 s | 20.0 / 242.9 / 325.9 ms |
| 256, control (no polling) | 0/15 | 1288 | 2 | 0.36 s | 7.4 / 16.6 / 63.9 ms |

**The pool is exhausted at 64 feed waiters, and at 256 an unrelated read's p95 is 243 ms against a 16.6 ms control** (the controls at 1, 16 and 64 were 0/15 in use, 0.27–0.40 s of CPU and a p95 of 12.1–12.5 ms, so the row is the polling and not the client count). That is worse than the `min_state_version` waiters measured on cleat#4552 (15/15 in use from 16 waiters, unrelated-read maximum 83–126 ms at 256, p95 4–6 ms), and it is expected: a feed poll is a full read, a state-version poll is one row. The cap is still 256 — a smaller one is the owner's call.

The **events-per-second** measurement (one consumer re-requesting as soon as it is answered, against a writer, with a writer-only CPU baseline subtracted) read 1.43 % of one core at 1 event/s, 3.03 % at 10/s and 11.98 % at 100/s. **The share chosen is 10 % of one core** — on this 10-core machine, 1 % of the worker's whole CPU capacity — and it is crossed at about **80 events/s per consumer** by linear interpolation. Measured instead against 10 % of the whole machine (one core of the ten), the same interpolation puts the crossing near **800 events/s**, which was not probed. A qualifier: the consumer client runs in the same process as the worker, so that cost is an upper bound on the worker's serving cost. The design now records this measurement (`docs/design/change-feed.md`, §7) where it once said "Not measured": server-sent events are not built for the feed, and this measurement does not by itself call for them.

## Switching the feed

A database administrator calls, with the schema the worker runs with (`public` unless `--schema` says otherwise):

    SELECT admin.change_feed_enable('public');
    SELECT admin.change_feed_disable('public');

Each returns the new epoch. The owner of the tables, a superuser and `cleat_app` may call them; `PUBLIC` and tenant roles may not (MEASURED by `TestTheChangeFeedSwitchIsAnOperatorAction`).

**Every call, a repeated one included, generates a new epoch and empties the three feed tables**, so every consumer resyncs (MEASURED by `TestEnablingAndDisablingTheChangeFeedChangesTheEpoch`). The tables are emptied with `TRUNCATE`, which waits for any open reader of them.

Each call first takes an exclusive advisory lock, which waits for every holder of the shared side. The triggers take the shared side whenever a write could emit, so a switch never overlaps a write that read the old setting (MEASURED with an explicit lock holder by `TestEnablingTheChangeFeedWaitsForAnInFlightWriter`, and with a real write by `TestEnablingTheChangeFeedWaitsForARealWriterThatReadItOff`). A call whose `change_feed_meta` row is missing raises SQLSTATE `55000` and changes nothing (migration 015; MEASURED by `TestTheChangeFeedSwitchRefusesAMissingMetaRow`).

### Setting the retention

    cleatctl change-feed set-retention 7d [--schema=NAME]
    SELECT admin.change_feed_set_retention('<schema>', interval '7 days');

`<duration>` is a Go duration (`168h`) or whole days (`7d`); zero, a negative value and anything below one microsecond are refused before any SQL runs. The command prints the value the database stored, which is the one to trust: the function returns it. A NULL, zero or negative interval is refused with SQLSTATE `22023`, as is one so large that the sweep's `now() - retention` would overflow (MEASURED by `TestTheChangeFeedRetentionSetterRefusesABadCall`).

It takes **no** switch lock, because a retention change affects no writer, and it changes neither `enabled` nor the epoch (MEASURED by `TestTheChangeFeedRetentionSetterStoresAndReturnsTheValue`). The sweeper reads the value on every sweep, so a new value takes effect at the next sweep: a sweep already running keeps the one it read (MEASURED for the next sweep by `TestTheNextSweepUsesTheNewRetention`; that a running sweep keeps its value is READ from `SweepChangeFeed`, not measured). The value is stored as days and seconds, and a day is a calendar day, so under a time zone with daylight saving `7d` can be 167 or 169 hours (READ: PostgreSQL's interval arithmetic; not measured here). `cleat_app` and a superuser may call it; `PUBLIC` and tenant roles may not (MEASURED by `TestTheChangeFeedRetentionSetterAndResetEpochAreOperatorActions`).

### Resetting the epoch

    cleatctl change-feed reset-epoch [--yes] [--schema=NAME]
    SELECT admin.change_feed_reset_epoch('<schema>');

It takes the same exclusive lock as `enable` and `disable`, and in one transaction empties `workflow_changes`, `workflow_change_marks` and `workflow_change_heads` and sets a new epoch. **It does not change `enabled`: the feed stays on or off as it was** (MEASURED by `TestResettingTheEpochEmptiesTheFeedAndKeepsTheSwitch`), and the command prints the switch before and after. A failure after the first statement leaves the old state entirely (MEASURED by `TestAResetEpochThatFailsAfterItsFirstStatementLeavesTheOldState`), and it waits for an in-flight writer as `enable` does (MEASURED by `TestResettingTheEpochWaitsForAnInFlightWriter`). The command asks you to type `reset-epoch` to confirm unless `--yes` is given.

The heads are emptied, not only their `last_xact` cleared, because a statement that updates them would be subject to the heads table's row-level security and either raise or clear one tenant's heads (MEASURED by `TestTheMigrationSetAppliesWithoutASuperuser`, the change feed's admin functions subtest, under a mutant that used `UPDATE`). Consumers lose nothing: every cursor answers `410`, and a resync seeds every run at `change_seq` 0. The cost, UNMEASURED (measure by writing an unchanged sealed state for one run before and after a reset and counting its `workflow_changes` rows), is that each run's first write of an unchanged sealed state afterwards emits one more row, never a lost one.

## Retention

**One value per database: `change_feed_meta.retention`, 7 days by default (migration 014). That default is a proposal; it is not derived from any measurement** (design section 11, answer 9). It is set with `cleatctl change-feed set-retention` or `admin.change_feed_set_retention` (see "Setting the retention" above).

**When it runs.** In the worker's retention loop, once at start and then every 24 hours (READ: `retentionLoop`, `runRetentionSweepAt` in `cmd/cleat-worker/setup.go`). It covers the worker's own tenant and, with `--claim-across-tenants`, every other tenant the worker serves, in the same pass that applies the run-retention flags to them (when those flags are all 0, the pass exists only for the feed). **It does not depend on those flags**: a worker whose three flags (`--retention-days`, `--completed-workflow-retention-days`, `--dead-letter-retention-days`) are all 0 still runs the loop, so the loop now runs on every PostgreSQL worker, and `cleat_retention_last_run_timestamp` moves on workers where it did not, whether or not the feed is on (MEASURED by `TestTheRetentionLoopSweepsTheChangeFeedWhateverTheRunRetentionFlags`). With the feed off a tick reads `change_feed_meta`, finds it off and deletes nothing. The feed's retention is not the operator's flags: a run purged by `--completed-workflow-retention-days` writes a `deleted` row, which the feed keeps for its own window.

**The rule, and why the mark is a position and not a time.** For each tenant, in one transaction, the sweep finds P, the highest position among the tenant's rows that are older than `now() - retention` **and** below the visibility bound the read uses; deletes **every** row of the tenant at or below P, including rows that are newer by time; and sets the tenant's low-water mark to P, never lowering it. A cursor below the mark answers `410`. The mark is a position because on PostgreSQL time order and position order can disagree: a row with a later time can have a lower transaction id than a row with an earlier time. A mark at "the lowest row kept" would let a cursor sit between a deleted row and a kept one and skip the deleted row with no `410` (MEASURED by `TestASweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired`). A row written by a transaction still open is never deleted, and the mark never passes it (MEASURED by `TestASweepNeverPassesARowOfAnOpenTransaction`). The delete and the mark commit together (MEASURED by `TestASweepThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone`).

**What it costs while it runs.** The sweep's transaction holds a transaction id from its `DELETE` to its commit. While it is open, the visibility bound cannot pass that id, so every consumer on the cluster gets an empty page with an unchanged `next` (the effect of a long transaction described in the reference page). And `admin.change_feed_disable` / `_enable` wait for it (their `TRUNCATE` needs an exclusive lock), so a switch during a sweep also makes every write that emits a feed row wait (INFERRED from PostgreSQL lock semantics and migrations 015's `TRUNCATE`; not measured). Both last as long as the delete does.

**Several workers.** Every worker runs the loop, so a tenant is swept once a day by each worker that serves it. The mark never goes down, so concurrent sweeps agree (MEASURED for the clause by `TestASweepNeverLowersTheLowWaterMark`; the race between two real sweepers is INFERRED). Two deletes over overlapping rows can deadlock; the loser logs an Error and tries again at the next tick, 24 hours later (INFERRED).

**Other tenants depend on the worker's own sweep (PostgreSQL and SQL Server; MySQL has no other-tenant sweep, see [MySQL](#retention-and-the-sweeper-mysql)).** `change_feed_meta` is one row per database, so the worker's own sweep reads the switch for all of them. If the own sweep fails, the other tenants' feeds are not swept in that tick, and their run-retention arms still are; the only signal is the Error `retention: change feed sweep`, once per tick (MEASURED on PostgreSQL only, by `TestTheRetentionLoopSweepsTheChangeFeedWhateverTheRunRetentionFlags`, the subtest of a failing own feed sweep, that the other tenants' run arms still run and the feed sweep is not repeated for them; on SQL Server this is READ from `runRetentionSweepAt`, the dialect-neutral Go it shares, and no SQL Server test fails the own sweep; that the signal is that Error line, and that `cleat_retention_last_run_timestamp` moves, are READ from `runRetentionSweepAt`, not asserted by the test).

**Heads.** `workflow_change_heads` has no `deleted` column (READ: migration 014, `CREATE TABLE workflow_change_heads`): a head is swept when its run no longer exists and its `changed_at` is older than the cutoff. The head of a live run is never deleted, because that would restart its `change_seq` (MEASURED by `TestASweepDeletesATombstoneHeadOlderThanTheCutoffAndKeepsTheRest`). If a run id is reused after its head was swept, the trigger recreates the head and the new run's rows start again at `change_seq` 1 (READ: migration 016, the head's `INSERT ... ON CONFLICT DO NOTHING`). A consumer applies a `created` row whatever its `change_seq` (design section 5); one that does not drops the new run's rows silently. UNMEASURED end to end.

**Isolation.** A sweep of one tenant touches no other tenant's rows, mark or heads (MEASURED by `TestASweepForOneTenantTouchesNoOtherTenantsRowsMarksOrHeads`, on a connection that bypasses row-level security, so that only the sweep's own `tenant_id` predicate protects the other tenant).

**What it does not cover.**

* The admin retention sweep and its preview (`runRetentionSweepWindow`, `previewRetentionSweepWindow`) neither sweep the feed nor report it (READ: the `ChangeFeedSweeper` calls in `cmd/cleat-worker/setup.go` are in `runRetentionSweepAt` and its helpers, not in those two functions). The feed is swept by the worker loop only.
* A sharded worker neither reads nor sweeps the feed (READ, `engine/sharded_store.go`); see [A sharded worker](#a-sharded-worker) for its startup diagnostic.
* **No index serves the sweep's expression order**, and this slice adds no migration: MEASURED 2026-12-05, step 2 sorts `(xid::text)::xid8`; at 1,000,000 rows for one tenant it took 39.1 ms and steps 2+3+6 took 163.3 ms excluding commit ([method, command and plans](../benchmarks/change-feed-sweeper-scan.md#0b-after-cleat4796-2026-12-05-the-order-binds-to-the-numeric-position-and-the-bars-re-derived)); the historical 5,000,000-row warning still applies, so watch the first sweep after a long time on a very large tenant.

## Restoring

(PostgreSQL's account. On MySQL, run `reset-epoch` after a restore too; **not measured: a restore on MySQL**.)

**After any restore, or any failover that lost commits, run `cleatctl change-feed reset-epoch` before consumers resync, whether or not the epoch probe detected the restore.** If the probe is refused to the application role (SQLSTATE `42501`) nothing is detected at all, and this is the only remedy.

Why. The restored `workflow_change_marks` carries the old cluster's transaction ids. `after=latest` still answers `200`, but the cursor it returns sits below the restored mark, so every read from it answers `410` and a resync never advances (MEASURED by `TestAResetEpochLeavesAFreshCursorReadable`: with a mark above the cluster's bound a fresh cursor answers `410`, and after the reset it reads; under a mutant that leaves the marks, it still answers `410`). **MEASURED** by `TestADumpRestoredIntoANewClusterExpiresEveryCursorUntilTheEpochIsReset`: after a real dump and restore into a new PostgreSQL 16 cluster with a much lower xid bound, five fresh `after=latest` cursors were issued, and each read from them was refused; all three restored outbox rows were above the bound and a sweep deleted none. After reset, old cursors were refused, a fresh cursor read zero rows, all three feed tables were empty, and a new run was delivered.

**MEASURED** by `TestAResyncedConsumerOfARestoredClusterIsMovedBackByTheRestoredRows`: without a restored low-water mark, a fresh cursor read zero rows and a resync seeded the dump-time state. After advancing the target's xid bound past the restored rows, the consumer received the created row and older states in successive pages, temporarily moving the projection back before returning to the dump-time state. The result depends on the relative xid spaces; it does not establish that every restored row is above the bound or that a sweep can never reach it.

Every consumer then gets `410` and resyncs as the next section describes. Unlike `admin.change_feed_disable` followed by `admin.change_feed_enable`, `reset-epoch` keeps the switch as it was.

**MEASURED** by the two new-cluster tests above: the cluster identity changed and old-epoch cursors were refused, including one with a position valid on the target and no mark. **MEASURED** by `TestARestoreIntoASecondDatabaseOfTheSameClusterIsNotDetectedByTheProbe`: restoring into a second database kept the identity and epoch; an old cursor below the restored mark was refused, but a cursor above the mark read a restored row until reset. **UNMEASURED:** point-in-time restore on a new timeline (measure with a base backup and recovery to a target, with the probe both granted and refused). The 7-day default retention remains a proposal that is not derived from any measurement.

## Resync after a `410`

A consumer lands here when a read answers `410 change_feed_cursor_expired`: the cursor is from another epoch, is ahead of the feed's high-water mark, or is below the tenant's low-water mark (it fell behind retention, or the feed was reset). The procedure is design section 6:

1. **Take `after=latest` first** and keep its `next`, so that nothing that changes while you list is missed.
2. **List the definition's runs with state:** page `GET /api/workflows?def_name=...&include=state`.
3. **Build a fresh projection from the list, or mark-and-sweep the existing one:** mark every run of the old projection, unmark each listed run as you apply it, and delete what is still marked (those runs are gone).
4. **Seed each run with `change_seq = 0` and the `state_version` the list gave.** Replace the stored `change_seq`, not just the state: the feed's bookkeeping may have restarted lower than the value the consumer holds.
5. **Consume from the cursor of step 1.** A `created` row is applied whatever its `change_seq` (design section 5).

Taking the cursor first is what makes the list safe to read late: a change committed after the cursor is delivered again by the feed and is applied or ignored by the consumer rule. A cursor taken after the list can miss changes made during it.

## A dropped tenant

`admin.drop_tenant` deletes the tenant's rows in the three feed tables, after `workflow_instances`. Deleting the runs fires the tombstone trigger, and the tombstones it writes are deleted by the same call, so a dropped tenant leaves none (MEASURED by `TestDroppingATenantWithTheFeedOnLeavesNoFeedRows`).
