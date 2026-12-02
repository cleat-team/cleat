# The change feed (switching it on, and what writes it)

The route that reads the feed, `GET /api/workflows/changes` (without `wait`), is described in [the reference page](../reference/change-feed.md). This page is the operator's side: the switch, and what writes the feed.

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

`reset-epoch` and the restore runbook come with later slices.

## A dropped tenant

`admin.drop_tenant` deletes the tenant's rows in the three feed tables, after `workflow_instances`. Deleting the runs fires the tombstone trigger, and the tombstones it writes are deleted by the same call, so a dropped tenant leaves none (MEASURED by `TestDroppingATenantWithTheFeedOnLeavesNoFeedRows`).
