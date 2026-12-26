-- cleat#4647 S1b (MySQL). The runner records version 29 only after the last
-- trigger is installed. MySQL DDL commits implicitly. Resume a pending install
-- through the runner and keep declared deployments disabled until it completes,
-- in both the shared and tenant databases. Never replay a completed migration
-- against live declarations. Existing versions have SQL NULL and need no backfill.
-- On eligible tables MySQL 8.0.29+ defaults to INSTANT append. On ineligible
-- tables it can rebuild the table. Trigger DEFINER is the migration account.
-- The order index uses 36*4 + 64 + 512 + 255*4 = 1740 bytes, within the
-- 3072-byte InnoDB key limit with 16 KiB pages.
DROP PROCEDURE IF EXISTS cleat_migrate_029_sortable_state_keys;
DELIMITER ;;
CREATE PROCEDURE cleat_migrate_029_sortable_state_keys()
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                   WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'workflow_defs'
                     AND COLUMN_NAME = 'sortable_state_keys') THEN
        ALTER TABLE workflow_defs ADD COLUMN sortable_state_keys JSON NULL;
    END IF;
END ;;
DELIMITER ;
CALL cleat_migrate_029_sortable_state_keys();
DROP PROCEDURE cleat_migrate_029_sortable_state_keys;

CREATE TABLE IF NOT EXISTS workflow_state_sort (
    tenant_id CHAR(36) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL,
    run_id VARCHAR(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci NOT NULL,
    state_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin NOT NULL,
    sort_bytes VARBINARY(512) NOT NULL,
    PRIMARY KEY (run_id, state_key),
    FOREIGN KEY (run_id) REFERENCES workflow_instances(id) ON DELETE CASCADE,
    KEY ix_workflow_state_sort_order (tenant_id, state_key, sort_bytes, run_id)
) ENGINE=InnoDB;

DROP TRIGGER IF EXISTS workflow_defs_sortable_state_keys_bu;
DELIMITER ;;
CREATE TRIGGER workflow_defs_sortable_state_keys_bu BEFORE UPDATE ON workflow_defs
FOR EACH ROW
BEGIN
    IF NOT (OLD.sortable_state_keys <=> NEW.sortable_state_keys) THEN
        SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'sortable_state_keys is immutable for a workflow version';
    END IF;
END ;;
DELIMITER ;

DROP TRIGGER IF EXISTS workflow_instances_state_sort_ai;
DELIMITER ;;
CREATE TRIGGER workflow_instances_state_sort_ai AFTER INSERT ON workflow_instances
FOR EACH ROW
project: BEGIN
    DECLARE declaration, new_keys, val JSON;
    DECLARE k VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin;
    DECLARE new_bytes VARBINARY(512);
    DECLARE finished BOOLEAN DEFAULT FALSE;
    DECLARE has_new BOOLEAN DEFAULT TRUE;
    DECLARE keys_to_project CURSOR FOR
        SELECT state_key FROM JSON_TABLE(new_keys, '$[*]' COLUMNS (
            state_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PATH '$' ERROR ON ERROR
        )) AS declared;
    DECLARE CONTINUE HANDLER FOR NOT FOUND SET finished = TRUE;

    IF NEW.query_state IS NULL OR JSON_TYPE(NEW.query_state) <> 'OBJECT'
       OR JSON_LENGTH(NEW.query_state) = 0 THEN
        LEAVE project;
    END IF;

    SET declaration = NULL;
    SELECT sortable_state_keys INTO declaration FROM workflow_defs
    WHERE tenant_id = NEW.tenant_id AND name = NEW.def_name AND version = NEW.def_version
    FOR SHARE;
    SET new_keys = IF(JSON_TYPE(declaration) = 'ARRAY', declaration, JSON_ARRAY());

    -- A missing definition can fire NOT FOUND before the cursor is opened.
    SET finished = FALSE;
    OPEN keys_to_project;
    project_keys: LOOP
        FETCH keys_to_project INTO k;
        IF finished THEN
            LEAVE project_keys;
        END IF;
        SET new_bytes = NULL;
        IF JSON_TYPE(NEW.query_state) = 'OBJECT' AND has_new THEN
            SET val = JSON_EXTRACT(NEW.query_state, CONCAT('$."', k, '"'));
            IF JSON_TYPE(val) = 'STRING' THEN
                SET new_bytes = TRIM(TRAILING 0x00 FROM SUBSTRING(
                    CAST(CONVERT(LEFT(JSON_UNQUOTE(val), 1024) USING utf8mb4) AS BINARY), 1, 512));
            END IF;
        END IF;
        IF new_bytes IS NOT NULL THEN
            INSERT INTO workflow_state_sort (tenant_id, run_id, state_key, sort_bytes)
            VALUES (NEW.tenant_id, NEW.id, k, new_bytes);
        END IF;
    END LOOP;
    CLOSE keys_to_project;
END ;;
DELIMITER ;

DROP TRIGGER IF EXISTS workflow_instances_state_sort_au;
DELIMITER ;;
CREATE TRIGGER workflow_instances_state_sort_au AFTER UPDATE ON workflow_instances
FOR EACH ROW
project: BEGIN
    DECLARE declaration, new_keys, val JSON;
    DECLARE k VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin;
    DECLARE new_bytes VARBINARY(512);
    DECLARE finished BOOLEAN DEFAULT FALSE;
    DECLARE has_new BOOLEAN DEFAULT TRUE;
    DECLARE old_keys JSON;
    DECLARE old_bytes VARBINARY(512);
    DECLARE same_def, has_old BOOLEAN;
    DECLARE keys_to_project CURSOR FOR
        SELECT state_key, MAX(in_old), MAX(in_new)
        FROM (
            SELECT state_key, 1 AS in_old, 0 AS in_new
            FROM JSON_TABLE(old_keys, '$[*]' COLUMNS (
                state_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PATH '$' ERROR ON ERROR
            )) AS old_decl
            UNION ALL
            SELECT state_key, 0, 1
            FROM JSON_TABLE(new_keys, '$[*]' COLUMNS (
                state_key VARCHAR(64) CHARACTER SET ascii COLLATE ascii_bin PATH '$' ERROR ON ERROR
            )) AS new_decl
        ) AS declared
        GROUP BY state_key;
    DECLARE CONTINUE HANDLER FOR NOT FOUND SET finished = TRUE;

    -- Compare identity first. The same document can project different keys
    -- after a version change. The OLD image comes from the UPDATE's locked row.
    SET same_def = (OLD.tenant_id <=> NEW.tenant_id)
        AND (OLD.def_name <=> NEW.def_name) AND (OLD.def_version <=> NEW.def_version);
    IF same_def AND (OLD.query_state <=> NEW.query_state) THEN
        LEAVE project;
    END IF;

    SET declaration = NULL;
    SELECT sortable_state_keys INTO declaration FROM workflow_defs
    WHERE tenant_id = NEW.tenant_id AND name = NEW.def_name AND version = NEW.def_version
    FOR SHARE;
    SET new_keys = IF(JSON_TYPE(declaration) = 'ARRAY', declaration, JSON_ARRAY());
    IF same_def THEN
        IF JSON_LENGTH(new_keys) = 0 THEN
            LEAVE project;
        END IF;
        SET old_keys = new_keys;
    ELSE
        -- A missing row leaves the previous SELECT INTO value in place.
        SET declaration = NULL;
        SELECT sortable_state_keys INTO declaration FROM workflow_defs
        WHERE tenant_id = OLD.tenant_id AND name = OLD.def_name AND version = OLD.def_version
        FOR SHARE;
        SET old_keys = IF(JSON_TYPE(declaration) = 'ARRAY', declaration, JSON_ARRAY());
    END IF;

    -- A missing definition can fire NOT FOUND before the cursor is opened.
    SET finished = FALSE;
    OPEN keys_to_project;
    project_keys: LOOP
        FETCH keys_to_project INTO k, has_old, has_new;
        IF finished THEN
            LEAVE project_keys;
        END IF;
        SET new_bytes = NULL;
        IF JSON_TYPE(NEW.query_state) = 'OBJECT' AND has_new THEN
            SET val = JSON_EXTRACT(NEW.query_state, CONCAT('$."', k, '"'));
            IF JSON_TYPE(val) = 'STRING' THEN
                SET new_bytes = TRIM(TRAILING 0x00 FROM SUBSTRING(
                    CAST(CONVERT(LEFT(JSON_UNQUOTE(val), 1024) USING utf8mb4) AS BINARY), 1, 512));
            END IF;
        END IF;
        SET old_bytes = NULL;
        IF JSON_TYPE(OLD.query_state) = 'OBJECT' AND has_old THEN
            SET val = JSON_EXTRACT(OLD.query_state, CONCAT('$."', k, '"'));
            IF JSON_TYPE(val) = 'STRING' THEN
                SET old_bytes = TRIM(TRAILING 0x00 FROM SUBSTRING(
                    CAST(CONVERT(LEFT(JSON_UNQUOTE(val), 1024) USING utf8mb4) AS BINARY), 1, 512));
            END IF;
        END IF;
        -- Only touch pairs predicted by OLD or NEW. An empty byte string
        -- is a projected value, while SQL NULL means the pair is absent.
        IF old_bytes IS NOT NULL AND new_bytes IS NULL THEN
            DELETE FROM workflow_state_sort WHERE run_id = OLD.id AND state_key = k;
        ELSEIF new_bytes IS NOT NULL AND NOT (old_bytes <=> new_bytes) THEN
            INSERT INTO workflow_state_sort (tenant_id, run_id, state_key, sort_bytes)
            VALUES (NEW.tenant_id, NEW.id, k, new_bytes)
            ON DUPLICATE KEY UPDATE sort_bytes = new_bytes, tenant_id = NEW.tenant_id;
        END IF;
    END LOOP;
    CLOSE keys_to_project;
END ;;
DELIMITER ;
