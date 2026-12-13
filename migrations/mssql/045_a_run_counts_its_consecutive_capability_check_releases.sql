-- cleat#4946 slice 3c: a run counts the consecutive times a worker released it because the worker does not serve a capability the run's
-- binary requires (the capability_check pre-flight), so that a run no worker in the pool can serve ends in a named failure instead of
-- cycling for ever. This is the claim-time backstop behind the deploy admission check (design docs/design/tier-capabilities.md §9.9).
--
-- This mirrors migrations/postgres/030_a_run_counts_its_consecutive_capability_check_releases.sql, with the column on
-- dbo.workflow_instances because SQL Server keeps the fence (assigned_to, generation) there. It is written by exactly two statements,
-- both under the claim's fence: ReleaseForCapabilityCheck releases the run and adds one in the same UPDATE, and
-- ClearCapabilityCheckReleases sets it to 0 (engine/capability_check_release_counter.go). The claim reads it. ReleaseWorkflow, the
-- reapers and the claim never write it, which is how it survives the release.
--
-- It is a column of its own rather than the shared plugin_check_releases counter: the two bounds are independent, and a claim that
-- passes the capability check must not reset the plugin bound (or the reverse). The projections append this one LAST everywhere.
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
IF COL_LENGTH(N'dbo.workflow_instances', N'capability_check_releases') IS NULL
    ALTER TABLE dbo.workflow_instances ADD capability_check_releases BIGINT NOT NULL CONSTRAINT DF_workflow_instances_capability_check_releases DEFAULT 0;
GO
