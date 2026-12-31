-- cleat#3848: a workflow's start input and a schedule's input may be a JSON scalar, as they already may be on
-- PostgreSQL and MySQL. This is the input-side twin of 019_a_json_scalar_result_is_stored.sql (cleat#3816).
--
-- 001_schema.sql gave workflow_instances.input and workflow_schedules.input `CHECK (isjson([input])=(1))`.
-- ISJSON with one argument is 0 for a bare scalar. Measured 2026-12-31 on SQL Server 2022 16.0.4335.5:
-- isjson('"Alice"') = 0, isjson('"Alice"', VALUE) = 1, and the same split for 5, true and null. So StartNewRun
-- and CreateSchedule failed with "conflicted with the CHECK constraint" for a string, a number, a boolean and
-- `null`: only an object or an array could be stored as an input.
--
-- The remedy is the one 019 applies to the result columns and 001 already applies to the PAYLOAD columns, where
-- it reads `isjson([payload],VALUE)=(1)`. The two-argument form needs SQL Server 2022, which is the supported
-- minimum (tiers.yaml dialect_versions.mssql).
--
-- WHAT STAYS REFUSED: VALUE accepts any JSON value and nothing else. Measured on the same server, an empty
-- string, bare `Alice` and `{` are 0 under VALUE, as they were under the one-argument form.
--
-- NULL IS UNCHANGED, AND THE PREDICATE CARRIES NO `IS NULL OR`. Both columns are `input nvarchar(max) NOT NULL`
-- with DEFAULT ('{}') (001_schema.sql), so SQL NULL is refused by nullability before a CHECK is consulted;
-- 019 needed that clause only because the result columns are nullable. The JSON text `null` is a different
-- value: it is the scalar this migration makes storable.
--
-- WHY WITH NOCHECK. Adding a constraint WITH CHECK scans the table, and workflow_instances is the table that
-- grows without bound. The scan proves nothing here: each new predicate is strictly weaker than the one it
-- replaces (every value isjson(x) accepts, isjson(x, VALUE) accepts), so no existing row can fail it. The
-- constraint is enforced on every row written from now on; what WITH NOCHECK gives up is only the optimiser's
-- "trusted" flag, which nothing here depends on. 019 made the same trade for the result columns.
--
-- THE FILE RUNS IN ONE TRANSACTION (migration/runner.go applyMigration), so a failure between a drop and its
-- re-add leaves the old constraint in place.
--
-- THE NUMBER IS 054, WHICH IS NOT THE NEXT FREE ONE. 052 and 053 are named by bare `migration NNN` citations
-- of migrations that once existed on another dialect, and scripts/check-postgres-migration-citations.py
-- resolves a citation across every dialect, so a file with either number makes those citations resolve to it.
-- 054 is the first number above 051 that nothing names. scripts/check-migration-versions.sh rejects
-- duplicates, not holes.
IF EXISTS (SELECT 1 FROM sys.check_constraints WHERE name = N'ck_workflow_instances_input' AND parent_object_id = OBJECT_ID(N'dbo.workflow_instances'))
    ALTER TABLE dbo.workflow_instances DROP CONSTRAINT ck_workflow_instances_input;
GO
ALTER TABLE dbo.workflow_instances WITH NOCHECK ADD CONSTRAINT ck_workflow_instances_input CHECK (isjson([input],VALUE)=(1));
GO
IF EXISTS (SELECT 1 FROM sys.check_constraints WHERE name = N'ck_workflow_schedules_input' AND parent_object_id = OBJECT_ID(N'dbo.workflow_schedules'))
    ALTER TABLE dbo.workflow_schedules DROP CONSTRAINT ck_workflow_schedules_input;
GO
ALTER TABLE dbo.workflow_schedules WITH NOCHECK ADD CONSTRAINT ck_workflow_schedules_input CHECK (isjson([input],VALUE)=(1));
GO
