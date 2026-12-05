-- cleat#3707 slice S5 (part A): a tenant's read-logging level and retention windows, and the
-- operator's bounds on them. Design: docs/design/tenant-policy-audit-and-retention.md rows 12-17
-- and 19-24. NOTHING READS THESE VALUES YET: S4 reads the read-logging level, S6 reads the
-- retention windows.
--
-- This mirrors migrations/postgres/022. dbo.tenant_settings gains seven nullable policy columns
-- (NULL means "no value written"), and dbo.tenant_policy_bounds is a new database-wide,
-- single-row table seeded `writes_only` with six NULL retention bounds.
--
-- The application role may READ the bounds and may not write them. 001_schema.sql grants
-- SELECT/INSERT/UPDATE/DELETE on SCHEMA::dbo, so the DENY below is load-bearing. The only write
-- path is admin.tenant_policy_set_bounds, a procedure with EXECUTE AS OWNER -- the same shape as
-- admin.change_feed_enable and its setter (026).
--
-- THIS FILE IS RE-RUNNABLE. Every statement that would fail on a second run is guarded
-- (COL_LENGTH, OBJECT_ID, IF NOT EXISTS); the GRANT/DENY/REVOKE at the end are idempotent.

IF COL_LENGTH(N'dbo.tenant_settings', N'audit_read_logging') IS NULL
    ALTER TABLE dbo.tenant_settings ADD audit_read_logging nvarchar(32) NULL;
GO
IF COL_LENGTH(N'dbo.tenant_settings', N'retention_events_days') IS NULL
    ALTER TABLE dbo.tenant_settings ADD retention_events_days int NULL;
GO
IF COL_LENGTH(N'dbo.tenant_settings', N'retention_completed_days') IS NULL
    ALTER TABLE dbo.tenant_settings ADD retention_completed_days int NULL;
GO
IF COL_LENGTH(N'dbo.tenant_settings', N'retention_dead_letter_days') IS NULL
    ALTER TABLE dbo.tenant_settings ADD retention_dead_letter_days int NULL;
GO
IF COL_LENGTH(N'dbo.tenant_settings', N'retention_events_forever') IS NULL
    ALTER TABLE dbo.tenant_settings ADD retention_events_forever bit NOT NULL
        CONSTRAINT df_tenant_settings_ret_events_forever DEFAULT (0);
GO
IF COL_LENGTH(N'dbo.tenant_settings', N'retention_completed_forever') IS NULL
    ALTER TABLE dbo.tenant_settings ADD retention_completed_forever bit NOT NULL
        CONSTRAINT df_tenant_settings_ret_completed_forever DEFAULT (0);
GO
IF COL_LENGTH(N'dbo.tenant_settings', N'retention_dead_letter_forever') IS NULL
    ALTER TABLE dbo.tenant_settings ADD retention_dead_letter_forever bit NOT NULL
        CONSTRAINT df_tenant_settings_ret_dead_letter_forever DEFAULT (0);
GO

IF OBJECT_ID(N'dbo.ck_tenant_settings_audit_read_logging', N'C') IS NULL
    ALTER TABLE dbo.tenant_settings ADD CONSTRAINT ck_tenant_settings_audit_read_logging
        CHECK (audit_read_logging IS NULL OR audit_read_logging IN (N'all', N'writes_only'));
GO
IF OBJECT_ID(N'dbo.ck_tenant_settings_ret_events_days_positive', N'C') IS NULL
    ALTER TABLE dbo.tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_events_days_positive
        CHECK (retention_events_days IS NULL OR retention_events_days > 0);
GO
IF OBJECT_ID(N'dbo.ck_tenant_settings_ret_events_not_forever_and_days', N'C') IS NULL
    ALTER TABLE dbo.tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_events_not_forever_and_days
        CHECK (NOT (retention_events_forever = 1 AND retention_events_days IS NOT NULL));
GO
IF OBJECT_ID(N'dbo.ck_tenant_settings_ret_completed_days_positive', N'C') IS NULL
    ALTER TABLE dbo.tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_completed_days_positive
        CHECK (retention_completed_days IS NULL OR retention_completed_days > 0);
GO
IF OBJECT_ID(N'dbo.ck_tenant_settings_ret_completed_not_forever_and_days', N'C') IS NULL
    ALTER TABLE dbo.tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_completed_not_forever_and_days
        CHECK (NOT (retention_completed_forever = 1 AND retention_completed_days IS NOT NULL));
GO
IF OBJECT_ID(N'dbo.ck_tenant_settings_ret_dead_letter_days_positive', N'C') IS NULL
    ALTER TABLE dbo.tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_dead_letter_days_positive
        CHECK (retention_dead_letter_days IS NULL OR retention_dead_letter_days > 0);
GO
IF OBJECT_ID(N'dbo.ck_tenant_settings_ret_dead_letter_not_forever_and_days', N'C') IS NULL
    ALTER TABLE dbo.tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_dead_letter_not_forever_and_days
        CHECK (NOT (retention_dead_letter_forever = 1 AND retention_dead_letter_days IS NOT NULL));
GO

IF OBJECT_ID(N'dbo.tenant_policy_bounds', N'U') IS NULL
CREATE TABLE dbo.tenant_policy_bounds (
    id tinyint NOT NULL,
    audit_read_floor nvarchar(32) NOT NULL
        CONSTRAINT df_tenant_policy_bounds_read_floor DEFAULT (N'writes_only'),
    retention_events_floor_days int NULL,
    retention_events_ceiling_days int NULL,
    retention_completed_floor_days int NULL,
    retention_completed_ceiling_days int NULL,
    retention_dead_letter_floor_days int NULL,
    retention_dead_letter_ceiling_days int NULL,
    updated_at datetimeoffset(7) NOT NULL
        CONSTRAINT df_tenant_policy_bounds_updated_at DEFAULT (SYSUTCDATETIME()),
    CONSTRAINT pk_tenant_policy_bounds PRIMARY KEY CLUSTERED (id),
    CONSTRAINT ck_tenant_policy_bounds_single_row CHECK (id = 1),
    CONSTRAINT ck_tenant_policy_bounds_read_floor CHECK (audit_read_floor IN (N'all', N'writes_only')),
    CONSTRAINT ck_tenant_policy_bounds_events_floor_positive
        CHECK (retention_events_floor_days IS NULL OR retention_events_floor_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_events_ceiling_positive
        CHECK (retention_events_ceiling_days IS NULL OR retention_events_ceiling_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_events_floor_le_ceiling
        CHECK (retention_events_floor_days IS NULL OR retention_events_ceiling_days IS NULL
               OR retention_events_floor_days <= retention_events_ceiling_days),
    CONSTRAINT ck_tenant_policy_bounds_completed_floor_positive
        CHECK (retention_completed_floor_days IS NULL OR retention_completed_floor_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_completed_ceiling_positive
        CHECK (retention_completed_ceiling_days IS NULL OR retention_completed_ceiling_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_completed_floor_le_ceiling
        CHECK (retention_completed_floor_days IS NULL OR retention_completed_ceiling_days IS NULL
               OR retention_completed_floor_days <= retention_completed_ceiling_days),
    CONSTRAINT ck_tenant_policy_bounds_dead_letter_floor_positive
        CHECK (retention_dead_letter_floor_days IS NULL OR retention_dead_letter_floor_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_dead_letter_ceiling_positive
        CHECK (retention_dead_letter_ceiling_days IS NULL OR retention_dead_letter_ceiling_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_dead_letter_floor_le_ceiling
        CHECK (retention_dead_letter_floor_days IS NULL OR retention_dead_letter_ceiling_days IS NULL
               OR retention_dead_letter_floor_days <= retention_dead_letter_ceiling_days)
);
GO

-- The row is seeded SEPARATELY, not inside the IF OBJECT_ID block, exactly as 026 does for
-- change_feed_meta: a batch interrupted between CREATE and INSERT leaves the table with no row,
-- and this guard is what repairs that database on the next run.
IF NOT EXISTS (SELECT 1 FROM dbo.tenant_policy_bounds WHERE id = 1)
    INSERT INTO dbo.tenant_policy_bounds (id) VALUES (1);
GO

GRANT SELECT ON dbo.tenant_policy_bounds TO cleat_app_role;
DENY INSERT, UPDATE, DELETE ON dbo.tenant_policy_bounds TO cleat_app_role;
GO

CREATE OR ALTER PROCEDURE admin.tenant_policy_set_bounds
    @read_floor nvarchar(32),
    @events_floor int, @events_ceiling int,
    @completed_floor int, @completed_ceiling int,
    @dead_letter_floor int, @dead_letter_ceiling int
WITH EXECUTE AS OWNER
AS
BEGIN
    SET NOCOUNT ON;
    SET XACT_ABORT ON;

    -- The same predicates as the table's CHECKs, in words, so an operator gets one clear
    -- message. This does NOT replace the CHECKs, which are the enforcement layer.
    IF @read_floor IS NULL OR @read_floor NOT IN (N'all', N'writes_only')
    BEGIN
        ;THROW 50050, 'admin.tenant_policy_set_bounds: the read floor must be ''all'' or ''writes_only''', 1;
    END
    IF (@events_floor IS NOT NULL AND @events_floor <= 0)
       OR (@events_ceiling IS NOT NULL AND @events_ceiling <= 0)
       OR (@completed_floor IS NOT NULL AND @completed_floor <= 0)
       OR (@completed_ceiling IS NOT NULL AND @completed_ceiling <= 0)
       OR (@dead_letter_floor IS NOT NULL AND @dead_letter_floor <= 0)
       OR (@dead_letter_ceiling IS NOT NULL AND @dead_letter_ceiling <= 0)
    BEGIN
        ;THROW 50050, 'admin.tenant_policy_set_bounds: every retention bound must be a positive number of days, or NULL for no bound', 1;
    END
    IF (@events_floor IS NOT NULL AND @events_ceiling IS NOT NULL AND @events_floor > @events_ceiling)
       OR (@completed_floor IS NOT NULL AND @completed_ceiling IS NOT NULL AND @completed_floor > @completed_ceiling)
       OR (@dead_letter_floor IS NOT NULL AND @dead_letter_ceiling IS NOT NULL AND @dead_letter_floor > @dead_letter_ceiling)
    BEGIN
        ;THROW 50050, 'admin.tenant_policy_set_bounds: a retention floor cannot exceed its ceiling', 1;
    END

    UPDATE dbo.tenant_policy_bounds
       SET audit_read_floor = @read_floor,
           retention_events_floor_days = @events_floor,
           retention_events_ceiling_days = @events_ceiling,
           retention_completed_floor_days = @completed_floor,
           retention_completed_ceiling_days = @completed_ceiling,
           retention_dead_letter_floor_days = @dead_letter_floor,
           retention_dead_letter_ceiling_days = @dead_letter_ceiling,
           updated_at = SYSUTCDATETIME()
     WHERE id = 1;
    IF @@ROWCOUNT = 0
    BEGIN
        ;THROW 50050, 'admin.tenant_policy_set_bounds: dbo.tenant_policy_bounds has no row; this deployment is not fully migrated', 1;
    END
END
GO

-- After the routine, never before it: T-SQL resolves OBJECT:: at execution and refuses a
-- securable that does not exist yet (026 documents the same placement).
REVOKE EXECUTE ON OBJECT::admin.tenant_policy_set_bounds FROM PUBLIC;
GRANT  EXECUTE ON OBJECT::admin.tenant_policy_set_bounds TO cleat_app_role;
GO
