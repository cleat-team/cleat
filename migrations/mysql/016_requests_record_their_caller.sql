-- cleat#4514: an update request and a signal record who sent them, so the poll can copy the caller onto the
-- history event. See docs/design/attested-actor.md rows 2 and 3, and the PostgreSQL store's migration for
-- the same change on the sealed dialect.
--
-- The value is the caller document's TEXT, written and read back unchanged; nothing decodes it. LONGTEXT
-- matches the payload column beside it on both tables (001_schema.sql), and carries NO json_valid CHECK:
-- the caller is opaque to every reader, and a CHECK would refuse a document a later release adds a field
-- to (design row 8).
--
-- No backfill. A row written before this migration has NULL here, which every reader returns as "no
-- caller". Not sealed: payload encryption is PostgreSQL only (docs/explanation/security-model.md).
--
-- MUST BE SAFE TO RUN TWICE (see 004). The migration runner applies only PENDING versions recorded in
-- schema_migrations (migration/runner.go), so a second full Setup is already a no-op; the real hazard is
-- --migrate-only re-applying the NEWEST migration when its tracking row is missing
-- (TestMigrationIsADeployStepOnEveryDialect, step 6), and a deploy interrupted between the ALTER and the
-- tracking row does the same. 016 is the newest file when it lands, so it is exposed. MySQL 8 has no
-- ADD COLUMN IF NOT EXISTS, so the guard is a throwaway procedure that asks information_schema first.
-- (The first version of 004 was a bare ALTER and the Tier 1 gate failed it with Error 1060, Duplicate
-- column name 'scopes'.)
--
-- The two columns are on TWO DIFFERENT TABLES, so they cannot share one ALTER and there is one guard per
-- table. DDL is not transactional here, so an interrupted run can add one column and not the other; the
-- per-table guards are what let the second run add only the missing one and stop.
DROP PROCEDURE IF EXISTS cleat_migrate_016_request_caller;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_016_request_caller()
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.COLUMNS
         WHERE TABLE_SCHEMA = DATABASE()
           AND TABLE_NAME   = 'workflow_update_requests'
           AND COLUMN_NAME  = 'caller'
    ) THEN
        ALTER TABLE workflow_update_requests ADD COLUMN caller LONGTEXT NULL;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.COLUMNS
         WHERE TABLE_SCHEMA = DATABASE()
           AND TABLE_NAME   = 'workflow_signals'
           AND COLUMN_NAME  = 'caller'
    ) THEN
        ALTER TABLE workflow_signals ADD COLUMN caller LONGTEXT NULL;
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_016_request_caller();
DROP PROCEDURE cleat_migrate_016_request_caller;
