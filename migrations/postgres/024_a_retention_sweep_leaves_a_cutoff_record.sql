-- READ: operator cutoff records; the grant and drop routines below extend the newest definitions in postgres/014.
CREATE TABLE IF NOT EXISTS workflow_retention_sweeps (
 tenant_id uuid NOT NULL,
 arm text NOT NULL CHECK (arm IN ('events', 'completed', 'dead_lettered')),
 cutoff timestamptz NOT NULL,
 swept_at timestamptz NOT NULL,
 rows_deleted bigint,
 rows_cleared bigint,
 PRIMARY KEY (tenant_id, arm)
);
ALTER TABLE ONLY workflow_retention_sweeps FORCE ROW LEVEL SECURITY;
ALTER TABLE workflow_retention_sweeps ENABLE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_workflow_retention_sweeps ON workflow_retention_sweeps;
CREATE POLICY tenant_isolation_workflow_retention_sweeps ON workflow_retention_sweeps
 USING ((tenant_id = cleat.assert_tenant_set()));
GRANT SELECT, INSERT, UPDATE, DELETE ON workflow_retention_sweeps TO cleat_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON workflow_retention_sweeps TO cleat_tenant_00000000_0000_0000_0000_000000000000;
DO $$
DECLARE v_role text;
BEGIN
 FOR v_role IN SELECT role_name FROM admin.tenant_roles LOOP
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = v_role) THEN
   EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_retention_sweeps TO %I', current_schema(), v_role);
  END IF;
 END LOOP;
END
$$;

CREATE OR REPLACE FUNCTION admin.grant_core_tables_to_tenant_role(p_role_name text) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path FROM CURRENT
    AS $$
BEGIN
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_defs TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_instances TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_leases TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_payloads TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.event_history TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_signals TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_schedules TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_promises TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.idempotency_keys TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.concurrency_keys TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_update_requests TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_tags TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT ON %I.tenant_settings TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.queues TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.queue_holders TO %I', current_schema(), p_role_name);

    -- cleat#1918. The rate-limit counter table; granted beside queue_holders,
    -- its nearest sibling in shape.
    EXECUTE format('GRANT SELECT, INSERT, DELETE ON %I.queue_rate_tokens TO %I', current_schema(), p_role_name);

    -- cleat#3540. A workflow_defs read joins library.members, so a role that can
    -- read the one needs to read the other; the library tables are read-only here.
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.tenant_library_installs TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT USAGE ON SCHEMA library TO %I', p_role_name);
    EXECUTE format('GRANT SELECT ON library.members, library.bundles, library.bundle_members TO %I', p_role_name);

    -- cleat#4553. The change feed's tables, and its settings read-only. A trigger the
    -- next slice adds runs as the role that wrote the run, so every such role needs
    -- these; without them a tenant role created after this migration could not write a run.
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_changes TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_change_heads TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_change_marks TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT SELECT ON %I.change_feed_meta TO %I', current_schema(), p_role_name);

    EXECUTE format('GRANT SELECT, INSERT, UPDATE, DELETE ON %I.workflow_retention_sweeps TO %I', current_schema(), p_role_name);
    EXECUTE format('GRANT USAGE ON ALL SEQUENCES IN SCHEMA %I TO %I', current_schema(), p_role_name);
END;
$$;

REVOKE ALL ON FUNCTION admin.grant_core_tables_to_tenant_role(p_role_name text) FROM PUBLIC;
GRANT ALL ON FUNCTION admin.grant_core_tables_to_tenant_role(p_role_name text) TO cleat_app;

CREATE OR REPLACE FUNCTION admin.drop_tenant(p_tenant_id uuid, p_schema text) RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog
    AS $_$
DECLARE
    v_role_name TEXT;
    v_schema_name TEXT;
    v_plugin_table RECORD;
    v_deleted BIGINT;
    v_core_table TEXT;
BEGIN
    IF p_schema IS NULL OR p_schema = '' THEN
        RAISE EXCEPTION 'admin.drop_tenant: p_schema is required -- it names the schema holding this deployment''s cleat tables, and must match the --schema cleat-worker was started with. Passing it is what stops the DELETEs resolving through the caller''s search_path (cleat#1363)';
    END IF;

    IF p_tenant_id = '00000000-0000-0000-0000-000000000000' THEN
        RAISE EXCEPTION 'admin.drop_tenant: refusing to delete the default tenant (00000000-0000-0000-0000-000000000000) -- it is shared by every single-tenant deployment and by workflow_defs/plugin_defs, which are not tenant-owned data';
    END IF;

    IF to_regnamespace(p_schema) IS NULL THEN
        RAISE EXCEPTION 'admin.drop_tenant: schema % does not exist. Deleting nothing and reporting success is the failure this function was fixed to stop, so it refuses instead', p_schema;
    END IF;

    -- Makes every DELETE below correct regardless of whether the owning or
    -- executing role is a superuser.
    PERFORM set_config('cleat.tenant_id', p_tenant_id::text, true);

    v_schema_name := 'tenant_' || replace(p_tenant_id::text, '-', '_');
    v_role_name := 'cleat_tenant_' || replace(p_tenant_id::text, '-', '_');

    -- The seven core tables, in dependency order, each schema-qualified from
    -- p_schema. The order is 066's and is load bearing:
    --
    --   event_history       no FK/CASCADE back to workflow_instances (dropped
    --                       deliberately by 003_procedures.sql), so it must go
    --                       first or it is orphaned.
    --   workflow_instances  cascades workflow_signals, workflow_promises,
    --                       concurrency_keys and workflow_update_requests via
    --                       real ON DELETE CASCADE FKs.
    --   workflow_schedules  no FK to workflow_instances; own tenant_id.
    --   workflow_tags       FK to workflow_defs (NO ACTION), own tenant_id.
    --   workflow_routing    as workflow_tags.
    --   idempotency_keys    own tenant_id (010); result/error_msg hold a
    --                       workflow's actual output.
    --   workflow_defs       LAST of the seven: workflow_instances carries an FK
    --                       to it (NO ACTION), so it cannot be deleted while an
    --                       instance references it. By here there are none.
    --
    -- plugin_defs is deliberately absent: it has no tenant_id column at all
    -- (PRIMARY KEY (name, version)) and is genuinely shared.
    FOREACH v_core_table IN ARRAY ARRAY[
        'event_history',
        'workflow_instances',
        'workflow_schedules',
        'workflow_tags',
        'workflow_routing',
        'idempotency_keys',
        -- cleat#1644. Both carry tenant_id since 056 and neither has a foreign
        -- key to anything, so nothing cascaded them either: a dropped tenant's
        -- memory profile -- the names of the workflows it ran and how much
        -- memory each used -- survived indefinitely. Position in this array is
        -- free for exactly that reason; they are here rather than at the end so
        -- that workflow_defs stays visibly last.
        'workflow_memory_samples',
        'workflow_memory_stats',
        -- cleat#3540. Tenant-keyed, no foreign key to or from anything, so nothing
        -- cascades it: a dropped tenant's record of which library it had installed
        -- would survive. library.members and the other library tables are NOT here:
        -- they have no tenant_id and are shared by every tenant.
        'tenant_library_installs',
        -- cleat#4553. The change feed's rows. No foreign key reaches them, so nothing
        -- cascades: a feed row outlives its run by design. They come AFTER
        -- workflow_instances, so a tombstone that delete emits (once a trigger
        -- exists) is deleted too, and a dropped tenant leaves none (design Q15).
        -- cleat.tenant_id is already set above, so the RLS-checked DELETEs pass. No
        -- flag suppresses the tombstones, and none is wanted.
        'workflow_changes',
        'workflow_change_heads',
        'workflow_change_marks',
        'workflow_retention_sweeps',
        'workflow_defs'
    ] LOOP
        IF to_regclass(format('%I.%I', p_schema, v_core_table)) IS NULL THEN
            RAISE EXCEPTION 'admin.drop_tenant: %.% does not exist. Either p_schema is wrong or this deployment is not fully migrated; either way, continuing would delete some of this tenant''s data and report success', p_schema, v_core_table;
        END IF;
        EXECUTE format('DELETE FROM %I.%I WHERE tenant_id = $1', p_schema, v_core_table)
            USING p_tenant_id;
        GET DIAGNOSTICS v_deleted = ROW_COUNT;
        RAISE DEBUG 'admin.drop_tenant: deleted % row(s) from %.%',
            v_deleted, p_schema, v_core_table;
    END LOOP;

    -- cleat#1289. Every table a plugin declared TenantScoped, which is the same
    -- declaration that gave it a row-level security policy. Schema-qualified
    -- from the registry, which is where a plugin table's schema is recorded --
    -- NOT from p_schema, because a plugin table need not live in the same
    -- schema as the core tables.
    FOR v_plugin_table IN
        SELECT schema_name, table_name
        FROM admin.plugin_tables
        WHERE tenant_scoped
        ORDER BY schema_name, table_name
    LOOP
        -- A registry row can outlive its table: a plugin is removed from the
        -- build, or its migration is reversed, and nothing deletes the row.
        -- Without this guard the first such row makes admin.drop_tenant raise
        -- and TENANT DELETION STOPS WORKING ENTIRELY, for every tenant.
        --
        -- A warning rather than silence, because the other reading of a missing
        -- table is a registration that recorded the wrong schema -- in which
        -- case rows DO survive, and the skip is the only evidence.
        IF to_regclass(format('%I.%I', v_plugin_table.schema_name,
                              v_plugin_table.table_name)) IS NULL THEN
            RAISE WARNING 'admin.drop_tenant: admin.plugin_tables names %.%, which does not exist -- skipping. If that table does exist under another schema, this tenant''s rows in it are NOT deleted.',
                v_plugin_table.schema_name, v_plugin_table.table_name;
            CONTINUE;
        END IF;

        EXECUTE format('DELETE FROM %I.%I WHERE tenant_id = $1',
                       v_plugin_table.schema_name, v_plugin_table.table_name)
            USING p_tenant_id;
        GET DIAGNOSTICS v_deleted = ROW_COUNT;
        RAISE DEBUG 'admin.drop_tenant: deleted % row(s) from %.%',
            v_deleted, v_plugin_table.schema_name, v_plugin_table.table_name;
    END LOOP;

    -- Must precede the admin.tenants delete: admin.tenant_api_keys' FK to
    -- admin.tenants has no ON DELETE clause (NO ACTION), so deleting
    -- admin.tenants first fails for any tenant that ever had a key issued.
    DELETE FROM admin.tenant_api_keys WHERE tenant_id = p_tenant_id;

    -- DROP ROLE refuses to drop a role that still holds privileges anywhere,
    -- and that error aborts the whole function -- rolling back every DELETE
    -- above with it, since a single CALL is one transaction. DROP OWNED BY
    -- strips the grants first. Guarded on existence because DROP OWNED BY has
    -- no IF EXISTS form and the role may legitimately not exist (single-tenant
    -- mode warns and skips role creation).
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = v_role_name) THEN
        EXECUTE format('DROP OWNED BY %I', v_role_name);
    END IF;
    EXECUTE format('DROP SCHEMA IF EXISTS %I CASCADE', v_schema_name);
    EXECUTE format('DROP ROLE IF EXISTS %I', v_role_name);

    DELETE FROM admin.tenant_roles WHERE tenant_id = p_tenant_id;
    DELETE FROM admin.tenants WHERE tenant_id = p_tenant_id;
END;
$_$;

REVOKE ALL ON FUNCTION admin.drop_tenant(p_tenant_id uuid, p_schema text) FROM PUBLIC;
GRANT ALL ON FUNCTION admin.drop_tenant(p_tenant_id uuid, p_schema text) TO cleat_app;
