-- cleat#4202: zero selects the operator default, including for existing definitions.
DROP PROCEDURE IF EXISTS cleat_migrate_030_workflow_type_max_memory;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_030_workflow_type_max_memory()
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workflow_defs'
                      AND COLUMN_NAME = 'max_memory_mb') THEN
        ALTER TABLE workflow_defs
            ADD COLUMN max_memory_mb INT NOT NULL DEFAULT 0,
            ADD CONSTRAINT workflow_defs_max_memory_mb_nonnegative CHECK (max_memory_mb >= 0);
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_030_workflow_type_max_memory();
DROP PROCEDURE cleat_migrate_030_workflow_type_max_memory;
