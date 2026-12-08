-- cleat#4553 (MySQL, producers): the change feed's counter, switch, tables and row triggers, with the feed OFF.
-- See docs/design/change-feed.md sections 4, 5 and 10 and docs/operations/change-feed.md.
--
-- This file creates the tables, the counter, the switch procedures, the capture procedure and the three row triggers on workflow_instances. Nothing reads or sweeps the feed on this dialect. THE FEED IS OFF (change_feed_switch.enabled = 0) and MUST NOT BE SWITCHED ON outside a test:
-- an enabled feed that nothing sweeps grows without bound.
--
-- Position (design section 4). change_feed_counter.pos is bumped by `UPDATE change_feed_counter SET pos = pos + 1` inside the emitting transaction and the row's
-- exclusive lock is held to commit, so a position cannot become visible before it is durable. Total order equals commit order, and the read side needs no visibility
-- bound. INFERRED from InnoDB row locking; this change is the first in this tree to run it, and engine/the_change_feed_position_is_gapless_on_mysql_test.go measures it.
--
-- Lock order, and why there are two tables (design section 5, section 10). An emitting writer takes a SHARED lock on change_feed_switch's one row FIRST, then the
-- EXCLUSIVE lock on change_feed_counter's one row. The enabler takes only the EXCLUSIVE lock on the switch row. A shared lock followed by an exclusive lock on the
-- SAME row is an S->X upgrade that deadlocks two concurrent writers, which is why the switch and the counter are separate tables and why the switch procedure takes
-- its exclusive lock before it deletes anything. The shared lock is taken before `enabled` is read, so a writer that reads "off" still holds the lock until it
-- commits and an enable issued after it waits for it.
--
-- MEASURED 2026-12-05 on 8.4.11, and it is why change_feed_capture must NOT write change_feed_switch: a `SELECT ... FOR SHARE` inside a stored routine that
-- also writes the same table takes an EXCLUSIVE lock at the READ (MySQL pre-acquires it), not at the later write. Two concurrent writers then serialise on
-- the switch row and never co-hold S, so the S->X upgrade cannot occur and a test that adds such a write to this procedure to "prove" the deadlock stays
-- green. The same read followed by a call to a SEPARATE routine that updates the row keeps S and does deadlock with 1213 --
-- engine/the_change_feed_switch_waits_for_writers_on_mysql_test.go records that construction as the falsification.
--
-- The enable and disable DELETE, never TRUNCATE. MySQL TRUNCATE is DDL and implicitly commits: it would commit the caller's transaction and release the switch
-- row's exclusive lock, which is the guarantee "enable waits for in-flight writers" rests on. MEASURED 2026-12-05 on MySQL 8.4.11 (a CALL that truncates commits
-- the caller's open transaction; a CALL that deletes does not). A reader who knows PostgreSQL 014/015 will otherwise "correct" this back into a race.
--
-- Retry requirement (design section 5, "MySQL's counter is outside that argument"). finalize_workflow_status updates the child's status (the trigger takes the
-- counter) and then the parent row, while a parent's own publish or finalize holds the parent row and waits on the counter: InnoDB rolls one back with error 1213.
-- No run-row lock order removes that cycle, so every writer of status or query_state must retry on 1213/1205. This change wires the retry for PublishQueryState;
-- engine/mysql_ops.go's retryingLockConflict already wraps the other MySQL writers it covers. A writer reached outside that wrapper can now fail with 1213 where it
-- could not before, which is one reason the feed stays OFF.
--
-- Server requirement (MEASURED 2026-12-05 on 8.4.11, binary log on by default): CREATE TRIGGER fails with error 1419 for a user without SUPER while log_bin is on.
-- The migration user must hold SUPER or the server must set log_bin_trust_function_creators = 1. This requirement is not new to cleat -- 003_procedures.sql already
-- creates tenants_org_id_immutable -- but it is a precondition of THIS migration, which every worker re-runs on each tenant database it creates.
--
-- DEFINER semantics (MEASURED 2026-12-05): a trigger and a stored procedure run as the user who ran the migration, not as the user who writes the row, so the
-- application role needs NO privileges on the feed tables (the reverse of PostgreSQL, where the trigger runs with the writer's privileges). Dropping that user breaks
-- every subsequent write to workflow_instances; keep it.
--
-- No digest (nothing is sealed on MySQL: the encryption support is forward-compatible only) and no coalescing (MySQL has no cheap transaction identity inside a
-- trigger). MySQL is single-tenant here and has no row-level security; workflow_instances.tenant_id is copied onto each feed row. DropTenantDatabase issues
-- DROP DATABASE IF EXISTS, and the feed tables live in the same database, so the tenant drop needs no change.
--
-- The counter is NOT reset by enable or disable: positions stay monotonic across epochs, so "gapless" means a contiguous run of positions, never 1..N.
--
-- A switch procedure runs START TRANSACTION, so calling it inside a transaction implicitly commits that transaction. The callers are cleatctl and tests, not a
-- store method.
--
-- The switch table is change_feed_switch, as docs/design/change-feed.md section 10 names it. The design calls the same idea change_feed_meta for PostgreSQL and SQL
-- Server; MySQL's design text deliberately gives it a different name because it is a different table from change_feed_counter (the lock order above depends on that).
--
-- MYSQL DDL IS NOT TRANSACTIONAL, so every object here is created with IF NOT EXISTS / DROP ... IF EXISTS and the file is safe to run twice. A re-run on a live
-- database is NOT free: re-executing drops and recreates change_feed_capture, so a write to workflow_instances between the DROP PROCEDURE and the CREATE PROCEDURE
-- fails with error 1305, and one between DROP TRIGGER and CREATE TRIGGER succeeds while emitting nothing (DERIVED from the object lifetimes). Apply the migration
-- before the worker serves traffic.

CREATE TABLE IF NOT EXISTS change_feed_switch (
  id             tinyint      NOT NULL,
  enabled        tinyint      NOT NULL DEFAULT 0,
  epoch          char(36)     NOT NULL,
  retention_days int          NOT NULL DEFAULT 7,
  changed_at     timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (id),
  CONSTRAINT ck_change_feed_switch_single_row CHECK (id = 1),
  CONSTRAINT ck_change_feed_switch_retention  CHECK (retention_days > 0)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- A replay must NOT change the epoch: ON DUPLICATE KEY UPDATE id = id is a no-op that keeps the existing row.
INSERT INTO change_feed_switch (id, epoch) VALUES (1, UUID())
  ON DUPLICATE KEY UPDATE id = id;

CREATE TABLE IF NOT EXISTS change_feed_counter (
  id  tinyint NOT NULL,
  pos bigint  NOT NULL DEFAULT 0,
  PRIMARY KEY (id),
  CONSTRAINT ck_change_feed_counter_single_row CHECK (id = 1)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

INSERT INTO change_feed_counter (id) VALUES (1) ON DUPLICATE KEY UPDATE id = id;

CREATE TABLE IF NOT EXISTS workflow_changes (
  tenant_id      char(36)     NOT NULL,
  def_name       varchar(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin NOT NULL,
  run_id         varchar(255) NOT NULL,
  change_seq     bigint       NOT NULL,
  state_version  bigint       NOT NULL DEFAULT 0,
  status         varchar(50)  NULL,            -- NULL on a tombstone
  kind           varchar(16)  NOT NULL,
  run_created_at timestamp(6) NULL,
  changed_at     timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  state          json         NULL,            -- NULL on a tombstone
  pos            bigint       NOT NULL,
  PRIMARY KEY (pos),
  UNIQUE KEY uk_workflow_changes_run_seq (tenant_id, run_id, change_seq),
  KEY ix_workflow_changes_poll (tenant_id, def_name, pos),
  CONSTRAINT ck_workflow_changes_kind       CHECK (kind IN ('created','changed','deleted')),
  CONSTRAINT ck_workflow_changes_change_seq CHECK (change_seq > 0)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- def_name carries utf8mb4_0900_bin because workflow_instances.def_name is exact after 012, and a feed row that folded case would name a different workflow than
-- the run it describes.

CREATE TABLE IF NOT EXISTS workflow_change_heads (
  tenant_id   char(36)     NOT NULL,
  run_id      varchar(255) NOT NULL,
  change_seq  bigint       NOT NULL DEFAULT 0,
  last_status varchar(50)  NULL,
  changed_at  timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (tenant_id, run_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

CREATE TABLE IF NOT EXISTS workflow_change_marks (
  tenant_id     char(36)     NOT NULL,
  low_water_pos bigint       NOT NULL DEFAULT 0,
  updated_at    timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (tenant_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

DROP PROCEDURE IF EXISTS change_feed_enable;
DELIMITER ;;
CREATE PROCEDURE change_feed_enable()
BEGIN
    DECLARE v_enabled tinyint DEFAULT NULL;
    DECLARE v_counter bigint  DEFAULT NULL;
    DECLARE v_epoch   char(36);
    START TRANSACTION;
    SELECT enabled INTO v_enabled FROM change_feed_switch WHERE id = 1 FOR UPDATE;
    IF v_enabled IS NULL THEN                     -- SELECT ... INTO leaves the variable unchanged on 0 rows
        ROLLBACK;
        SIGNAL SQLSTATE '45000'
            SET MESSAGE_TEXT = 'change_feed_enable: change_feed_switch has no row; this database is not fully migrated';
    END IF;
    -- The counter row too, and for the same reason: with the switch on, an emitting write bumps `pos` and a missing counter row leaves the capture
    -- procedure's `SELECT pos INTO v_pos` with no value, so the INSERT into workflow_changes fails 1048 on `pos NOT NULL` from inside a run's write.
    -- Refuse to turn the feed on in a database where it would break every run's write. A plain read: the switch's exclusive lock is held, so no writer
    -- is in flight and there is no lock order to observe.
    SELECT pos INTO v_counter FROM change_feed_counter WHERE id = 1;
    IF v_counter IS NULL THEN
        ROLLBACK;
        SIGNAL SQLSTATE '45000'
            SET MESSAGE_TEXT = 'change_feed_enable: change_feed_counter has no row; this database is not fully migrated';
    END IF;
    DELETE FROM workflow_change_marks;            -- DELETE, never TRUNCATE: see the file header
    DELETE FROM workflow_change_heads;
    DELETE FROM workflow_changes;
    SET v_epoch = UUID();
    UPDATE change_feed_switch
       SET enabled = 1, epoch = v_epoch, changed_at = NOW(6)
     WHERE id = 1;
    COMMIT;
    SELECT v_epoch AS epoch;
END ;;
DELIMITER ;

DROP PROCEDURE IF EXISTS change_feed_disable;
DELIMITER ;;
CREATE PROCEDURE change_feed_disable()
BEGIN
    DECLARE v_enabled tinyint DEFAULT NULL;
    DECLARE v_epoch   char(36);
    START TRANSACTION;
    SELECT enabled INTO v_enabled FROM change_feed_switch WHERE id = 1 FOR UPDATE;
    IF v_enabled IS NULL THEN
        ROLLBACK;
        SIGNAL SQLSTATE '45000'
            SET MESSAGE_TEXT = 'change_feed_disable: change_feed_switch has no row; this database is not fully migrated';
    END IF;
    DELETE FROM workflow_change_marks;
    DELETE FROM workflow_change_heads;
    DELETE FROM workflow_changes;
    SET v_epoch = UUID();
    UPDATE change_feed_switch
       SET enabled = 0, epoch = v_epoch, changed_at = NOW(6)
     WHERE id = 1;
    COMMIT;
    SELECT v_epoch AS epoch;
END ;;
DELIMITER ;

-- -------------------------------------------------------------------------------------------------------------------------------------------
-- The producer half: the capture procedure and the three row triggers on workflow_instances.
--
-- `SELECT ... FOR SHARE` inside a trigger is MEASURED accepted on MySQL 8.4.11 (2026-12-05); `LOCK IN SHARE MODE` was measured only at top level and is
-- the deprecated spelling, so this file uses FOR SHARE. The shared lock is taken BEFORE `enabled` is read, so an emitting write holds it until it
-- commits even with the feed off, and an enable issued after it waits for it.
--
-- The emit test lives in the AFTER UPDATE trigger body, so a claim (a `ready` <-> `running` status change), a heartbeat and every other UPDATE that
-- changes neither the status nor the state return before change_feed_capture is called and take no lock at all.
--
-- JSON comparison is `NOT (OLD.query_state <=> NEW.query_state)` on the COLUMN, which MySQL compares semantically: a whitespace and key-order rewrite
-- of the same document compares equal and emits nothing (MEASURED 2026-12-05). Comparing the column to a text literal would be a string comparison and
-- would emit on every reordering.
--
-- A missing switch row means "off", never an error: the capture path runs inside every write to workflow_instances, so it must not be able to refuse one.
-- The scoped CONTINUE HANDLER makes that independent of how 8.4 treats a no-row SELECT ... INTO.
--
-- A cascaded foreign-key action does not fire a trigger. No foreign key onto workflow_instances deletes or updates one of its rows: the six that
-- reference it are child tables with ON DELETE CASCADE, so a cascade flows out of a run, never into one (READ 2026-12-05).

DROP PROCEDURE IF EXISTS change_feed_capture;
DELIMITER ;;
CREATE PROCEDURE change_feed_capture(
    IN p_kind             varchar(16),
    IN p_tenant_id        char(36),
    IN p_run_id           varchar(255),
    IN p_def_name         varchar(255),
    IN p_status           varchar(50),
    IN p_state            longtext,
    IN p_state_version    bigint,
    IN p_run_created_at   timestamp(6)
)
BEGIN
    DECLARE v_enabled tinyint DEFAULT NULL;
    DECLARE v_pos     bigint;
    DECLARE v_seq     bigint;

    -- The shared lock comes FIRST, before `enabled` is read: a writer that read "off" must hold the lock until it commits, so an enable waits for it.
    -- A missing row means "off", not an error (the capture path runs inside every write to workflow_instances).
    BEGIN
        DECLARE CONTINUE HANDLER FOR NOT FOUND SET v_enabled = NULL;
        SELECT enabled INTO v_enabled FROM change_feed_switch WHERE id = 1 FOR SHARE;
    END;

    IF v_enabled IS NOT NULL AND v_enabled = 1 THEN
        UPDATE change_feed_counter SET pos = pos + 1 WHERE id = 1;
        SELECT pos INTO v_pos FROM change_feed_counter WHERE id = 1;

        INSERT INTO workflow_change_heads (tenant_id, run_id, change_seq)
        VALUES (p_tenant_id, p_run_id, 0)
        ON DUPLICATE KEY UPDATE change_seq = change_seq;
        SELECT change_seq INTO v_seq FROM workflow_change_heads
         WHERE tenant_id = p_tenant_id AND run_id = p_run_id FOR UPDATE;
        SET v_seq = v_seq + 1;
        UPDATE workflow_change_heads
           SET change_seq = v_seq, last_status = p_status, changed_at = NOW(6)
         WHERE tenant_id = p_tenant_id AND run_id = p_run_id;

        INSERT INTO workflow_changes
            (pos, tenant_id, run_id, def_name, change_seq, state_version,
             status, kind, run_created_at, changed_at, state)
        VALUES
            (v_pos, p_tenant_id, p_run_id, p_def_name, v_seq, p_state_version,
             p_status, p_kind, p_run_created_at, NOW(6), p_state);
    END IF;
END ;;
DELIMITER ;

DROP TRIGGER IF EXISTS change_feed_created;
CREATE TRIGGER change_feed_created AFTER INSERT ON workflow_instances
FOR EACH ROW
CALL change_feed_capture('created', NEW.tenant_id, NEW.id, NEW.def_name, NEW.status,
                         NEW.query_state, NEW.query_state_version, NEW.created_at);

DROP TRIGGER IF EXISTS change_feed_changed;
DELIMITER ;;
CREATE TRIGGER change_feed_changed AFTER UPDATE ON workflow_instances
FOR EACH ROW
BEGIN
    -- ready <-> running is the one exempt status pair: a claim, a sticky claim and a release are not changes a consumer can act on. Every other status
    -- change emits, terminating -> running included.
    IF ((NOT (OLD.status <=> NEW.status)
         AND NOT (OLD.status IN ('ready','running') AND NEW.status IN ('ready','running')))
        OR NOT (OLD.query_state <=> NEW.query_state)) THEN
        CALL change_feed_capture('changed', NEW.tenant_id, NEW.id, NEW.def_name, NEW.status,
                                 NEW.query_state, NEW.query_state_version, NEW.created_at);
    END IF;
END ;;
DELIMITER ;

DROP TRIGGER IF EXISTS change_feed_deleted;
CREATE TRIGGER change_feed_deleted AFTER DELETE ON workflow_instances
FOR EACH ROW
CALL change_feed_capture('deleted', OLD.tenant_id, OLD.id, OLD.def_name,
                         NULL, NULL, OLD.query_state_version, OLD.created_at);
