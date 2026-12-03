# The change feed (switching it on, what writes it, retention and resync)

The route that reads the feed, `GET /api/workflows/changes` (without `wait`), is described in [the reference page](../reference/change-feed.md). This page is the operator's side: the switch, what writes the feed, how long it keeps rows, and what to do after a `410`.

Migration 014 (cleat#4553) creates the change feed's tables and the functions that switch it, and migration 016 installs the triggers that write them. The switch is off by default, and while it is off the route answers `409 change_feed_disabled` (READ: `migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql`, `016_the_change_feed_is_written_by_triggers.sql`). With the switch off the triggers read it and return, so a run's writes are unchanged and nothing is recorded. The feed is built for PostgreSQL first; SQL Server and MySQL have none of this.

The design is `docs/design/change-feed.md`.

## What the migration adds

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

## Switching the feed

A database administrator calls, with the schema the worker runs with (`public` unless `--schema` says otherwise):

    SELECT admin.change_feed_enable('public');
    SELECT admin.change_feed_disable('public');

Each returns the new epoch. The owner of the tables, a superuser and `cleat_app` may call them; `PUBLIC` and tenant roles may not (MEASURED by `TestTheChangeFeedSwitchIsAnOperatorAction`).

**Every call, a repeated one included, generates a new epoch and empties the three feed tables**, so every consumer resyncs (MEASURED by `TestEnablingAndDisablingTheChangeFeedChangesTheEpoch`). The tables are emptied with `TRUNCATE`, which waits for any open reader of them.

Each call first takes an exclusive advisory lock, which waits for every holder of the shared side. The triggers take the shared side whenever a write could emit, so a switch never overlaps a write that read the old setting (MEASURED with an explicit lock holder by `TestEnablingTheChangeFeedWaitsForAnInFlightWriter`, and with a real write by `TestEnablingTheChangeFeedWaitsForARealWriterThatReadItOff`). A call whose `change_feed_meta` row is missing raises SQLSTATE `55000` and changes nothing (migration 015; MEASURED by `TestTheChangeFeedSwitchRefusesAMissingMetaRow`).

The retention setter (`admin.change_feed_set_retention`, `cleatctl change-feed set-retention`), `reset-epoch` and the restore runbook come with the next slice.

## Retention

**One value per database: `change_feed_meta.retention`, 7 days by default (migration 014). That default is a proposal; it is not derived from any measurement** (design section 11, answer 9). There is no setter yet: it comes with the next slice, together with `reset-epoch`.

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

**A restore into another cluster, until `reset-epoch` ships.** The restored `workflow_change_marks` carries the old cluster's transaction ids. `after=latest` still answers `200`, but the cursor it returns sits below the restored mark, so every read from it answers `410` and a resync never advances. The restored rows carry old-cluster ids too, which are above the new cluster's visibility bound, so the sweeper never deletes them (INFERRED from design section 4; not measured). Recover with `admin.change_feed_disable` then `admin.change_feed_enable`, which truncate `workflow_change_marks` with the other two tables (READ: migration 015, which redefines both functions).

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
