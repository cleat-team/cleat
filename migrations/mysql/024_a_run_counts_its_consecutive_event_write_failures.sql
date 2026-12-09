-- cleat#4167: a run counts the consecutive segments that ended in a failed event write, so that the retry the engine schedules after
-- such a failure (cleat#4166) is bounded and backs off instead of cycling every 5 seconds for ever.
--
-- This mirrors migrations/postgres/026_a_run_counts_its_consecutive_event_write_failures.sql, with the column on workflow_instances
-- because MySQL keeps the fence (assigned_to, generation) there. It is written by exactly two statements, both under the claim's fence:
-- NoteEventWriteFailure adds one and ClearEventWriteFailures sets it to 0 (engine/event_write_failure_counter.go). The claim reads it.
-- finalize, the reaper and the claim never write it, which is how it survives the suspend.
--
-- Additive, no backfill: 0 is what every existing run is.
--
-- MUST BE SAFE TO RUN TWICE. MySQL 8 has no ADD COLUMN IF NOT EXISTS, so the guard is 019's throwaway procedure: ask information_schema
-- whether the column exists and add it only if it does not.
--
-- Cost on a populated table: MySQL 8.0.29 and later default ADD COLUMN to ALGORITHM=INSTANT when the table is eligible (not
-- ROW_FORMAT=COMPRESSED, and under the 64-row-version limit); otherwise it falls back to INPLACE, which rebuilds the table. No
-- ALGORITHM clause is written on purpose: forcing INSTANT would turn a slow migration into a failed deploy on an ineligible table.
-- MEASURED 2026-12-09 on mysql:8.4.11 over a 200,000-row copy of workflow_instances (CREATE TABLE ... LIKE, the column dropped, then this ADD
-- COLUMN): about 30 ms, information_schema.INNODB_TABLES.TOTAL_ROW_VERSIONS 0 before and 1 after (INSTANT), and every row reads 0.
DROP PROCEDURE IF EXISTS cleat_migrate_024_event_write_failures;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_024_event_write_failures()
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workflow_instances'
                      AND COLUMN_NAME = 'write_failure_suspends') THEN
        ALTER TABLE workflow_instances ADD COLUMN write_failure_suspends BIGINT NOT NULL DEFAULT 0;
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_024_event_write_failures();
DROP PROCEDURE cleat_migrate_024_event_write_failures;
