# The change feed on the database tier

> **Database tier (the default implementation).** This page describes how the shipped database
> backends implement the [change-feed consumer contract](../reference/change-feed.md).

See the [operations guide](../operations/change-feed.md) for the switch, retention settings,
and restore runbooks.

## Who serves the feed

**Served on PostgreSQL, off until a database administrator switches it on** (cleat#4553).

On MySQL the implementation includes all of the following: the producers, the read method, the retention sweeper, the retention setter and `reset-epoch` (cleat#4553). **The switch still ships off on MySQL**, so a MySQL deployment answers `409 change_feed_disabled` until an administrator switches it on (READ: the route's type assertion on `engine.ChangeFeedReader` and `writeChangeFeedReadError`; MEASURED at the store by `TestADisabledMySQLFeedRefusesEveryRead`). `tiers.yaml` does not list MySQL for the feed (READ at its `change-feed` entry), and this page does not grant it; what is and is not measured on MySQL is on [the operations page](../operations/change-feed.md#mysql).

On SQL Server the implementation includes the producers (migrations 026 and 031), the read method, the sweeper and the retention setter and `reset-epoch` (migration 032). **The switch still ships off there**, so a SQL Server deployment answers `409 change_feed_disabled` until an administrator switches it on (READ: the same type assertion and `writeChangeFeedReadError`; MEASURED at the store by `TestADisabledSQLServerFeedRefusesEveryRead`). `tiers.yaml` lists SQL Server as not supported for the feed (READ at its `change-feed` entry, `SUPPORTED on postgres … NOT on mysql, sql server or a sharded worker`), and this page does not grant it; what is and is not measured on SQL Server is on [the operations page](../operations/change-feed.md#sql-server). See the [SQL Server rules](#sql-server-rules) for its read path.

On a store implementing the read, the switch returns `409` while off (READ). Only a sharded worker answers `501`.

## How a position is computed

**On PostgreSQL**, for a page that returns all visible rows and for `latest`, `next` is the **bound**, the lowest transaction id still open anywhere on the database server. The bound is read in the same statement as the rows. It never passes a transaction that has not committed, so a row committed late by an older transaction is delivered.

On PostgreSQL, a **long-running transaction anywhere on the server, in any database, holds the bound back**, and so holds every consumer's page back until it ends (MEASURED, with the holder in the same database and in another one, by `TestAFeedReadIsHeldBackByAnOpenTransactionThatHoldsAnXid`). A consumer sees an empty page with an unchanged `next`, not an error.

**On MySQL:** `next` is the feed's counter (`change_feed_counter.pos`) as committed when the read ran, never below `after`. There is no visibility bound. A writer takes its position under the counter row's lock and holds that lock until it commits, so every position at or below the committed counter belongs to a committed transaction. A row taken by a writer still open is above the counter the read sees (the mechanism is READ from migration 018's trigger and inferred from InnoDB row locking; the behaviour is MEASURED by `TestAMySQLFeedRowCommittedAfterALatestCursorIsDelivered` and `TestAMySQLFeedReadIsNotBlockedByAnOpenEmitterAndOmitsItsRow`). The read runs at `READ COMMITTED` whatever the server's default isolation, because under `READ UNCOMMITTED` it would see an open writer's position and could skip a row (MEASURED by `TestTheMySQLFeedReadIsPinnedAboveReadUncommitted`).

See the [SQL Server rules](#sql-server-rules) for the two-statement read.

## Ordering and visibility

On PostgreSQL, two transactions on one run can commit in the opposite order of their transaction ids, so the feed can deliver `change_seq` 5 before 4. The [consumer contract](../reference/change-feed.md#the-consumer-rule) gives the rule and inversion evidence. **On MySQL a run's changes arrive in `change_seq` order** (MEASURED by `TestOneRunsChangesArriveInCounterOrderOnMySQL`), because a writer's position is taken under the counter's lock and held until it commits, so positions are committed in position order.

**On MySQL an open transaction holds nothing back unless it has written a feed row.** One that has written a feed row holds the counter row's lock: other writers wait on it, while the read returns at once without that row (MEASURED by `TestAMySQLFeedReadIsNotBlockedByAnOpenEmitterAndOmitsItsRow`). An open transaction that has written no feed row holds back neither writers nor the read (MEASURED by the same test, subtest "an open transaction that emits nothing holds nothing back").

On PostgreSQL, a `created` row is compared by `change_seq` like any other row, and the feed can deliver it after a later change of its own run. A transaction that wrote something else first holds the lower transaction id and then changes the run once its creation has committed: the feed delivered the run's `changed` row at `change_seq` 2 (transaction id 772) before its `created` row at `change_seq` 1 (transaction id 773), and the `created` row's `changed_at` was 3.8 ms after the `changed` row's. MEASURED by `TestACreatedRowDeliveredAfterALaterChangeDoesNotMoveTheRunBack` on 2026-12-09, which builds exactly that interleaving against PostgreSQL 16 and fails a consumer that applies the `created` row without comparing it. Re-derive with `go test ./engine/ -run '^TestACreatedRowDelivered' -count=1 -v`, with a PostgreSQL DSN set. Whether an engine write path produces it: none identified (READ, not measured). The search was bounded and did not read every transaction site in the store: the ones that write and later update or delete runs chosen by a predicate, where they could meet a run created inside their own lifetime, were the retention delete batches select first and delete runs older than a cutoff, the parent-close cascade runs each step in its own transaction on the ids its first statement returned, and re-replay changes one named run. The rule does not depend on that result: any writer can do it, an operator's SQL or a library caller's multi-statement transaction included. On MySQL, where order is commit order, the inversion cannot occur (UNMEASURED, inferred from migration 018).

In the created-row-after-tombstone measurement described in the consumer contract, the tombstone's stored `run_created_at` was NULL.

## SQL Server rules

SQL Server has its tables and switch (migration 026), its trigger (migration 031), the read method (`engine/mssql_change_feed_read.go`), its sweeper (`engine/mssql_change_feed_sweep.go`) and its retention setter and `reset-epoch` (migration 032). **The switch ships off, and this page does not say the dialect is supported** (`tiers.yaml` grants that). Each line below carries its status: READ (in code or a document, not run), MEASURED (a test ran it, on a SQL Server 2022 container, the pinned CI image) or UNMEASURED.

* **The position** is the row's `rowversion`, read as `CONVERT(bigint, pos)` and carried in the cursor as `x` with `s` always `0`, exactly the MySQL shape, so the cursor's encoding did not change and a PostgreSQL cursor still decodes (MEASURED by `TestASQLServerShapedCursorRoundTripsAndAPostgreSQLCursorStillDecodes`). That the bigint preserves the rowversion's order is INFERRED from the type (stored most significant byte first); the tests below depend on it and would fail if it did not hold on this server, but no test asserts it alone.
* **The bound and the order of the two statements** (design section 4, INFERRED from SQL Server documentation). A read first runs `SELECT MIN_ACTIVE_ROWVERSION()` alone, then reads the page with `pos > cursor AND pos < bound` using that value, and `next` is `bound - 1` unless a full or budget-cut page ends earlier. A row committed late by a transaction with an older position is delivered (MEASURED by `TestASQLServerFeedRowCommittedOutOfPositionOrderIsDelivered` and `TestASQLServerLatestCursorTakenBesideAnOpenEmitterDeliversItsRow`), an open emitting transaction holds the page back (MEASURED by `TestAnOpenSQLServerEmitterHoldsThePageBack`), and the bound is read before the page (MEASURED by `TestTheSQLServerFeedReadsItsBoundBeforeItsPage`, which commits a writer between the two statements). All four run with `READ_COMMITTED_SNAPSHOT` off and on. **The width of the race window that reading both in one statement would leave open is UNMEASURED.**
* **One run's changes arrive in order**, change `n` then `n+1`; there is no PostgreSQL inversion (MEASURED by `TestOneRunsChangesArriveInPositionOrderOnSQLServer`).
* **A cursor strictly above `@@DBTS` is `410`; the cursor the feed itself issued on an idle database is not** (MEASURED by `TestAnIdleSQLServerFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired`). **A cursor strictly below the tenant's low-water mark is `410`, one at it is not** (MEASURED by `TestASQLServerCursorBelowTheLowWaterMarkIsExpiredAndAtItIsNot`; the mark there is seeded by SQL; after a real sweep the same case is MEASURED by `TestASQLServerSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired`).
* **What the read does beside an open transaction, with `READ_COMMITTED_SNAPSHOT` off** (MEASURED 2026-12-08, one run each, with the page statement's `FORCESEEK` hint, whose plan was an Index Seek on `ix_workflow_changes_poll` plus key lookups on `pk_workflow_changes`): a page read and an `after=latest` read RETURN while a transaction that has emitted a row of the same definition, of another definition of the same tenant, or of another tenant is open. Under `READ_COMMITTED_SNAPSHOT` on the read takes no shared locks (INFERRED from the setting's semantics; the RCSI-on arms of the position tests ran and returned). `docs/reference/database-backends.md` section 8.5 recommends enabling it and `docs/schema-partitioning-design.md` Decision 5 records that the production target has it on (both READ). **Two writers that both emit, with it off, wait on each other**: the second emitting `UPDATE` hung while the first transaction was open (observed once; which lock is UNMEASURED).
* **Nothing is sealed on SQL Server**, so a row's state is read as stored: no digest and no sealed round trip.
* **The epoch** is the hash of `change_feed_meta.epoch` and `recovery_fork_guid` from `sys.database_recovery_status`, read on every read. The probe has four outcomes: allowed; refused (SQL Server error 229, 262, 297 or 300: READ from the documentation, and only 229 is MEASURED, by a `DENY` in a scratch database); no row visible to the login; `recovery_fork_guid` NULL. **The last three fall back to the feed's own UUID alone, a restore is not detected, and the restore runbook must run `reset-epoch`** (`admin.change_feed_reset_epoch`, since migration 032; a restore itself is UNMEASURED). The branch is logged once per connection pool per branch (READ: `changeFeedProbeLogged`), not once per worker, because tenant pools are reaped and reopened. **MEASURED** (`TestTheSQLServerEpochProbeUnderTheApplicationRole`): on a fresh database both `sa` and a member of `cleat_app_role` are allowed (the test logs `branch="allowed"` for both). Whether a restore changes `recovery_fork_guid` is **INFERRED and UNMEASURED**: no test here backs up and restores a database. What would measure it: a backup, a restore, and a cursor compared across the two.
* **What the tests did not measure on SQL Server:** `wait` (the long-poll reads through the same method; UNMEASURED), the route against a real SQL Server worker (the route tests use a store double; READ that they are store-independent), and the pooled cost of a poll.

## The epoch and restore detection

On PostgreSQL the epoch is the feed's own identifier combined with the database server's identity (system identifier and timeline), computed on every read. A move to another server or promotion to a new timeline expires old cursors.

* The server identity is read with `pg_control_system()` and `pg_control_checkpoint()`. **MEASURED** (`TestTheEpochProbeUnderTheApplicationRole`): a login that is a member of `cleat_app` and nothing else is allowed to read both on the PostgreSQL 16 server tested. Where a managed service refuses them (SQLSTATE `42501`), the epoch is the feed's own identifier alone, and **a restore is not detected**. The refused branch is exercised in the same test by revoking the privilege in a scratch database, and the two branches compute different epochs.
* Each worker logs `change feed epoch probe: allowed` or `change feed epoch probe: refused (42501) …` at Info when its probe changes (once for a pool in steady state). **Every worker serving one database must read the probe under the same privilege.** Two workers on one database, one allowed and one refused, compute two different epochs, and a consumer behind a load balancer gets `410` whenever consecutive polls land on different kinds of worker, for as long as the mix lasts (INFERRED from the two epochs differing, which is measured; the loop itself is not measured).
* The timeline comes from the last checkpoint, so it can lag a promotion until the next checkpoint, and a second `410` may follow it (INFERRED; not measured).

**On MySQL:**

* The epoch is the hash of `change_feed_switch.epoch` and `@@server_uuid`, read on every read.
* A login with the grant shape of `cleat_app` (`deploy/mysql/900-app-role.sh`: per-object grants, no global privilege) reads `@@server_uuid` (MEASURED by `TestTheMySQLEpochProbeUnderTheApplicationRolesGrantShape`, MySQL 8.4.13). The deployed `cleat_app` is UNMEASURED.
* If the probe is refused (MySQL error 1142 or 1227), the epoch is the feed's own UUID alone, a restore is not detected, and the worker logs `change feed epoch probe: refused (MySQL error <n>) …` once per pool (MEASURED by the same test, with both codes produced by substituted statements). Which code a real refusal of `@@server_uuid` returns is UNMEASURED: the server tested refuses it to no login.
* A failover to a server with another `server_uuid` answers every cursor `410` (UNMEASURED, inferred). A restore onto the same server is not detected (UNMEASURED, inferred).
* **Read the feed from the primary.** `@@server_uuid` and the counter come from whichever server answers the statement. A read/write-splitting proxy or a replica-routed pool changes the epoch between polls, so a consumer loops on `410`. A lagging replica returns a counter below a cursor the primary issued, which is also `410` (UNMEASURED, inferred from the code).
* `reset-epoch` exists on MySQL (`cleatctl change-feed reset-epoch`, migration 021). After a restore, run it: a MySQL restore is **not measured** (the restore tests are PostgreSQL's).

**PostgreSQL restore and resync.** When the probe detects a restore, the new epoch alone leaves resync unsafe. This release does not empty the feed's tables when it detects a changed epoch (that is a later slice), so rows restored from the old server can become visible later and move a freshly resynced projection back to an old state, with no second `410` (INFERRED from the design, sections 4 and 5; not measured). The restored low-water mark is a second reason: `after=latest` still answers `200`, but the cursor it returns sits below the restored mark, so every read from it answers `410` and a resync never advances; and the sweeper never deletes the restored rows, which carry old-cluster transaction ids above the new cluster's visibility bound (INFERRED from design section 4; not measured). **After any restore, whether or not the probe detected it, an operator runs `cleatctl change-feed reset-epoch` (or `SELECT admin.change_feed_reset_epoch('<schema>')`) before consumers resync.**

It empties the three feed tables and sets a new epoch (READ: migration 017). Unlike `admin.change_feed_disable` then `admin.change_feed_enable`, it keeps the switch as it was. It is also the remedy when the probe is refused and nothing is detected.

For the SQL Server probe and its fallback, see the [SQL Server rules](#sql-server-rules).

## State storage and sealing

On PostgreSQL the published state is **opened** (decrypted) the way `/query` opens it: a sealed deployment returns the plaintext to an authorised key, and the feed's copy is byte-for-byte what `/query` returns for the same run (MEASURED by `TestASealedChangeFeedRowIsByteEqualToTheQueryRead` and, at the store, `TestASealedFeedRowOpensToWhatTheQueryReadReturns`). If the sealing key is gone, the run's projection is stale until an operator restores the key and the consumer re-reads it with `/query`.

Nothing the route writes to a log contains a state, a cursor or a key (MEASURED for the sentinel and the cursors by `TestASealedChangeFeedRowIsByteEqualToTheQueryRead`).

**On MySQL nothing is sealed.** The state is stored as the run's JSON and decoded the way MySQL's `/query` decodes it, with no decrypt step (READ: `ListQueryState` and `ReadChanges` both call `decodeQueryState`, `engine/mysql_store.go`, `engine/mysql_change_feed_read.go`). On MySQL a stored value that is not a JSON object is delivered marked the same way (MEASURED by `TestAMySQLFeedRowThatWillNotOpenIsDeliveredMarked`). The page cutoff is MEASURED by `TestAMySQLFeedPageIsCutAtTheStateBudget`.

See the [SQL Server rules](#sql-server-rules) for its state reads.

## Definition removal and resync

Purging a definition's last version is refused while any run of it exists (READ: `PurgeWorkflowDef`, `engine/store_deployment.go`, and the tombstone trigger, migration 016).

On PostgreSQL, migrations 015 and 016 truncate `workflow_change_heads`. That bookkeeping explains why a run's sequence can restart lower after an epoch reset (INFERRED, unmeasured).

## Cursor rejection on MySQL and SQL Server

On MySQL and on SQL Server a cursor with a nonzero second component is also `410` (SQL Server: READ, the `Seq != 0` test in `engine/mssql_change_feed_read.go`; not separately measured), and the [three expiry cases in the consumer contract](../reference/change-feed.md#errors) are MEASURED at the store by `TestAMySQLFeedCursorFromAnotherEpochIsExpired`, `TestAnIdleMySQLFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired` and `TestAMySQLCursorBelowTheLowWaterMarkIsExpiredAndAtItIsNot` (the mark there is seeded by SQL), and, after a real MySQL sweep, by `TestAMySQLSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired`. A MySQL `reset-epoch` makes every old cursor `410` (the epoch case, MEASURED by `TestResettingTheMySQLEpochEmptiesTheFeedAndKeepsTheSwitch`). On SQL Server the below-the-mark case is MEASURED after a real sweep by `TestASQLServerSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired`, and a SQL Server `reset-epoch` makes every old cursor `410` (the epoch case, MEASURED by `TestResettingTheSQLServerEpochEmptiesTheFeedAndKeepsTheSwitch`).

## Why a reused run id starts over

A run id the engine creates is generated, and every caller in `cmd/` and `engine/` passes none, so a reused id comes from a library caller of `StartNewRun` or `StartChildWorkflowAtomic` that supplies one (READ). Such a run restarts at `change_seq` 1 once the sweeper has removed its tombstone's head, which it does only after the retention (READ).

## Tenant isolation and waiters

On PostgreSQL the read names the tenant in its own statement, and row-level security refuses on its own as well (MEASURED by `TestATenantReadsOnlyItsOwnFeed`, which runs once on a pool that bypasses row-level security and once on a pool that does not, with tenant A's rows visible to A so the refusal is not a broken fixture). **On MySQL there is no row-level security.** The read's `tenant_id = ?` predicate is the only in-statement layer, and a MySQL tenant is also a database of its own (READ: `openTenantStore`, `cmd/cleat-worker/server.go`). MEASURED by `TestAMySQLTenantReadsOnlyItsOwnFeed`, with tenant A reading its own rows from the same cursor as the known-positive.

See the [operations guide](../operations/change-feed.md#waiters-the-cap-and-the-poll-cost) for the measured waiter cost. The MySQL poll is a different statement, and its cost is UNMEASURED.
