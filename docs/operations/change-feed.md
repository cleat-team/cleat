# The change feed (switching it on, what writes it, retention and resync)

The route that reads the feed, `GET /api/workflows/changes`, is described in [the reference page](../reference/change-feed.md). This page is the operator's side: the switch, what writes the feed, how long it keeps rows, the cost of waiters, and what to do after a `410`.

Migration 014 (cleat#4553) creates the change feed's tables and the functions that switch it, and migration 016 installs the triggers that write them. The switch is off by default, and while it is off the route answers `409 change_feed_disabled` (READ: `migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql`, `016_the_change_feed_is_written_by_triggers.sql`). With the switch off the triggers read it and return, so a run's writes are unchanged and nothing is recorded. The feed is built for PostgreSQL first; SQL Server has its tables and switch but is off and unread (see [SQL Server](#sql-server) below), and MySQL has its counter, switch, tables and row triggers but is off and unread too (see [MySQL](#mysql) below).

The design is `docs/design/change-feed.md`.

## SQL Server

**SQL Server has the feed's three tenant tables and its per-database switch, and the feed is OFF. Nothing writes it, nothing reads it and nothing sweeps it on this dialect, so DO NOT SWITCH IT ON OUTSIDE A TEST.** An enabled feed that nothing sweeps grows without bound: `workflow_changes` keeps every row forever and no retention setter exists here. The statement triggers, the read method, `GET /api/workflows/changes`, the retention setter and the sweeper are all PostgreSQL-only today; the route answers `501` for a SQL Server store, exactly as before.

Migration 026 (cleat#4553) creates the tables and the switch; it installs no `CREATE TRIGGER`, so **nothing is produced yet**. When the trigger slice lands, a run's creation, a change of its `status` and a deletion will write one row per run per transaction, with `pos` a `rowversion`, and a claim or heartbeat will write nothing. (READ at `4a5d937b`: `migrations/mssql/026_the_change_feed_tables_exist_and_are_off.sql`.)

**The switch.** `admin.change_feed_enable` and `admin.change_feed_disable` take the row's X lock (waiting for any in-flight writer that read it), flip `enabled`, generate a new epoch and `TRUNCATE` the three tables. There is no operator CLI for it yet; call the procedure directly, and only against a database you are testing. With the feed off a writer is unaffected, because no trigger reads the switch until the trigger slice lands.

**Every writer must carry a tenant `SESSION_CONTEXT`.** Once a trigger exists it runs in the caller's security context with the caller's `SESSION_CONTEXT`, and the feed tables carry a `TenantFilter_*` security policy that blocks an INSERT whose `tenant_id` does not match it (SQL Server error 33504). That applies to `sa` too: a connection with no tenant set is refused, not silently filtered. This is the same requirement `workflow_instances` already has.

**A dropped tenant.** `admin.drop_tenant` deletes the tenant's three feed tables after its `workflow_instances` rows, so the tombstones the drop's own delete will emit are removed too.

## MySQL

**MySQL has the feed's counter, switch, three tenant tables and row triggers, and the feed is OFF. Nothing reads it and nothing sweeps it on this dialect, so DO NOT SWITCH IT ON OUTSIDE A TEST: an enabled feed that nothing sweeps grows without bound**, because `workflow_changes` keeps every row forever and no retention setter exists on MySQL. The read method, `GET /api/workflows/changes` and the sweeper are PostgreSQL-only today; the route answers `501` for a MySQL store, exactly as before.

Migration 018 (cleat#4553) creates `change_feed_switch`, `change_feed_counter`, `workflow_changes`, `workflow_change_heads` and `workflow_change_marks`, the `change_feed_capture` procedure and three row triggers on `workflow_instances`. (READ at `2e648da4`: `migrations/mysql/018_the_change_feed_counter_switch_and_triggers_exist_and_are_off.sql`.) With the switch off an emitting write takes the switch row's shared lock and then returns, so a run's writes are unchanged and nothing is recorded.

**What is produced, with the switch on.** One row per transaction that changes a run: its creation, every status change except a `ready` <-> `running` claim or release, and every genuinely changed `query_state` (compared semantically, so a whitespace or key-order rewrite emits nothing). A deletion emits one tombstone carrying no status and no state. A claim, a release and a heartbeat emit nothing. `pos` is allocated from the counter inside the writing transaction and held to commit, so positions are a contiguous run in commit order.

**The server requirement, and it is a precondition of the migration.** `CREATE TRIGGER` fails with error 1419 for any account without `SUPER` while the binary log is on, which it is by default on 8.4.11 (MEASURED 2026-12-05). The migration account must hold `SUPER`, or the server must set `log_bin_trust_function_creators = 1`. Every worker re-runs this migration on each tenant database it creates, so the requirement applies to every deployment that creates tenant databases, not only to the first one. The requirement is not new to cleat -- 003_procedures.sql already creates a trigger -- but it now gates this file.

**The DEFINER consequence.** A trigger and a stored procedure run as the account that ran the migration, not as the writer, so the application role needs no privileges on the feed tables (the reverse of PostgreSQL). Dropping that account breaks every subsequent write to `workflow_instances`; keep it.

**Apply the migration before the worker serves traffic.** The file is safe to run twice, but a re-run is not free: it drops and recreates `change_feed_capture` and the triggers, and a write in that window either fails with error 1305 (procedure absent) or succeeds while emitting nothing (trigger absent). Both are brief and both are avoidable by migrating first.

**The cost of the counter.** With the switch ON, the counter serialises every emitting transaction in the database. MEASURED 2026-12-05 on one machine and one MySQL 8.4.11 container, median of three alternations, 200-operation claim/heartbeat runs and 20 operations per writer otherwise:

| operation | writers | no feed tables (`absent`) | 018 applied, switch OFF | switch ON |
|---|---|---|---|---|
| `PublishQueryState` | 1 | 721/s (p50 1.3 ms) | 672/s (p50 1.4 ms) | 619/s (p50 1.5 ms) |
| `PublishQueryState` | 16 | 3419/s (p50 4.1 ms) | 3237/s (p50 4.4 ms) | **557/s (p50 23.7 ms)** |
| `PublishQueryState` | 64 | 1364/s (p50 7.3 ms) | 2203/s (p50 7.6 ms) | **657/s (p50 91 ms)** |
| `FinalizeWorkflowSegment` | 16 | 1026/s | 977/s | **452/s** |
| `FinalizeWorkflowSegment` | 64 | 1129/s | 1092/s | **451/s** |
| claim | 1 | 267/s | 272/s | 270/s |
| heartbeat | 1 | 797/s | 603/s | 766/s |

Two readings of that table. **With the switch off the triggers cost nothing measurable** -- the `absent` and `off` columns agree within the run-to-run spread, which is what the shipped default is. **With the switch on, throughput at 16 and 64 writers falls to roughly one fifth and stays flat as writers are added**, which is the counter doing exactly what the design says: every emitting transaction serialises on one row. Latency at 1 writer is unaffected (about 1.5 ms p50) because there is no contention to lose. One machine, one container: it is not a production forecast.

**Liveness caveat, UNMEASURED.** An enable waits for in-flight emitting writers (that is the guarantee the shared lock gives), and whether sustained emitting load can hold it past `innodb_lock_wait_timeout` (50 s by default) has not been measured.

**The switch.** There is no `cleatctl` command for MySQL yet; call `CALL change_feed_enable()` or `CALL change_feed_disable()` directly, and only against a database you are testing. Every call generates a new epoch and empties the three tenant tables with `DELETE` (never `TRUNCATE`, which would implicitly commit and release the switch lock). The counter is not reset, so positions stay monotonic across epochs.

**A dropped tenant.** A MySQL tenant is a database of its own: `DropTenantDatabase` issues `DROP DATABASE IF EXISTS`, so the feed's tables go with it. There is no per-table delete and no ordering to get wrong. (READ, `engine/mysql_store.go`.)

**Tier.** MySQL's feed is **tier 2**: the producers exist and are measured, and the read route, the sweeper and the retention setter do not. `tiers.yaml`'s `change-feed` entry says PostgreSQL is supported and MySQL is not, which stays substantively true while the route answers `501`.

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

The **events-per-second** measurement (one consumer re-requesting as soon as it is answered, against a writer, with a writer-only CPU baseline subtracted) read 1.43 % of one core at 1 event/s, 3.03 % at 10/s and 11.98 % at 100/s. **The share chosen is 10 % of one core** — on this 10-core machine, 1 % of the worker's whole CPU capacity — and it is crossed at about **80 events/s per consumer** by linear interpolation. Measured instead against 10 % of the whole machine (one core of the ten), the same interpolation puts the crossing near **800 events/s**, which was not probed. A qualifier: the consumer client runs in the same process as the worker, so that cost is an upper bound on the worker's serving cost. This is the number the design left as "Not measured"; whether it is enough to build server-sent events is a later decision, not a claim of this release.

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

**Other tenants depend on the worker's own sweep.** `change_feed_meta` is one row per database, so the worker's own sweep reads the switch for all of them. If the own sweep fails, the other tenants' feeds are not swept in that tick, and their run-retention arms still are; the only signal is the Error `retention: change feed sweep`, once per tick (MEASURED by `TestTheRetentionLoopSweepsTheChangeFeedWhateverTheRunRetentionFlags`, the subtest of a failing own feed sweep, that the other tenants' run arms still run and the feed sweep is not repeated for them; that the signal is that Error line, and that `cleat_retention_last_run_timestamp` moves, are READ from `runRetentionSweepAt`, not asserted by the test).

**Heads.** `workflow_change_heads` has no `deleted` column (READ: migration 014, `CREATE TABLE workflow_change_heads`): a head is swept when its run no longer exists and its `changed_at` is older than the cutoff. The head of a live run is never deleted, because that would restart its `change_seq` (MEASURED by `TestASweepDeletesATombstoneHeadOlderThanTheCutoffAndKeepsTheRest`). If a run id is reused after its head was swept, the trigger recreates the head and the new run's rows start again at `change_seq` 1 (READ: migration 016, the head's `INSERT ... ON CONFLICT DO NOTHING`). A consumer applies a `created` row whatever its `change_seq` (design section 5); one that does not drops the new run's rows silently. UNMEASURED end to end.

**Isolation.** A sweep of one tenant touches no other tenant's rows, mark or heads (MEASURED by `TestASweepForOneTenantTouchesNoOtherTenantsRowsMarksOrHeads`, on a connection that bypasses row-level security, so that only the sweep's own `tenant_id` predicate protects the other tenant).

**What it does not cover.**

* The admin retention sweep and its preview (`runRetentionSweepWindow`, `previewRetentionSweepWindow`) neither sweep the feed nor report it (READ: the `ChangeFeedSweeper` calls in `cmd/cleat-worker/setup.go` are in `runRetentionSweepAt` and its helpers, not in those two functions). The feed is swept by the worker loop only.
* A sharded worker does not sweep: its store has no sweeper (the sharded-worker refusal is a later slice).
* **No index serves the sweep's `changed_at` scan**, and this slice adds no migration. Its cost on a large feed is UNMEASURED; the first sweep after a long time on a busy tenant is the one to watch.

## Restoring

**After any restore, or any failover that lost commits, run `cleatctl change-feed reset-epoch` before consumers resync, whether or not the epoch probe detected the restore.** If the probe is refused to the application role (SQLSTATE `42501`) nothing is detected at all, and this is the only remedy.

Why. The restored `workflow_change_marks` carries the old cluster's transaction ids. `after=latest` still answers `200`, but the cursor it returns sits below the restored mark, so every read from it answers `410` and a resync never advances (MEASURED by `TestAResetEpochLeavesAFreshCursorReadable`: with a mark above the cluster's bound a fresh cursor answers `410`, and after the reset it reads; under a mutant that leaves the marks, it still answers `410`). The restored rows carry old-cluster ids too, which are above the new cluster's visibility bound, so the sweeper never deletes them, and they can become visible later and move a resynced projection back to an old state (both UNMEASURED: the restore test of slice 3c would measure them).

Every consumer then gets `410` and resyncs as the next section describes. Unlike `admin.change_feed_disable` followed by `admin.change_feed_enable`, `reset-epoch` keeps the switch as it was.

**The restore test the design left UNMEASURED (backup, write, restore into a second cluster, write, an old cursor gets `410`) is still unmeasured.** It is slice 3c, and needs a second cluster or a point-in-time restore: a restore into a second database of the same cluster keeps the cluster's identity. The 7-day default retention remains a proposal that is not derived from any measurement.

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
