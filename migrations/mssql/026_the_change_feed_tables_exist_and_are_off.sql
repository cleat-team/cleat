-- cleat#4553 (SQL Server, producers), part A: the change feed's tables exist, and the feed is off.
-- This mirrors migrations/postgres/014 and 015. The design is docs/design/change-feed.md.
--
-- NOTHING PRODUCES A ROW YET. The statement triggers on dbo.workflow_instances are the next
-- migration (027); with only this file applied every run behaves exactly as before.
--
-- Tables (all in dbo, which is what cmd/cleatctl's dialect mapping expects for a bare core name):
--   change_feed_meta        the one-row switch (enabled off), the epoch and the retention. No
--                           tenant data, so it carries no security policy (design section 8).
--   workflow_changes        the outbox. No foreign key: a feed row outlives its run (section 5).
--   workflow_change_heads   per-run bookkeeping, primary key (tenant_id, run_id).
--   workflow_change_marks   per-tenant low-water position.
-- The last three carry tenant_id and a TenantFilter_* policy (FILTER plus the three BLOCKs),
-- the same shape dbo.workflow_instances gets from migrations/mssql/003_procedures.sql.
--
-- workflow_changes.def_name CARRIES 011's BINARY COLLATION (Latin1_General_100_BIN2), as every
-- stored definition name on this dialect does. The read path filters the feed by def_name, so a
-- case-insensitive column would answer another spelling's changes, and
-- TestEveryStringColumnNamedForAWorkflowDefinitionIsExactAfter011 asks the catalog for exactly
-- this: a name-like column a later migration added and left case-insensitive fails there.
--
-- POSITION IS pos rowversion, AND THERE IS NO xid OR seq. SQL Server's position is the row's
-- rowversion, which the engine assigns; a reader (a later task) takes rows with
-- pos > @cursor AND pos < MIN_ACTIVE_ROWVERSION(). No writer here reads it, so this file only
-- has to make the column exist and be unique per row, which a rowversion is.
--
-- THERE IS NO DIGEST AND NO last_state_hmac COLUMN, and that is deliberate rather than unbuilt.
-- Nothing is sealed on SQL Server: (*MSSQLStore).WithEncryption(true) panics
-- (engine/mssql_store.go), so there is no sealed state for a digest to cover. The design's
-- digest exists to let a reader prove it saw the sealed bytes PostgreSQL wrote; on this dialect
-- the state column holds plain JSON and a reader reads it directly. (READ at 7a60a886.)
--
-- workflow_change_marks.low_water_pos IS A bigint, NOT A rowversion, BECAUSE A SWEEPER NOBODY
-- HAS WRITTEN YET NEEDS A VALUE IT CAN COMPARE. PostgreSQL's twin is two columns
-- (low_water_xid xid8, low_water_seq bigint); SQL Server's position is a rowversion, which is a
-- big-endian binary(8) and does not compare as a number directly. The sweeper is bound to the
-- bigint CONVERT(bigint, pos) produces, which preserves the rowversion's order because the
-- value is stored most-significant-byte first (READ from the rowversion type's semantics, not
-- measured here). 0 is the "never swept" sentinel, lower than any rowversion a row can hold
-- (a rowversion is at least 1, UNMEASURED here; the sweeper task can confirm it with one
-- SELECT CONVERT(bigint, pos) FROM dbo.workflow_changes). The sweeper may add columns later.
--
-- THE SWITCH. admin.change_feed_enable and admin.change_feed_disable each take one transaction,
-- UPDATE dbo.change_feed_meta (which takes its X lock, so an enable waits for every in-flight
-- writer whose trigger read the row with HOLDLOCK -- the read the next migration adds), flip
-- enabled, generate a new epoch, and TRUNCATE the three feed tables. TRUNCATE rather than DELETE
-- because a DELETE under row-level security clears only the caller's tenant. TRUNCATE needs ALTER
-- on the table, which the caller does not have and ownership chaining does not confer through a
-- proc that changes context, so both procedures run WITH EXECUTE AS OWNER.
--
-- TRUNCATE ON A POLICY-COVERED TABLE IS LEGAL AND CLEARS EVERY TENANT. Measured 2026-12-04 as
-- sa (exploration section 2.7): TRUNCATE on dbo.workflow_changes while its FILTER policy was
-- enabled succeeded and removed both tenants' rows. Row-level security filters DML, not TRUNCATE,
-- which is why the switch can use it and a plain DELETE cannot. MEASURED.
--
-- admin.drop_tenant is redefined below. It is 003_procedures.sql's body unchanged, except that
-- the three feed tables are deleted explicitly AFTER dbo.workflow_instances and are named in the
-- cursor's NOT IN list. The ordering is load bearing once 027's DELETE trigger exists: the
-- trigger inserts a tombstone into dbo.workflow_changes for every deleted run, and a delete of
-- the feed tables that ran before dbo.workflow_instances would leave those tombstones behind.
--
-- THIS FILE IS RE-RUNNABLE, AND THAT IS LOAD BEARING RATHER THAN TIDY. The pinned list in
-- engine/testutil/mssql_admin_replay_list.go derives this file into the restore path (it creates
-- three security policies and redefines a routine 003 bundles), so
-- engine/testutil/mssql_admin.go replays it verbatim after every MSSQLDropTenantFilterPolicies
-- in a suite. An unguarded statement here would break every later test's teardown in that
-- process. Every statement below that would fail on a second run is therefore guarded: IF
-- OBJECT_ID / IF NOT EXISTS around each CREATE, a sys.indexes guard around the index, CREATE OR
-- ALTER for the two switch procedures, and a guarded DROP + CREATE for admin.drop_tenant. The
-- GRANT / DENY / REVOKE statements at the end are not guarded; they are idempotent, so a replay
-- re-applies them harmlessly rather than failing. (READ at 7a60a886:
-- engine/testutil/mssql_admin_replay_list.go, engine/testutil/mssql_admin.go.)
--
-- The migration number was picked at push time (the next free one above 025).

IF OBJECT_ID(N'dbo.change_feed_meta', N'U') IS NULL
CREATE TABLE dbo.change_feed_meta (
    id             tinyint           NOT NULL,
    enabled        bit               NOT NULL CONSTRAINT df_change_feed_meta_enabled    DEFAULT (0),
    epoch          uniqueidentifier  NOT NULL CONSTRAINT df_change_feed_meta_epoch      DEFAULT (NEWID()),
    retention_days int               NOT NULL CONSTRAINT df_change_feed_meta_retention  DEFAULT (7),
    changed_at     datetimeoffset(7) NOT NULL CONSTRAINT df_change_feed_meta_changed_at DEFAULT (SYSDATETIMEOFFSET()),
    CONSTRAINT pk_change_feed_meta PRIMARY KEY CLUSTERED (id),
    CONSTRAINT ck_change_feed_meta_single_row CHECK (id = 1),
    CONSTRAINT ck_change_feed_meta_retention  CHECK (retention_days > 0)
);
GO

-- The one row. Guarded because this file is replayed: an unconditional INSERT would collide on
-- pk_change_feed_meta the second time.
IF NOT EXISTS (SELECT 1 FROM dbo.change_feed_meta WHERE id = 1)
    INSERT INTO dbo.change_feed_meta (id) VALUES (1);
GO

IF OBJECT_ID(N'dbo.workflow_changes', N'U') IS NULL
CREATE TABLE dbo.workflow_changes (
    tenant_id      uniqueidentifier  NOT NULL,
    def_name       nvarchar(255) COLLATE Latin1_General_100_BIN2 NOT NULL,
    run_id         nvarchar(255)     NOT NULL,
    change_seq     bigint            NOT NULL,
    state_version  bigint            NOT NULL CONSTRAINT df_workflow_changes_state_version DEFAULT (0),
    status         nvarchar(32)      NULL,
    kind           nvarchar(16)      NOT NULL,
    run_created_at datetimeoffset(7) NULL,
    changed_at     datetimeoffset(7) NOT NULL CONSTRAINT df_workflow_changes_changed_at DEFAULT (SYSDATETIMEOFFSET()),
    state          nvarchar(max)     NULL,
    pos            rowversion        NOT NULL,
    CONSTRAINT pk_workflow_changes PRIMARY KEY CLUSTERED (tenant_id, run_id, change_seq),
    CONSTRAINT ck_workflow_changes_kind       CHECK (kind IN ('created', 'changed', 'deleted')),
    CONSTRAINT ck_workflow_changes_change_seq CHECK (change_seq > 0)
);
GO

-- Guarded on sys.indexes, not on the table: IF OBJECT_ID(...) IS NULL CREATE TABLE above guards
-- only its own statement, so on a replay the table exists and this index already does. An
-- unguarded CREATE INDEX would then fail with Msg 1913 ("an index ... already exists") and take
-- the restore path down. The form is 005_workflow_libraries.sql's.
IF NOT EXISTS (SELECT 1 FROM sys.indexes
               WHERE name = N'ix_workflow_changes_poll' AND object_id = OBJECT_ID(N'dbo.workflow_changes'))
    CREATE NONCLUSTERED INDEX ix_workflow_changes_poll ON dbo.workflow_changes (tenant_id, def_name, pos);
GO

IF OBJECT_ID(N'dbo.workflow_change_heads', N'U') IS NULL
CREATE TABLE dbo.workflow_change_heads (
    tenant_id   uniqueidentifier  NOT NULL,
    run_id      nvarchar(255)     NOT NULL,
    change_seq  bigint            NOT NULL CONSTRAINT df_workflow_change_heads_change_seq DEFAULT (0),
    last_status nvarchar(32)      NULL,
    last_xact   bigint            NULL,
    last_token  nvarchar(80)      NULL,
    changed_at  datetimeoffset(7) NOT NULL CONSTRAINT df_workflow_change_heads_changed_at DEFAULT (SYSDATETIMEOFFSET()),
    CONSTRAINT pk_workflow_change_heads PRIMARY KEY CLUSTERED (tenant_id, run_id)
);
GO

IF OBJECT_ID(N'dbo.workflow_change_marks', N'U') IS NULL
CREATE TABLE dbo.workflow_change_marks (
    tenant_id     uniqueidentifier  NOT NULL,
    low_water_pos bigint            NOT NULL CONSTRAINT df_workflow_change_marks_low_water_pos DEFAULT (0),
    updated_at    datetimeoffset(7) NOT NULL CONSTRAINT df_workflow_change_marks_updated_at DEFAULT (SYSDATETIMEOFFSET()),
    CONSTRAINT pk_workflow_change_marks PRIMARY KEY CLUSTERED (tenant_id)
);
GO

-- The three tenant policies, 005_workflow_libraries.sql's idiom: guarded on the policy's own
-- name and created through EXEC(N'...') so CREATE SECURITY POLICY is the first statement in its
-- batch. The declaration must begin a line and use the single-space dbo.fn_tenant_filter form --
-- two derivations read it (engine/mssql_policy_coverage_test.go's literal-spaced pattern and
-- tests/plugin-harness's line-anchored one), and a reformatted clause is invisible to them.
IF OBJECT_ID(N'dbo.TenantFilter_WorkflowChanges', N'SP') IS NULL
    EXEC(N'CREATE SECURITY POLICY dbo.TenantFilter_WorkflowChanges
        ADD FILTER PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_changes,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_changes AFTER INSERT,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_changes AFTER UPDATE,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_changes BEFORE UPDATE
        WITH (STATE = ON)');
GO

IF OBJECT_ID(N'dbo.TenantFilter_WorkflowChangeHeads', N'SP') IS NULL
    EXEC(N'CREATE SECURITY POLICY dbo.TenantFilter_WorkflowChangeHeads
        ADD FILTER PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_change_heads,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_change_heads AFTER INSERT,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_change_heads AFTER UPDATE,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_change_heads BEFORE UPDATE
        WITH (STATE = ON)');
GO

IF OBJECT_ID(N'dbo.TenantFilter_WorkflowChangeMarks', N'SP') IS NULL
    EXEC(N'CREATE SECURITY POLICY dbo.TenantFilter_WorkflowChangeMarks
        ADD FILTER PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_change_marks,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_change_marks AFTER INSERT,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_change_marks AFTER UPDATE,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_change_marks BEFORE UPDATE
        WITH (STATE = ON)');
GO

-- Table grants. 001_schema.sql already grants SELECT/INSERT/UPDATE/DELETE ON SCHEMA::dbo, so a
-- trigger's INSERT is covered; these are written down to document the dependency the next
-- migration's trigger relies on. change_feed_meta is read by that trigger but must not be written
-- by the application role (the switch is admin-only), so a DENY sits over the schema grant.
GRANT SELECT ON dbo.change_feed_meta TO cleat_app_role;
DENY INSERT, UPDATE, DELETE ON dbo.change_feed_meta TO cleat_app_role;
GRANT SELECT, INSERT, UPDATE, DELETE ON dbo.workflow_changes      TO cleat_app_role;
GRANT SELECT, INSERT, UPDATE, DELETE ON dbo.workflow_change_heads TO cleat_app_role;
GRANT SELECT, INSERT, UPDATE, DELETE ON dbo.workflow_change_marks TO cleat_app_role;
GO

CREATE OR ALTER PROCEDURE admin.change_feed_enable
WITH EXECUTE AS OWNER
AS
BEGIN
    SET NOCOUNT ON;
    SET XACT_ABORT ON;
    DECLARE @epoch uniqueidentifier;
    BEGIN TRANSACTION;
    -- The UPDATE takes the X lock on the one row, so this waits for every in-flight writer that
    -- read it with HOLDLOCK. Missing row first: truncating a deployment with no meta row would
    -- lose the feed's rows and leave the switch unset, which is the state 015's test refuses.
    UPDATE dbo.change_feed_meta
       SET enabled = 1, epoch = NEWID(), changed_at = SYSDATETIMEOFFSET()
     WHERE id = 1;
    IF @@ROWCOUNT = 0
    BEGIN
        ROLLBACK TRANSACTION;
        THROW 50050, 'admin.change_feed_enable: dbo.change_feed_meta has no row; this deployment is not fully migrated', 1;
    END
    SELECT @epoch = epoch FROM dbo.change_feed_meta WHERE id = 1;
    TRUNCATE TABLE dbo.workflow_changes;
    TRUNCATE TABLE dbo.workflow_change_heads;
    TRUNCATE TABLE dbo.workflow_change_marks;
    COMMIT TRANSACTION;
    -- A procedure may return one row; the triggers the next migration adds may not.
    SELECT @epoch AS epoch;
END
GO

-- After the routine, never before it: T-SQL resolves OBJECT:: at execution and refuses a
-- securable that does not exist yet (Msg 15151), which would fail this file on the first database
-- any test or deploy builds. PostgreSQL 014 places the pair the same way.
REVOKE EXECUTE ON OBJECT::admin.change_feed_enable FROM PUBLIC;
GRANT  EXECUTE ON OBJECT::admin.change_feed_enable TO cleat_app_role;
GO

CREATE OR ALTER PROCEDURE admin.change_feed_disable
WITH EXECUTE AS OWNER
AS
BEGIN
    SET NOCOUNT ON;
    SET XACT_ABORT ON;
    DECLARE @epoch uniqueidentifier;
    BEGIN TRANSACTION;
    UPDATE dbo.change_feed_meta
       SET enabled = 0, epoch = NEWID(), changed_at = SYSDATETIMEOFFSET()
     WHERE id = 1;
    IF @@ROWCOUNT = 0
    BEGIN
        ROLLBACK TRANSACTION;
        THROW 50050, 'admin.change_feed_disable: dbo.change_feed_meta has no row; this deployment is not fully migrated', 1;
    END
    SELECT @epoch = epoch FROM dbo.change_feed_meta WHERE id = 1;
    TRUNCATE TABLE dbo.workflow_changes;
    TRUNCATE TABLE dbo.workflow_change_heads;
    TRUNCATE TABLE dbo.workflow_change_marks;
    COMMIT TRANSACTION;
    SELECT @epoch AS epoch;
END
GO

REVOKE EXECUTE ON OBJECT::admin.change_feed_disable FROM PUBLIC;
GRANT  EXECUTE ON OBJECT::admin.change_feed_disable TO cleat_app_role;
GO

-- admin.drop_tenant, redefined. Body is 003_procedures.sql:76-160 unchanged EXCEPT for the three
-- feed DELETEs and the three names added to the cursor's NOT IN list; both are marked cleat#4553.
-- The copy was taken at 7a60a886, where `grep -rn 'PROCEDURE admin.drop_tenant'
-- migrations/mssql/*.sql` returns this file and 003_procedures.sql only.
--
-- Drop-then-CREATE, not CREATE OR ALTER, matching 003: engine's routine-definition drift guard
-- treats an identifier the latest definition introduces as a discriminator, and `ALTER` appears
-- in `CREATE OR ALTER PROCEDURE` but never in sys.sql_modules.definition as SQL Server stores it.
-- Using OR ALTER here would make a token the database cannot hold look like the one thing telling
-- the two versions apart. The guarded drop is idempotent, so this file stays re-runnable.
IF OBJECT_ID(N'admin.drop_tenant', N'P') IS NOT NULL
    DROP PROCEDURE admin.drop_tenant;
GO

CREATE PROCEDURE admin.drop_tenant
    @tenant_id UNIQUEIDENTIFIER
AS
BEGIN
    SET NOCOUNT ON;
    -- Any error aborts the batch and rolls the transaction back, rather than
    -- continuing with the next statement and half-deleting a tenant.
    SET XACT_ABORT ON;

    IF @tenant_id = '00000000-0000-0000-0000-000000000000'
        THROW 50001, 'admin.drop_tenant: refusing to delete the default tenant (00000000-0000-0000-0000-000000000000) -- it is shared by every single-tenant deployment', 1;

    -- NO "no such tenant" GUARD, deliberately. The state this procedure most
    -- needs to be usable in is the one cleat#1635 describes: the admin.tenants
    -- row already deleted by hand and the data still there. A guard on that row
    -- would refuse exactly the cleanup it exists to perform. Deleting a tenant
    -- that is already gone removes whatever is left and reports nothing, which
    -- is the correct answer for an idempotent destructive operation.

    DECLARE @prior_tenant NVARCHAR(4000) = CAST(SESSION_CONTEXT(N'tenant_id') AS NVARCHAR(4000));
    DECLARE @tenant_text NVARCHAR(4000) = CAST(@tenant_id AS NVARCHAR(4000));

    BEGIN TRY
        EXEC sp_set_session_context @key = N'tenant_id', @value = @tenant_text;

        BEGIN TRANSACTION;

        -- The five foreign-key-ordered core tables -- workflow_defs is last,
        -- after the change feed's three. See the header for the query that
        -- re-derives this set from sys.foreign_keys.
        DELETE FROM dbo.workflow_tags       WHERE tenant_id = @tenant_id;
        DELETE FROM dbo.workflow_routing    WHERE tenant_id = @tenant_id;
        DELETE FROM dbo.event_history       WHERE tenant_id = @tenant_id;
        DELETE FROM dbo.workflow_instances  WHERE tenant_id = @tenant_id;
        -- cleat#4553. After workflow_instances, never before: once 027's DELETE trigger exists,
        -- deleting a run inserts a tombstone into workflow_changes, and this is what removes it.
        DELETE FROM dbo.workflow_changes       WHERE tenant_id = @tenant_id;
        DELETE FROM dbo.workflow_change_heads  WHERE tenant_id = @tenant_id;
        DELETE FROM dbo.workflow_change_marks  WHERE tenant_id = @tenant_id;
        DELETE FROM dbo.workflow_defs       WHERE tenant_id = @tenant_id;

        -- Everything else that carries a tenant_id: core tables with no
        -- foreign keys, every plugin table, and anything a later migration
        -- adds. admin.tenants is excluded because it is deleted last, below.
        --
        -- The names in the NOT IN below must stay equal to the DELETEs above:
        -- drop one from there and leave it here and the table is silently
        -- skipped. That cannot land unnoticed --
        -- TestATenantCanBeDroppedOnSQLServer reads the same universe from
        -- sys.columns and names every table that still holds the dropped
        -- tenant's rows, so a list that has fallen out of step goes red
        -- carrying the table's name.
        --
        -- QUOTENAME on both parts, not string concatenation: these names come
        -- from sys.tables rather than from a request, but a plugin choosing an
        -- unfortunate table name should produce a quoted identifier, not
        -- arbitrary DDL running with this procedure's privileges.
        DECLARE @schema_name SYSNAME, @table_name SYSNAME, @sql NVARCHAR(MAX);
        DECLARE tenant_tables CURSOR LOCAL FAST_FORWARD FOR
            SELECT s.name, t.name
            FROM sys.tables t
            JOIN sys.schemas s ON s.schema_id = t.schema_id
            WHERE EXISTS (SELECT 1 FROM sys.columns c
                          WHERE c.object_id = t.object_id AND c.name = 'tenant_id')
              AND NOT (s.name = 'admin' AND t.name = 'tenants')
              AND NOT (s.name = 'dbo' AND t.name IN
                       ('workflow_tags', 'workflow_routing', 'event_history',
                        'workflow_instances',
                        'workflow_changes', 'workflow_change_heads', 'workflow_change_marks',
                        'workflow_defs'))
            ORDER BY s.name, t.name;

        OPEN tenant_tables;
        FETCH NEXT FROM tenant_tables INTO @schema_name, @table_name;
        WHILE @@FETCH_STATUS = 0
        BEGIN
            SET @sql = N'DELETE FROM ' + QUOTENAME(@schema_name) + N'.' + QUOTENAME(@table_name)
                     + N' WHERE tenant_id = @tid';
            EXEC sp_executesql @sql, N'@tid UNIQUEIDENTIFIER', @tid = @tenant_id;
            FETCH NEXT FROM tenant_tables INTO @schema_name, @table_name;
        END
        CLOSE tenant_tables;
        DEALLOCATE tenant_tables;

        -- Last: tenant_settings, tenant_secrets, tenant_domains and
        -- tenant_egress_allow cascade from here, and the sweep above has
        -- already emptied them.
        DELETE FROM admin.tenants WHERE tenant_id = @tenant_id;

        COMMIT TRANSACTION;
    END TRY
    BEGIN CATCH
        IF CURSOR_STATUS('local', 'tenant_tables') >= 0
        BEGIN
            CLOSE tenant_tables;
            DEALLOCATE tenant_tables;
        END
        IF XACT_STATE() <> 0
            ROLLBACK TRANSACTION;
        -- Before the rethrow: a rollback does not restore session context, so
        -- without this the caller's connection would keep running as the
        -- tenant this procedure failed to delete.
        EXEC sp_set_session_context @key = N'tenant_id', @value = @prior_tenant;
        THROW;
    END CATCH

    EXEC sp_set_session_context @key = N'tenant_id', @value = @prior_tenant;
END
GO
