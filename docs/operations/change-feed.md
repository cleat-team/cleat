# The change feed (schema only)

**Not usable yet.** Migration 014 (cleat#4553) creates the change feed's tables and the functions that switch it. The switch is off, nothing writes to the tables, and no route reads them (READ: `migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql`). With it applied nothing changes for any run. The feed is built for PostgreSQL first; SQL Server and MySQL have none of this.

The design is `docs/design/change-feed.md`.

## What the migration adds

| Table | Holds |
|---|---|
| `change_feed_meta` | One row: `enabled` (off), `epoch`, `retention` (a proposal of 7 days, not measured). No tenant data. |
| `workflow_changes` | The outbox: one row per change to a run. No foreign key, so a row outlives its run. |
| `workflow_change_heads` | Per-run bookkeeping, keyed `(tenant_id, run_id)`. |
| `workflow_change_marks` | Per-tenant low-water position. |

The last three carry `tenant_id` and have row-level security forced. `workflow_payloads` gains a nullable `query_state_digest`, which the next slice's writers fill; an existing row stays valid with it NULL.

## Switching the feed

A database administrator calls, with the schema the worker runs with (`public` unless `--schema` says otherwise):

    SELECT admin.change_feed_enable('public');
    SELECT admin.change_feed_disable('public');

Each returns the new epoch. The owner of the tables, a superuser and `cleat_app` may call them; `PUBLIC` and tenant roles may not (MEASURED by `TestTheChangeFeedSwitchIsAnOperatorAction`).

**Every call, a repeated one included, generates a new epoch and empties the three feed tables**, so every consumer resyncs (MEASURED by `TestEnablingAndDisablingTheChangeFeedChangesTheEpoch`). The tables are emptied with `TRUNCATE`, which waits for any open reader of them.

Each call first takes an exclusive advisory lock, which waits for every holder of the shared side. In this release nothing takes the shared side; the next release's producers will, so that a switch never overlaps a write that may emit. The mechanism is MEASURED with an explicit lock holder (`TestEnablingTheChangeFeedWaitsForAnInFlightWriter`).

`reset-epoch` and the restore runbook come with later slices.

## A dropped tenant

`admin.drop_tenant` deletes the tenant's rows in the three feed tables, after `workflow_instances`, and emits nothing for a drop.
