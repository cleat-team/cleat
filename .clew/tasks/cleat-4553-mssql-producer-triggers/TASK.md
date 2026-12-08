cleat#4553 (SQL Server, producers half two): the change-feed triggers that write the rows, mirroring the PostgreSQL triggers — migration 031; claims and heartbeats emit nothing

**Only the part under "For this task" is yours.**

**Serial hold, first line: this task adds a new `migrations/mssql/031_*.sql` (PINNED 031: migration-adding tasks are serial, ONE in flight — S3 holds MS 030 and the mssql sweeper will take 032; confirm 031 is still free at your head and stop and say so if not), the tests beside the producer behaviour, and one `changelog.d/` fragment. It must not run beside another migration-adding task, or beside any change-feed task (the SQL Server read and the sweepers come after it): if you find one open when you start, stop and say so.**

## Why this task exists

The SQL Server producers slice (cleat#4789) built the change-feed tables, the switch (off) and the epoch, and rewrote the four `OUTPUT … INTO` statements — but **no triggers write the feed rows**, because the producer rows are written explicitly into the outbox in the rewritten statements. Without them there is nothing for the read to read: `migrations/mssql/` has migrations 026-029 and not one `CREATE TRIGGER` for the feed. This task is the missing half — the SQL Server counterparts of the PostgreSQL triggers in `migrations/postgres/016_the_change_feed_is_written_by_triggers.sql`, so the SQL Server read can be tested and the feed can be enabled on that dialect.

**Read at your head, and quote what you find:** `migrations/postgres/016_…` (every trigger, the switch lock and the epoch handling); the SQL Server producer statements from cleat#4789 (`engine/mssql_events.go` or wherever the rewritten four statements live) and how they already write the outbox rows explicitly — the issue's own question is whether the explicit write and the trigger would double-write, so establish which mechanism is authoritative and say it; `docs/design/change-feed.md` §10 (the switch lock order: shared on the switch row before the write; SQL Server uses `sp_getapplock` in Shared mode) and §5 (what emits); migration 026's tables and the `workflow_change_marks` shape; the slice-1 test list in the design (§10 "Tests") — the same list this task must satisfy.

## For this task

**Deliverable: ONE PR to `develop`, created READY, `Refs #4553` on a line of its own, whose body says "Closes nothing."**

**What to build:**
1. **`migrations/mssql/031_<slug>.sql`** — the triggers (or the single trigger per table) that write the outbox row for every statement that changes a run, mirroring PostgreSQL 016: one row per transaction that changes a run, the `change_seq` taken under the run's head-row lock, the tombstone on retention delete, the tenant-drop cascade. **The switch stays off and the epoch is unchanged.** Take the shared switch lock (`sp_getapplock` Shared) after the transition test, per the design's lock order. **Never edit an applied migration.**
2. **Reconcile with #4789's explicit writes:** if the rewritten statements already insert the outbox row explicitly, say so and make the trigger the ONLY writer (or remove the explicit write) — a double write is a defect; prove it with a test that counts rows per transaction.
3. **The slice-1 test list, on SQL Server only** (each with its mutant; run with ONLY the SQL Server DSN and its 4-line `scripts/skip-ledger.d/` fragment): every producer path emits exactly one row per transaction (admin force-fail, force-complete, parent-close terminate, finalize, publish, create, retention delete; PG finalize is `(done, new state)`); **claims and heartbeats emit nothing**; an unchanged state emits none; the tenant drop leaves zero feed rows; concurrent publish/finalize/force-fail/retention delete: no deadlock, `change_seq` strictly increasing; a writer that read "off" holds its transaction while enable waits and the epoch changes (mixed configuration); cross-tenant known-positive. Each guard mutated (drop one trigger → that path's producer test red) and shown.
4. **One `changelog.d/` fragment** (`added:` or `changed:` — say which).

**Container hygiene (the rule this task must keep):** the machine is shared — run at most **two** database containers for this task at once, and remove every container you create before the final push (`docker ps -a` before/after in the PR). Three stale `cleat4318-*` containers were found by the aborted mssql-read task; they are gone now, and no task may leave a fourth behind.

**Not for this task:** the SQL Server read and route (re-dispatched as mssql-feed-read-2 after this merges), the sweeper and setter (032), the enable/disable endpoints, any other dialect, any change to the epoch semantics.

## Acceptance

- The triggers write the rows and are the only writer; the switch stays off; the epoch is untouched.
- The full slice-1 producer test list passes on SQL Server, with the mutants red for the right reasons, skips read, ledger fragment in the same commit.
- The migration runs on a fresh SQL Server database, `scripts/check-migration-versions.sh` and the migration guards pass, and the PR records the pinned number.
- `docker ps -a` shows only the containers this task created, and none after the push.

CONTRACT.md is binding and wins where this file and it disagree.
