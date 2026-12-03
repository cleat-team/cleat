-- cleat migration 017: the change feed's retention setter and its epoch reset (cleat#4553, slice 3b, design docs/design/change-feed.md sections 4 and 6).
--
-- Adds two operator functions, both SECURITY DEFINER with a pinned search_path, in the style of 014 and 015:
--   admin.change_feed_set_retention(p_schema, p_retention) RETURNS interval   sets how long the sweeper keeps a row, returns the stored value
--   admin.change_feed_reset_epoch(p_schema)                RETURNS uuid        new epoch, empties the three feed tables, leaves the switch as it was
--
-- WHY EACH IS A FUNCTION. READ, 014: cleat_app has INSERT, UPDATE, DELETE and TRUNCATE on change_feed_meta revoked, and TestTheChangeFeedSwitchIsAnOperatorAction asserts 42501 on a direct UPDATE.
-- The switch's state, its epoch and now its retention are therefore changed only through functions the operator calls.
--
-- THE RETENTION IS CHECKED HERE FIRST. The table's ck_change_feed_meta_retention (014) refuses a non-positive value with 23514. The function's own check is the same expression,
-- NOT (p_retention > interval '0'), and runs before the UPDATE, so it fires first and a caller sees one message with SQLSTATE 22023; the table's check is the second line of defence.
-- It also refuses a value the sweeper could not use: the sweep computes now() - retention, and that overflows timestamptz for a huge interval (22008 'timestamp out of range'; the
-- migration's author ran SELECT now() - interval '10000 years' on PostgreSQL 16 on 2026-12-03 and read that error).
--
-- NO SWITCH LOCK IN set_retention. A retention change affects no writer: READ, 016, the trigger reads only change_feed_meta.enabled under the shared lock, and the sweeper reads retention
-- once, inside its own transaction. A sweep already running keeps the value it read; the next sweep uses the new one. set_retention changes neither epoch, enabled, nor changed_at
-- (changed_at records the switch and the epoch, not the retention).
--
-- A DAY IS A CALENDAR DAY. A retention written in days is stored as days, and now() - interval '7 days' under a time zone with daylight saving is not always 168 hours. The column's
-- default is already '7 days' (READ, 014), so this is the existing unit.
--
-- reset_epoch TAKES THE SWITCH'S EXCLUSIVE LOCK, as enable and disable do, and in one transaction empties workflow_change_marks, workflow_changes and workflow_change_heads and sets a new
-- epoch. Design section 4: a restored dump carries the old cluster's xid space, so a stale mark would answer 410 to every poll, and a head's last_xact could equal a new transaction's xid.
-- Unlike enable and disable it does not assign enabled.
--
-- THE HEADS ARE TRUNCATED, NOT UPDATED to last_xact = NULL as design section 4 words it. READ, 014: workflow_change_heads is FORCE ROW LEVEL SECURITY with the policy
-- tenant_id = cleat.assert_tenant_set(), and that function raises when cleat.tenant_id is unset. So UPDATE workflow_change_heads in a definer body owned by a non-superuser either
-- raises or clears only one tenant's heads; TRUNCATE is not subject to row-level security, and 014 gives this as the reason the switch truncates. Consumers lose nothing: after an epoch
-- change every cursor answers 410 and the resync replaces the projection and seeds every run at change_seq 0 (design section 6), and a truncated head restarts at change_seq 1.
-- The cost is that last_state_hmac goes with the heads, so the first write of an unchanged sealed state for a run emits one more row, never a lost one. The non-superuser claim is
-- MEASURED by the extension of TestTheMigrationSetAppliesWithoutASuperuser (engine/the_migration_set_applies_without_a_superuser_test.go).
--
-- Idempotent (CREATE OR REPLACE). No superuser needed.

CREATE OR REPLACE FUNCTION admin.change_feed_set_retention(p_schema text, p_retention interval) RETURNS interval
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog
    AS $_$
DECLARE
    v_ret  interval;
    v_rows bigint;
BEGIN
    IF p_schema IS NULL OR p_schema = '' THEN
        RAISE EXCEPTION 'admin.change_feed_set_retention: p_schema is required -- it names the schema holding this deployment''s cleat tables';
    END IF;
    IF to_regclass(format('%I.change_feed_meta', p_schema)) IS NULL THEN
        RAISE EXCEPTION 'admin.change_feed_set_retention: %.change_feed_meta does not exist. Either p_schema is wrong or this deployment is not fully migrated', p_schema;
    END IF;

    -- The same expression as ck_change_feed_meta_retention, so the function and the table cannot disagree about a mixed-sign interval.
    IF p_retention IS NULL OR NOT (p_retention > interval '0') THEN
        RAISE EXCEPTION 'admin.change_feed_set_retention: the retention must be a positive interval, and % is not', coalesce(p_retention::text, 'NULL')
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    BEGIN
        PERFORM pg_catalog.now() - p_retention;
    EXCEPTION WHEN datetime_field_overflow THEN
        RAISE EXCEPTION 'admin.change_feed_set_retention: the retention % is too large: the sweep computes now() - retention, which is out of range', p_retention::text
            USING ERRCODE = 'invalid_parameter_value';
    END;

    EXECUTE format('UPDATE %I.change_feed_meta SET retention = $1 RETURNING retention', p_schema)
        INTO v_ret USING p_retention;
    GET DIAGNOSTICS v_rows = ROW_COUNT;
    IF v_rows = 0 THEN
        RAISE EXCEPTION 'admin.change_feed_set_retention: %.change_feed_meta holds no row, so there is no retention to change. Restore it with INSERT INTO %.change_feed_meta (id) VALUES (true)', p_schema, p_schema
            USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    RETURN v_ret;
END;
$_$;

REVOKE ALL ON FUNCTION admin.change_feed_set_retention(p_schema text, p_retention interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION admin.change_feed_set_retention(p_schema text, p_retention interval) TO cleat_app;

CREATE OR REPLACE FUNCTION admin.change_feed_reset_epoch(p_schema text) RETURNS uuid
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog
    AS $_$
DECLARE
    v_epoch uuid;
    v_rows  bigint;
BEGIN
    IF p_schema IS NULL OR p_schema = '' THEN
        RAISE EXCEPTION 'admin.change_feed_reset_epoch: p_schema is required -- it names the schema holding this deployment''s cleat tables';
    END IF;
    IF to_regclass(format('%I.change_feed_meta', p_schema)) IS NULL THEN
        RAISE EXCEPTION 'admin.change_feed_reset_epoch: %.change_feed_meta does not exist. Either p_schema is wrong or this deployment is not fully migrated', p_schema;
    END IF;

    -- Waits for every holder of the shared side (a writer that may emit). 1668047718 is 0x636c6366, "clcf".
    PERFORM pg_catalog.pg_advisory_xact_lock(1668047718, pg_catalog.hashtext(p_schema));

    -- TRUNCATE, not DELETE or UPDATE: see the file header. CONTINUE IDENTITY keeps seq from restarting.
    EXECUTE format('TRUNCATE %1$I.workflow_changes, %1$I.workflow_change_heads, %1$I.workflow_change_marks CONTINUE IDENTITY', p_schema);

    -- enabled is not assigned: a reset changes the epoch and the rows, never the switch.
    EXECUTE format('UPDATE %I.change_feed_meta SET epoch = gen_random_uuid(), changed_at = now() RETURNING epoch', p_schema)
        INTO v_epoch;
    GET DIAGNOSTICS v_rows = ROW_COUNT;
    IF v_rows = 0 THEN
        RAISE EXCEPTION 'admin.change_feed_reset_epoch: %.change_feed_meta holds no row, so there is no epoch to change. Nothing was emptied (this call is rolled back). Restore it with INSERT INTO %.change_feed_meta (id) VALUES (true)', p_schema, p_schema
            USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    RETURN v_epoch;
END;
$_$;

REVOKE ALL ON FUNCTION admin.change_feed_reset_epoch(p_schema text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION admin.change_feed_reset_epoch(p_schema text) TO cleat_app;
