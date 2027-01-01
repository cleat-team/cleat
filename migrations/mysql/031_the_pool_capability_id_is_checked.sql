-- cleat#4979: registered_capabilities.capability_id is checked for presence and length.
--
-- Migration 026 shipped without the id CHECK that its siblings carry
-- (migrations/postgres/028, ck_registered_capabilities_id; migrations/mssql/043, the same name),
-- so an empty capability_id was accepted on MySQL and refused on the other two dialects. This adds
-- the same constraint under the same name, and the same bounds.
--
-- It is a new file and not an edit to 026 because the runner records applied versions and skips
-- them: an edit to 026 would never reach a database that had applied it, and would only make the
-- recorded checksum disagree with the file.
--
-- CHAR_LENGTH, as in migrations/mysql/008 (ck_registered_plugins_name): it counts characters, the
-- way varchar(128) does, where LENGTH would count bytes. The upper bound equals the column width,
-- so on MySQL it is redundant with the column; it is kept so the three dialects read the same.
--
-- MySQL enforces CHECK from 8.0.16; CI runs 8.4. On a server that parsed and ignored it, the
-- tests for this constraint would show an empty id accepted, so they measure enforcement.
--
-- An existing row with an empty capability_id makes this migration fail with MySQL error 3819,
-- naming ck_registered_capabilities_id, and it deletes nothing: the table is never deleted from
-- (026), and no writer produced such a row, because the only writer records ids starting with
-- "call.". To find out whether a pool holds one, run
--   SELECT count(*) FROM registered_capabilities WHERE CHAR_LENGTH(capability_id) = 0;
-- and, if it is not zero, decide what that row was before removing it by hand.
--
-- Re-runnable: ADD CONSTRAINT has no IF NOT EXISTS on MySQL, so the constraint is looked up first.
DROP PROCEDURE IF EXISTS cleat_migrate_031_pool_capability_id_check;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_031_pool_capability_id_check()
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
                    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'registered_capabilities'
                      AND CONSTRAINT_NAME = 'ck_registered_capabilities_id'
                      AND CONSTRAINT_TYPE = 'CHECK') THEN
        ALTER TABLE registered_capabilities
            ADD CONSTRAINT ck_registered_capabilities_id CHECK (CHAR_LENGTH(capability_id) BETWEEN 1 AND 128);
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_031_pool_capability_id_check();
DROP PROCEDURE cleat_migrate_031_pool_capability_id_check;
