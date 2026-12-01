-- cleat#4552: a run's published query state carries a version. See migrations/postgres/013 for the full reasoning; this is the same change on workflow_instances,
-- which is where MySQL keeps query_state.
--
-- Every statement that assigns query_state adds `IF(query_state <=> <the new value>, 0, 1)` to query_state_version in the same UPDATE, and puts that assignment BEFORE
-- `query_state = ...`: MySQL evaluates a single-table UPDATE's assignments left to right, so a version written after the column it compares would compare the new
-- value with itself and never move. (assigned_to = NULL after completed_by = assigned_to relies on the same rule.) finalize_workflow_status, replaced below, is one of
-- those statements; the body is the 003 body with exactly two assignments added.
--
-- MUST BE SAFE TO RUN TWICE (see 004): MySQL 8 has no ADD COLUMN IF NOT EXISTS, so the column guard is a throwaway procedure that asks information_schema first.
-- The backfill sets 1 on runs that already hold state, so "wait for the first publish" does not wait on a run that has published; its `query_state_version = 0` guard
-- makes a second run a no-op for every row it touched.
DROP PROCEDURE IF EXISTS cleat_migrate_014_query_state_version;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_014_query_state_version()
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM information_schema.COLUMNS
         WHERE TABLE_SCHEMA = DATABASE()
           AND TABLE_NAME   = 'workflow_instances'
           AND COLUMN_NAME  = 'query_state_version'
    ) THEN
        ALTER TABLE workflow_instances ADD COLUMN query_state_version BIGINT NOT NULL DEFAULT 0;
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_014_query_state_version();
DROP PROCEDURE cleat_migrate_014_query_state_version;

UPDATE workflow_instances
   SET query_state_version = 1
 WHERE query_state_version = 0
   AND query_state IS NOT NULL
   AND JSON_LENGTH(query_state) > 0;

DROP PROCEDURE IF EXISTS finalize_workflow_status;

DELIMITER ;;
CREATE PROCEDURE finalize_workflow_status(
    p_workflow_id      VARCHAR(255),
    p_worker_id        VARCHAR(255),
    p_generation       BIGINT,
    p_final_status     VARCHAR(32),
    p_result           LONGTEXT,
    p_error_code       VARCHAR(255),
    p_error_op         VARCHAR(255),
    p_query_state      JSON,
    p_next_wake_at     DATETIME(6),
    p_notify_channel   VARCHAR(255)
)
BEGIN
    DECLARE v_rows_updated INT DEFAULT 0;

    CASE p_final_status
        WHEN 'done' THEN
            UPDATE workflow_instances
            SET status = 'done',
                result = p_result,
                completed_at = NOW(6),
                assigned_to = NULL,
                query_state_version = query_state_version + IF(query_state <=> CAST(p_query_state AS JSON), 0, 1),
                query_state = CAST(p_query_state AS JSON)
            WHERE id = p_workflow_id
              AND assigned_to = p_worker_id
              AND generation = p_generation;

        WHEN 'ready' THEN
            UPDATE workflow_instances
            SET status = 'ready',
                assigned_to = NULL,
                next_wake_at = CASE
                                    WHEN signal_seq <> signal_seq_at_claim
                                      OR signal_consumed_seq <> signal_consumed_at_claim
                                      OR promise_seq <> promise_seq_at_claim
                                    THEN NOW(6) ELSE p_next_wake_at END,
                query_state_version = query_state_version + IF(query_state <=> CAST(p_query_state AS JSON), 0, 1),
                query_state = CAST(p_query_state AS JSON)
            WHERE id = p_workflow_id
              AND assigned_to = p_worker_id
              AND generation = p_generation;

        ELSE
            SIGNAL SQLSTATE '45000'
                SET MESSAGE_TEXT = 'finalize_workflow_status: unknown final status';
    END CASE;

    SET v_rows_updated = ROW_COUNT();

    IF v_rows_updated > 0 AND p_final_status = 'done' THEN
        UPDATE workflow_instances
        SET next_wake_at = NOW(6)
        WHERE id = (
            SELECT parent_id FROM (
                SELECT parent_workflow_id AS parent_id
                FROM workflow_instances
                WHERE id = p_workflow_id
            ) AS tmp
        )
        AND status IN ('ready', 'suspended');

        DELETE FROM event_history WHERE workflow_id = p_workflow_id;
    END IF;

    SELECT v_rows_updated > 0 AS fence_held;
END ;;
DELIMITER ;
