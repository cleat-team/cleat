-- cleat migration 015: the change feed's switch refuses a missing meta row (cleat#4553, design docs/design/change-feed.md).
--
-- Migration 014's admin.change_feed_enable and admin.change_feed_disable read the new epoch back with `EXECUTE 'UPDATE change_feed_meta ... RETURNING epoch' INTO v_epoch`
-- (READ, 014). An UPDATE that matches no row is not an error in PL/pgSQL. If the one-row change_feed_meta has been emptied, a call therefore TRUNCATEs the three feed tables,
-- commits, and returns NULL with no epoch changed, and every consumer's cursor then stays valid against a feed that has lost its rows. Nothing in the schema creates that
-- state, so this is defence in depth. Both functions are redeclared here so that the call raises instead, and the raise rolls back the TRUNCATE that ran earlier in the body.
--
-- THE CHECK IS GET DIAGNOSTICS ... ROW_COUNT, NOT `IF NOT FOUND`. MEASURED 2026-12-01 on PostgreSQL 16.14, in a scratch DO block with an empty table e:
--   PERFORM 1; EXECUTE 'UPDATE e SET x = x RETURNING x' INTO v;   -> found=t row_count=0     (FOUND is not changed by EXECUTE; it still holds PERFORM 1's true)
--   one row, then the same EXECUTE                                  -> found=t row_count=1
--   PERFORM 1 WHERE false; then the EXECUTE on one row              -> found=f row_count=1     (FOUND is whatever the statement before the EXECUTE left)
-- so `IF NOT FOUND` would not fire on the path the function takes, and ROW_COUNT is the number that EXECUTE does set. The raise is MEASURED by
-- TestTheChangeFeedSwitchRefusesAMissingMetaRow (engine/the_change_feed_switch_refuses_a_missing_meta_row_test.go).
--
-- Migration 014 is on develop only and no release contains it. READ 2026-12-01:
--   c=$(git log --diff-filter=A --format=%H origin/develop -- migrations/postgres/014_the_change_feed_tables_exist_and_are_off.sql); git tag --contains $c; git branch -r --contains $c
-- printed no tag, and only origin/HEAD -> origin/develop, origin/develop, one fix branch and merge-queue branches. So 014 is not edited and this file is a new migration only because an
-- applied database records a file's checksum, not because a release shipped it.
--
-- A comment in 014, in admin.grant_core_tables_to_tenant_role, says "A trigger the next slice adds runs as the role that wrote the run, so every such role needs these; without them a tenant
-- role created after this migration could not write a run". It described code that did not exist yet and carried no label. Its label is INFERRED, from the trigger function's
-- SECURITY INVOKER and its reads in migration 016, and refined: a writing role needs SELECT on change_feed_meta whenever it fires a trigger, and INSERT, SELECT and UPDATE on the
-- feed's tables and USAGE on its sequence only when the switch is on. MEASURED by TestATenantRoleNeedsTheFeedGrantsToWriteARunOnceTheTriggersExist (engine/a_tenant_role_needs_the_feed_grants_test.go).
--
-- Idempotent (CREATE OR REPLACE). No superuser needed.

CREATE OR REPLACE FUNCTION admin.change_feed_enable(p_schema text) RETURNS uuid
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog
    AS $_$
DECLARE
    v_epoch uuid;
    v_rows  bigint;
BEGIN
    IF p_schema IS NULL OR p_schema = '' THEN
        RAISE EXCEPTION 'admin.change_feed_enable: p_schema is required -- it names the schema holding this deployment''s cleat tables';
    END IF;
    IF to_regclass(format('%I.change_feed_meta', p_schema)) IS NULL THEN
        RAISE EXCEPTION 'admin.change_feed_enable: %.change_feed_meta does not exist. Either p_schema is wrong or this deployment is not fully migrated', p_schema;
    END IF;

    -- Waits for every holder of the shared side (a writer that may emit). 1668047718 is 0x636c6366, "clcf".
    PERFORM pg_catalog.pg_advisory_xact_lock(1668047718, pg_catalog.hashtext(p_schema));

    -- TRUNCATE, not DELETE: see the file header. CONTINUE IDENTITY keeps seq from restarting.
    EXECUTE format('TRUNCATE %1$I.workflow_changes, %1$I.workflow_change_heads, %1$I.workflow_change_marks CONTINUE IDENTITY', p_schema);

    EXECUTE format('UPDATE %I.change_feed_meta SET enabled = true, epoch = gen_random_uuid(), changed_at = now() RETURNING epoch', p_schema)
        INTO v_epoch;
    GET DIAGNOSTICS v_rows = ROW_COUNT;
    IF v_rows = 0 THEN
        RAISE EXCEPTION 'admin.change_feed_enable: %.change_feed_meta holds no row, so there is no epoch to change. Nothing was emptied (this call is rolled back). Restore it with INSERT INTO %.change_feed_meta (id) VALUES (true)', p_schema, p_schema
            USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    RETURN v_epoch;
END;
$_$;

REVOKE ALL ON FUNCTION admin.change_feed_enable(p_schema text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION admin.change_feed_enable(p_schema text) TO cleat_app;

CREATE OR REPLACE FUNCTION admin.change_feed_disable(p_schema text) RETURNS uuid
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog
    AS $_$
DECLARE
    v_epoch uuid;
    v_rows  bigint;
BEGIN
    IF p_schema IS NULL OR p_schema = '' THEN
        RAISE EXCEPTION 'admin.change_feed_disable: p_schema is required -- it names the schema holding this deployment''s cleat tables';
    END IF;
    IF to_regclass(format('%I.change_feed_meta', p_schema)) IS NULL THEN
        RAISE EXCEPTION 'admin.change_feed_disable: %.change_feed_meta does not exist. Either p_schema is wrong or this deployment is not fully migrated', p_schema;
    END IF;

    -- Waits for every holder of the shared side (a writer that may emit). 1668047718 is 0x636c6366, "clcf".
    PERFORM pg_catalog.pg_advisory_xact_lock(1668047718, pg_catalog.hashtext(p_schema));

    -- TRUNCATE, not DELETE: see the file header. CONTINUE IDENTITY keeps seq from restarting.
    EXECUTE format('TRUNCATE %1$I.workflow_changes, %1$I.workflow_change_heads, %1$I.workflow_change_marks CONTINUE IDENTITY', p_schema);

    EXECUTE format('UPDATE %I.change_feed_meta SET enabled = false, epoch = gen_random_uuid(), changed_at = now() RETURNING epoch', p_schema)
        INTO v_epoch;
    GET DIAGNOSTICS v_rows = ROW_COUNT;
    IF v_rows = 0 THEN
        RAISE EXCEPTION 'admin.change_feed_disable: %.change_feed_meta holds no row, so there is no epoch to change. Nothing was emptied (this call is rolled back). Restore it with INSERT INTO %.change_feed_meta (id) VALUES (true)', p_schema, p_schema
            USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
    RETURN v_epoch;
END;
$_$;

REVOKE ALL ON FUNCTION admin.change_feed_disable(p_schema text) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION admin.change_feed_disable(p_schema text) TO cleat_app;
