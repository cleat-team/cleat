-- cleat#4857: a run counts the consecutive times a worker released it because the worker lacks a plugin the run's binary names (the
-- plugin_check pre-flight), so that a run no worker in the pool can serve ends in a named failure instead of cycling for ever.
--
-- This mirrors migrations/postgres/027_a_run_counts_its_consecutive_plugin_check_releases.sql, with the column on workflow_instances
-- because MySQL keeps the fence (assigned_to, generation) there. It is written by exactly two statements, both under the claim's fence:
-- ReleaseForPluginCheck releases the run and adds one in the same UPDATE, and ClearPluginCheckReleases sets it to 0
-- (engine/plugin_check_release_counter.go). The claim reads it. ReleaseWorkflow, the reapers and the claim never write it, which is how
-- it survives the release.
--
-- The change feed is unaffected: its emit test (018) is on status and query_state.
--
-- Additive, no backfill: 0 is what every existing run is.
--
-- MUST BE SAFE TO RUN TWICE. MySQL 8 has no ADD COLUMN IF NOT EXISTS, so the guard is 019's throwaway procedure: ask information_schema
-- whether the column exists and add it only if it does not.
--
-- Cost on a populated table: MySQL 8.0.29 and later default ADD COLUMN to ALGORITHM=INSTANT when the table is eligible (not
-- ROW_FORMAT=COMPRESSED, and under the 64-row-version limit); otherwise it falls back to INPLACE, which rebuilds the table. No
-- ALGORITHM clause is written on purpose: forcing INSTANT would turn a slow migration into a failed deploy on an ineligible table.
DROP PROCEDURE IF EXISTS cleat_migrate_025_plugin_check_releases;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_025_plugin_check_releases()
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workflow_instances'
                      AND COLUMN_NAME = 'plugin_check_releases') THEN
        ALTER TABLE workflow_instances ADD COLUMN plugin_check_releases BIGINT NOT NULL DEFAULT 0;
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_025_plugin_check_releases();
DROP PROCEDURE cleat_migrate_025_plugin_check_releases;
