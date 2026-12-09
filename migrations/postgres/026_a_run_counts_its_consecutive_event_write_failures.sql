-- cleat#4167: a run counts the consecutive segments that ended in a failed event write, so that the retry the engine schedules after
-- such a failure (cleat#4166) is bounded and backs off instead of cycling every 5 seconds for ever.
--
-- The column is written by exactly two statements, both under the claim's fence (assigned_to AND generation): the worker's
-- NoteEventWriteFailure adds one and ClearEventWriteFailures sets it to 0 (engine/event_write_failure_counter.go). The claim reads it
-- (ClaimWorkflows and ClaimStickyWorkflows RETURN it). finalize_workflow_status, the reaper and the claim never write it, which is how
-- it survives the suspend: the value rides on the run's own row across the release and the next claim.
--
-- Why workflow_leases and not workflow_instances: the lease row is the hot per-run row (assigned_to, generation, heartbeat_at and
-- reclaim_count live there, 001_schema.sql), and the fence a write must hold is on it. The PostgreSQL column is the only copy; the
-- migrations/mysql/023 and migrations/mssql/034 twins sit on workflow_instances because those dialects keep the fence there.
--
-- Additive, no backfill: 0 is "no failed segment in a row", which is what every existing run is.
--
-- Cost on a populated table (PostgreSQL 11 and later): a constant DEFAULT is stored in the catalog, so there is no table rewrite and no
-- per-row work. MEASURED 2026-12-09 on postgres:16.14 with 200,000 lease rows: see the PR body for the relfilenode before and after.
--
-- Safe to run twice: ADD COLUMN IF NOT EXISTS.
ALTER TABLE workflow_leases
    ADD COLUMN IF NOT EXISTS write_failure_suspends BIGINT NOT NULL DEFAULT 0;
