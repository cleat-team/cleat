-- cleat#4553 (MySQL, sweeper and setter): the change feed's retention setter and reset-epoch. See docs/design/change-feed.md section 6 and
-- docs/operations/change-feed.md. The sweeper itself is Go (engine/mysql_change_feed_sweep.go); this file holds the two operator actions.
--
-- WHO MAY CALL THEM. Routines run as DEFINER (018's header), and MySQL has no GRANT or REVOKE in this chain, so a caller needs EXECUTE on the routine and
-- nothing more. deploy/mysql/900-app-role.sh grants cleat_app EXECUTE on every routine (READ). PostgreSQL's 017 can refuse a tenant role with 42501;
-- MySQL has no tenant role, so there is nothing here to refuse, and no refusal is claimed.
--
-- change_feed_set_retention(p_days). The retention is stored in change_feed_switch.retention_days, whole days (018). It refuses zero, a negative and NULL
-- with SQLSTATE 45000 (the table's CHECK would refuse them too, with a different error), refuses a value the sweep's own `NOW() - INTERVAL p_days DAY`
-- cannot evaluate (a NULL there would otherwise read as "sweep nothing", silently), and refuses a database whose change_feed_switch has no row.
-- The UPDATE takes the switch row's EXCLUSIVE lock (READ). Unlike 017, which writes change_feed_meta, it therefore waits for every in-flight emitting writer
-- (each holds S on that row to commit) and for a running sweep (which holds S), and writers that arrive meanwhile queue behind its X request (INFERRED,
-- UNMEASURED). A sweep that has already read the value keeps it; the next sweep uses the new one. It has no START TRANSACTION, so, unlike the switch
-- procedures, it does not implicitly commit a caller's transaction. ROW_COUNT() is rows CHANGED, not rows matched: setting the stored value again reports 0, so the
-- row is READ back rather than counted. changed_at is NOT touched: it records the switch and the epoch.
--
-- change_feed_reset_epoch(). A new epoch, the three tenant tables emptied, the switch (enabled, retention_days) unchanged, the counter NOT reset (positions stay
-- monotonic across epochs). Every cursor of the old epoch is then refused. It takes the switch row's EXCLUSIVE lock FIRST, as enable and disable do, so it waits
-- for every in-flight emitting writer and for a sweep in progress, and only then deletes. DELETE, never TRUNCATE (018's reason: TRUNCATE is DDL and would implicitly
-- commit the lock). An EXIT HANDLER rolls back and re-raises, so a failure part way (a trigger, a lock timeout) leaves no open transaction and nothing emptied.
--
-- MYSQL DDL IS NOT TRANSACTIONAL: each object is DROP ... IF EXISTS then CREATE, so the file is safe to run twice.

DROP PROCEDURE IF EXISTS change_feed_set_retention;
DELIMITER ;;
CREATE PROCEDURE change_feed_set_retention(IN p_days int)
BEGIN
    DECLARE v_days int DEFAULT NULL;
    IF p_days IS NULL OR p_days <= 0 THEN
        SIGNAL SQLSTATE '45000'
            SET MESSAGE_TEXT = 'change_feed_set_retention: the retention must be a positive whole number of days';
    END IF;
    IF (NOW(6) - INTERVAL p_days DAY) IS NULL THEN
        SIGNAL SQLSTATE '45000'
            SET MESSAGE_TEXT = 'change_feed_set_retention: the retention is too large: NOW() - INTERVAL retention_days DAY is out of range';
    END IF;
    UPDATE change_feed_switch SET retention_days = p_days WHERE id = 1;
    BEGIN
        DECLARE CONTINUE HANDLER FOR NOT FOUND SET v_days = NULL;
        SELECT retention_days INTO v_days FROM change_feed_switch WHERE id = 1;
    END;
    IF v_days IS NULL THEN
        SIGNAL SQLSTATE '45000'
            SET MESSAGE_TEXT = 'change_feed_set_retention: change_feed_switch has no row; this database is not fully migrated';
    END IF;
    SELECT v_days AS retention_days;
END ;;
DELIMITER ;

DROP PROCEDURE IF EXISTS change_feed_reset_epoch;
DELIMITER ;;
CREATE PROCEDURE change_feed_reset_epoch()
BEGIN
    DECLARE v_enabled tinyint DEFAULT NULL;
    DECLARE v_epoch   char(36);
    DECLARE EXIT HANDLER FOR SQLEXCEPTION
    BEGIN
        ROLLBACK;
        RESIGNAL;
    END;
    START TRANSACTION;
    BEGIN
        DECLARE CONTINUE HANDLER FOR NOT FOUND SET v_enabled = NULL;
        SELECT enabled INTO v_enabled FROM change_feed_switch WHERE id = 1 FOR UPDATE;
    END;
    IF v_enabled IS NULL THEN
        SIGNAL SQLSTATE '45000'
            SET MESSAGE_TEXT = 'change_feed_reset_epoch: change_feed_switch has no row; nothing was emptied; this database is not fully migrated';
    END IF;
    DELETE FROM workflow_change_marks;
    DELETE FROM workflow_change_heads;
    DELETE FROM workflow_changes;
    SET v_epoch = UUID();
    UPDATE change_feed_switch SET epoch = v_epoch, changed_at = NOW(6) WHERE id = 1;
    COMMIT;
    SELECT v_epoch AS epoch;
END ;;
DELIMITER ;
