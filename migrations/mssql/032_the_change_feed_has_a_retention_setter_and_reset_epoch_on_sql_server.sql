-- cleat migration 032 (SQL Server): the change feed has a retention setter and reset-epoch (cleat#4553, sweeper and setter; design docs/design/change-feed.md section 6).
--
-- The SQL Server counterpart of migrations/postgres/017 and migrations/mysql/021. The sweeper itself is Go (engine/mssql_change_feed_sweep.go); this file holds the two
-- operator actions. THE SWITCH STAYS OFF: nothing here calls admin.change_feed_enable.
--
-- WHO MAY CALL THEM (READ, 001_schema.sql:892). The application IS cleat_app_role, and 001 grants EXECUTE ON SCHEMA::[admin] to it, so any member of that role can
-- EXECUTE every admin.* procedure. The object-level GRANT below DUPLICATES that schema grant; the REVOKE FROM PUBLIC removes an object-level PUBLIC grant that a new
-- object does not have, so it changes nothing today and is not a DENY (it does not override a schema grant). Both are written to mirror 026. CONSEQUENCE: the
-- application (any cleat_app_role member) can change the retention and reset the feed for EVERY tenant of the database, the same exposure 026's enable and disable
-- already have. No tenant-level refusal exists or is claimed here (PostgreSQL's 017 can refuse a tenant role with 42501; SQL Server has no such role).
--
-- admin.change_feed_set_retention(@days). Stored in dbo.change_feed_meta.retention_days, whole days. It refuses zero, a negative and NULL with error 50051 (the
-- table's CHECK would refuse them too, with a different error, 547), refuses a value the sweep's own DATEADD(DAY, -retention_days, SYSUTCDATETIME()) cannot
-- evaluate, and refuses a database whose change_feed_meta has no row (50050). The UPDATE takes the meta row's EXCLUSIVE lock, so it waits for every in-flight
-- emitter (each reads that row with HOLDLOCK, 031) and for a sweep in progress (INFERRED from 031; UNMEASURED unless the PR names a test). A sweep that has read the
-- value keeps it; the next sweep uses the new one. changed_at is NOT touched: it records the switch and the epoch.
-- @@ROWCOUNT on SQL Server counts rows MATCHED, not rows changed (unlike MySQL), so setting the stored value again reports 1 (READ).
--
-- admin.change_feed_reset_epoch(). A new epoch, the three tenant tables emptied, the switch (enabled, retention_days) unchanged. Every cursor of the old epoch is
-- then refused. A rowversion is database-wide, so @@DBTS is not reset by a TRUNCATE and positions stay monotonic across epochs (READ). Like 026's enable it takes the
-- meta row's X lock first and refuses a missing row BEFORE truncating. TRUNCATE needs ALTER, which ownership chaining does not confer, hence WITH EXECUTE AS OWNER.
-- TRUNCATE's schema-modification lock waits for open transactions on the tables (INFERRED).
--
-- Both are CREATE OR ALTER, so the file can be replayed.

CREATE OR ALTER PROCEDURE admin.change_feed_set_retention
    @days int
WITH EXECUTE AS OWNER
AS
BEGIN
    SET NOCOUNT ON;
    SET XACT_ABORT ON;
    IF @days IS NULL OR @days <= 0
        THROW 50051, 'admin.change_feed_set_retention: the retention must be a positive whole number of days', 1;
    BEGIN TRY
        DECLARE @probe datetime2(7) = DATEADD(DAY, -@days, SYSUTCDATETIME());
    END TRY
    BEGIN CATCH
        THROW 50051, 'admin.change_feed_set_retention: the retention is too large: DATEADD(DAY, -retention_days, SYSUTCDATETIME()) is out of range', 1;
    END CATCH
    UPDATE dbo.change_feed_meta SET retention_days = @days WHERE id = 1;
    IF @@ROWCOUNT = 0
        THROW 50050, 'admin.change_feed_set_retention: dbo.change_feed_meta has no row; this deployment is not fully migrated', 1;
    SELECT retention_days FROM dbo.change_feed_meta WHERE id = 1;
END
GO

REVOKE EXECUTE ON OBJECT::admin.change_feed_set_retention FROM PUBLIC;
GRANT  EXECUTE ON OBJECT::admin.change_feed_set_retention TO cleat_app_role;
GO

CREATE OR ALTER PROCEDURE admin.change_feed_reset_epoch
WITH EXECUTE AS OWNER
AS
BEGIN
    SET NOCOUNT ON;
    SET XACT_ABORT ON;
    DECLARE @epoch uniqueidentifier;
    BEGIN TRANSACTION;
    UPDATE dbo.change_feed_meta SET epoch = NEWID(), changed_at = SYSDATETIMEOFFSET() WHERE id = 1;
    IF @@ROWCOUNT = 0
    BEGIN
        ROLLBACK TRANSACTION;
        THROW 50050, 'admin.change_feed_reset_epoch: dbo.change_feed_meta has no row; nothing was emptied; this deployment is not fully migrated', 1;
    END
    SELECT @epoch = epoch FROM dbo.change_feed_meta WHERE id = 1;
    TRUNCATE TABLE dbo.workflow_changes;
    TRUNCATE TABLE dbo.workflow_change_heads;
    TRUNCATE TABLE dbo.workflow_change_marks;
    COMMIT TRANSACTION;
    SELECT LOWER(CONVERT(nvarchar(36), @epoch)) AS epoch;
END
GO

REVOKE EXECUTE ON OBJECT::admin.change_feed_reset_epoch FROM PUBLIC;
GRANT  EXECUTE ON OBJECT::admin.change_feed_reset_epoch TO cleat_app_role;
GO
