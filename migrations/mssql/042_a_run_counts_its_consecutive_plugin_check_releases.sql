-- cleat#4857: a run counts the consecutive times a worker released it because the worker lacks a plugin the run's binary names (the
-- plugin_check pre-flight), so that a run no worker in the pool can serve ends in a named failure instead of cycling for ever.
--
-- This mirrors migrations/postgres/027_a_run_counts_its_consecutive_plugin_check_releases.sql, with the column on dbo.workflow_instances
-- because SQL Server keeps the fence (assigned_to, generation) there. It is written by exactly two statements, both under the claim's
-- fence: ReleaseForPluginCheck releases the run and adds one in the same UPDATE, and ClearPluginCheckReleases sets it to 0
-- (engine/plugin_check_release_counter.go). The claim reads it. ReleaseWorkflow, the reapers and the claim never write it, which is how
-- it survives the release.
--
-- The change feed is unaffected: its trigger returns at once unless status or query_state was updated (031).
--
-- Additive, no backfill: 0 is what every existing run is. No row-level-security change: the existing filter and block predicates on
-- dbo.workflow_instances cover the new column like every other.
--
-- Cost on a populated table: on Enterprise and Developer editions, adding a NOT NULL column with a constant default is a
-- metadata-only change. On Standard, Web and Express it updates every row under a schema-modification lock. CI runs mssql/server 2022
-- with no MSSQL_PID, which is Developer.
--
-- Safe to run twice: the column is added only when COL_LENGTH says it is absent.
IF COL_LENGTH(N'dbo.workflow_instances', N'plugin_check_releases') IS NULL
    ALTER TABLE dbo.workflow_instances ADD plugin_check_releases BIGINT NOT NULL CONSTRAINT DF_workflow_instances_plugin_check_releases DEFAULT 0;
GO
