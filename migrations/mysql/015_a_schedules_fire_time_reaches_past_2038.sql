-- cleat#4630: workflow_schedules.next_run_at and last_run_at are datetime(6), not timestamp(6). A timestamp ends at 2038-01-19 03:14:07 UTC, and next_run_at is computed by
-- NextCronTimeIn from the cron expression, up to four years ahead (a leap-day schedule, or a yearly one created late in a year), so from about 2034 an INSERT or UPDATE of
-- it fails with `Error 1292 (22007): Incorrect datetime value`. Measured on MySQL 8.0.46 on both this table and the scheduler plugin's `schedules` (plugins/scheduler
-- migrations.go, version 6 makes the same change there). A cap is not an option for this column: next_run_at is the time the schedule FIRES, and a capped value would fire early.
--
-- WHAT A datetime CHANGES, AND WHY THE QUERIES CHANGE WITH IT. A timestamp is stored as UTC and converted to and from the SESSION's time_zone; a datetime stores the literal it
-- was given. The Go driver sends a time.Time as a UTC literal. So the comparison `next_run_at <= NOW(6)` (NOW is the session's local time) is correct only in a UTC session, for
-- timestamp and datetime alike (cleat#4686 measured the timestamp case: a due-query read +120 minutes early at +02:00 and -300 minutes late at -05:00). `UTC_TIMESTAMP(6)` reads
-- exact in every session, so GetDueSchedules and ClaimDueSchedule (engine/mysql_ops.go) compare and write with it.
-- The column default is the same: `DEFAULT (UTC_TIMESTAMP(6))`, not CURRENT_TIMESTAMP(6), which on a datetime is the session's local time. Every CreateSchedule names next_run_at
-- (engine/store_signals.go, ErrScheduleNextRunUnset), so the default is a guard, not a path. created_at, updated_at and disabled_at stay timestamp: they only hold past values.
--
-- THE ALTER MUST RUN IN THE SESSION ZONE THE WORKERS WRITE IN, AND THIS FILE DOES NOT SET ONE. Converting timestamp to datetime shows each stored instant in the migration
-- session's zone and keeps that text. Measured on MySQL 8.0.46, a row written as the literal 2030-06-01 12:00:00:
--
--     workers' session   migration's session   value after this ALTER
--     +00:00             +00:00                12:00:00   kept
--     +00:00             +02:00                14:00:00   SHIFTED +2 h
--     +02:00             +02:00                12:00:00   kept
--     +02:00             +00:00                10:00:00   SHIFTED -2 h
--
-- Where neither DSN sets time_zone, both sessions take the server's default and match, which is every deployment known to use this file. Where the workers' DSN sets time_zone and
-- the migration's does not (or the reverse), every schedule's next_run_at and last_run_at is silently moved by the difference: give the migration connection the workers' time_zone
-- first. This file does not refuse in that case, because it cannot tell which side is right, and a refusal would also block the operator who is. docs/operations/ says the same.
--
-- NOT IN-PLACE, MEASURED: ALGORITHM=INPLACE is refused (error 1845), so this asks for COPY, LOCK=SHARED outright: reads continue, writers wait for the whole copy. 200,000 rows
-- took 1.6 s on MySQL 8.0.46. The table holds one row per schedule. Run it with workers stopped, as every migration here is.
--
-- MUST BE SAFE TO RUN TWICE (see 004): one ALTER for both columns, so it is atomic, and the guard asks information_schema first; a run that stopped before it converges when run again.
DROP PROCEDURE IF EXISTS cleat_migrate_015_schedule_times;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_015_schedule_times()
BEGIN
    IF EXISTS (
        SELECT 1 FROM information_schema.COLUMNS
         WHERE TABLE_SCHEMA = DATABASE()
           AND TABLE_NAME   = 'workflow_schedules'
           AND COLUMN_NAME  = 'next_run_at'
           AND DATA_TYPE    = 'timestamp'
    ) THEN
        ALTER TABLE workflow_schedules
            MODIFY next_run_at datetime(6) NOT NULL DEFAULT (UTC_TIMESTAMP(6)),
            MODIFY last_run_at datetime(6) NULL DEFAULT NULL,
            ALGORITHM=COPY, LOCK=SHARED;
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_015_schedule_times();
DROP PROCEDURE cleat_migrate_015_schedule_times;
