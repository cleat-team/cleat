-- cleat#4167: a run counts the consecutive segments that ended in a failed event write, so that the retry the engine schedules after
-- such a failure (cleat#4166) is bounded and backs off instead of cycling every 5 seconds for ever.
--
-- This mirrors migrations/postgres/026_a_run_counts_its_consecutive_event_write_failures.sql, with the column on dbo.workflow_instances
-- because SQL Server keeps the fence (assigned_to, generation) there. It is written by exactly two statements, both under the claim's
-- fence: NoteEventWriteFailure adds one and ClearEventWriteFailures sets it to 0 (engine/event_write_failure_counter.go). The claim reads
-- it. finalize, the reaper and the claim never write it, which is how it survives the suspend.
--
-- Additive, no backfill: 0 is what every existing run is. No row-level-security change: the existing filter and block predicates on
-- dbo.workflow_instances cover the new column like every other.
--
-- Cost on a populated table: on Enterprise and Developer editions, adding a NOT NULL column with a constant default is a
-- metadata-only change. On Standard, Web and Express it updates every row under a schema-modification lock. CI runs mssql/server 2022
-- with no MSSQL_PID, which is Developer; Standard is UNMEASURED. MEASURED 2026-12-09 on Developer Edition 16.0.4315.2 over a 200,000-row copy
-- of dbo.workflow_instances (SELECT INTO, the column dropped, then this ADD): about 6 ms, used_page_count 8683 before and after, every row reads 0.
--
-- Safe to run twice: the column is added only when COL_LENGTH says it is absent.
IF COL_LENGTH(N'dbo.workflow_instances', N'write_failure_suspends') IS NULL
    ALTER TABLE dbo.workflow_instances ADD write_failure_suspends BIGINT NOT NULL CONSTRAINT DF_workflow_instances_write_failure_suspends DEFAULT 0;
GO
