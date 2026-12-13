-- cleat#4946 slice 3c: a run counts the consecutive times a worker released it because the worker does not serve a capability the run's
-- binary requires (the capability_check pre-flight), so that a run no worker in the pool can serve ends in a named failure instead of
-- cycling for ever. This is the claim-time backstop behind the deploy admission check (design docs/design/tier-capabilities.md §9.9).
--
-- This mirrors migrations/postgres/030_a_run_counts_its_consecutive_capability_check_releases.sql, with the column on workflow_instances
-- because MySQL keeps the fence (assigned_to, generation) there. It is written by exactly two statements, both under the claim's fence:
-- ReleaseForCapabilityCheck releases the run and adds one in the same UPDATE, and ClearCapabilityCheckReleases sets it to 0
-- (engine/mysql_capability_check_release_counter.go). The claim reads it. ReleaseWorkflow, the reapers and the claim never write it,
-- which is how it survives the release.
--
-- It is a column of its own rather than the shared plugin_check_releases counter: the two bounds are independent, and a claim that
-- passes the capability check must not reset the plugin bound (or the reverse). The projections append this one LAST everywhere.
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
DROP PROCEDURE IF EXISTS cleat_migrate_028_capability_check_releases;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_028_capability_check_releases()
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workflow_instances'
                      AND COLUMN_NAME = 'capability_check_releases') THEN
        ALTER TABLE workflow_instances ADD COLUMN capability_check_releases BIGINT NOT NULL DEFAULT 0;
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_028_capability_check_releases();
DROP PROCEDURE cleat_migrate_028_capability_check_releases;
