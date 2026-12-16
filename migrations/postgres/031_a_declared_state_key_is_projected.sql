ALTER TABLE workflow_defs ADD COLUMN IF NOT EXISTS sortable_state_keys text[] COLLATE "C";

CREATE OR REPLACE FUNCTION state_sort_declaration_immutable() RETURNS trigger
    LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    RAISE EXCEPTION USING ERRCODE = '55000', MESSAGE = 'cleat: sortable state keys are immutable for a workflow version';
END;
$$;

CREATE OR REPLACE TRIGGER workflow_def_state_sort_declaration_immutable
    BEFORE UPDATE ON workflow_defs FOR EACH ROW
    WHEN (OLD.sortable_state_keys IS DISTINCT FROM NEW.sortable_state_keys)
    EXECUTE FUNCTION state_sort_declaration_immutable();

-- The run identifier uses the same database collation as workflow_instances.id.
CREATE TABLE IF NOT EXISTS workflow_state_sort (
    tenant_id uuid NOT NULL,
    run_id text NOT NULL REFERENCES workflow_instances(id) ON DELETE CASCADE,
    state_key text COLLATE "C" NOT NULL,
    sort_bytes bytea NOT NULL,
    PRIMARY KEY (run_id, state_key)
);
CREATE INDEX IF NOT EXISTS ix_workflow_state_sort_order ON workflow_state_sort (tenant_id, state_key, sort_bytes, run_id);
ALTER TABLE workflow_state_sort ENABLE ROW LEVEL SECURITY;
ALTER TABLE workflow_state_sort FORCE ROW LEVEL SECURITY;
DROP POLICY IF EXISTS tenant_isolation_workflow_state_sort ON workflow_state_sort;
CREATE POLICY tenant_isolation_workflow_state_sort ON workflow_state_sort
    USING (tenant_id = cleat.assert_tenant_set());

CREATE OR REPLACE FUNCTION state_sort_project() RETURNS trigger
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
    declaration text[];
    keys text[];
    values_bytes bytea[];
    sealed boolean;
    definition_changed boolean := false;
BEGIN
    IF TG_OP = 'UPDATE' THEN
        definition_changed := OLD.def_name IS DISTINCT FROM NEW.def_name
                           OR OLD.def_version IS DISTINCT FROM NEW.def_version;
    END IF;

    EXECUTE format('SELECT sortable_state_keys FROM %I.workflow_defs
                    WHERE tenant_id = $1 AND name = $2 AND version = $3', TG_TABLE_SCHEMA)
        INTO declaration USING NEW.tenant_id, NEW.def_name, NEW.def_version;
    IF declaration IS NULL AND NOT definition_changed THEN
        RETURN NEW;
    END IF;

    IF octet_length(NEW.id) <= 1024 AND jsonb_typeof(NEW.query_state) = 'object' THEN
        SELECT array_agg(k ORDER BY k COLLATE "C"),
               array_agg(trim(trailing decode('00', 'hex') FROM
                   substring(convert_to(left(NEW.query_state ->> k, 1024), 'UTF8') FROM 1 FOR 512))
                   ORDER BY k COLLATE "C")
          INTO keys, values_bytes
          FROM unnest(declaration) AS declared(k)
         WHERE jsonb_typeof(NEW.query_state -> k) = 'string';
    END IF;

    IF keys IS NOT NULL THEN
        IF current_setting('transaction_isolation') IN ('repeatable read', 'serializable') THEN
            RAISE EXCEPTION USING ERRCODE = '55000',
                MESSAGE = 'cleat: a state-sort projection is written only at READ COMMITTED (this transaction is ' ||
                           current_setting('transaction_isolation') || ')';
        END IF;
        -- Acquire the lock before taking the marker query's fresh snapshot.
        EXECUTE format('LOCK TABLE %I.workflow_state_sort IN ROW EXCLUSIVE MODE', TG_TABLE_SCHEMA);
        EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I.payload_encryption_ever_enabled)', TG_TABLE_SCHEMA)
            INTO sealed;
        IF sealed THEN
            keys := NULL;
        END IF;
    END IF;

    EXECUTE format('DELETE FROM %I.workflow_state_sort
                    WHERE tenant_id = $1 AND run_id = $2
                      AND NOT (state_key = ANY(coalesce($3, ARRAY[]::text[])))', TG_TABLE_SCHEMA)
        USING NEW.tenant_id, NEW.id, keys;

    IF keys IS NOT NULL THEN
        EXECUTE format('INSERT INTO %I.workflow_state_sort AS existing (tenant_id, run_id, state_key, sort_bytes)
                        SELECT $1, $2, pairs.state_key, pairs.sort_bytes
                        FROM unnest($3, $4) AS pairs(state_key, sort_bytes)
                        WHERE NOT EXISTS (
                            SELECT 1 FROM %I.workflow_state_sort AS prior
                            WHERE prior.run_id = $2 AND prior.state_key = pairs.state_key
                              AND prior.sort_bytes = pairs.sort_bytes
                        )
                        ON CONFLICT (run_id, state_key) DO UPDATE SET sort_bytes = excluded.sort_bytes
                        WHERE existing.sort_bytes IS DISTINCT FROM excluded.sort_bytes', TG_TABLE_SCHEMA, TG_TABLE_SCHEMA)
            USING NEW.tenant_id, NEW.id, keys, values_bytes;
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE TRIGGER workflow_payload_state_sort_insert
    AFTER INSERT ON workflow_payloads FOR EACH ROW
    WHEN (NEW.query_state IS NOT NULL AND NEW.query_state <> '{}'::jsonb)
    EXECUTE FUNCTION state_sort_project();

CREATE OR REPLACE TRIGGER workflow_payload_state_sort_update
    AFTER UPDATE OF query_state, def_name, def_version ON workflow_payloads FOR EACH ROW
    WHEN (OLD.query_state IS DISTINCT FROM NEW.query_state
       OR OLD.def_name IS DISTINCT FROM NEW.def_name
       OR OLD.def_version IS DISTINCT FROM NEW.def_version)
    EXECUTE FUNCTION state_sort_project();

CREATE OR REPLACE FUNCTION state_sort_clear_on_seal() RETURNS trigger
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog AS $$
BEGIN
    PERFORM set_config('lock_timeout', '10s', true);
    EXECUTE format('TRUNCATE %I.workflow_state_sort', TG_TABLE_SCHEMA);
    RETURN NEW;
END;
$$;

CREATE OR REPLACE TRIGGER payload_encryption_marked_clears_state_sort
    AFTER INSERT ON payload_encryption_ever_enabled FOR EACH ROW
    EXECUTE FUNCTION state_sort_clear_on_seal();

REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON workflow_state_sort FROM PUBLIC, cleat_app;
REVOKE ALL ON FUNCTION state_sort_project(), state_sort_clear_on_seal() FROM PUBLIC, cleat_app;
REVOKE UPDATE, DELETE, TRUNCATE ON payload_encryption_ever_enabled FROM PUBLIC, cleat_app;
GRANT SELECT ON workflow_state_sort TO cleat_app, cleat_tenant_00000000_0000_0000_0000_000000000000;

-- Tenant deploys read the tracking record when the migration runner owns the
-- schema. Raw SQL bootstrap has no tracking table.
DO $$
DECLARE
    v_role text;
    tracks_migrations boolean := to_regclass(format('%I.schema_migrations', current_schema())) IS NOT NULL;
BEGIN
    IF tracks_migrations THEN
        GRANT SELECT ON schema_migrations TO cleat_tenant_00000000_0000_0000_0000_000000000000;
    END IF;
    FOR v_role IN SELECT role_name FROM admin.tenant_roles LOOP
        IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = v_role) THEN
            EXECUTE format('GRANT SELECT ON %I.workflow_state_sort TO %I', current_schema(), v_role);
            IF tracks_migrations THEN
                EXECUTE format('GRANT SELECT ON %I.schema_migrations TO %I', current_schema(), v_role);
            END IF;
        END IF;
    END LOOP;
END;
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
    EXECUTE format('GRANT SELECT ON %I.workflow_state_sort TO %I', current_schema(), p_role_name);
    IF to_regclass(format('%I.schema_migrations', current_schema())) IS NOT NULL THEN
        EXECUTE format('GRANT SELECT ON %I.schema_migrations TO %I', current_schema(), p_role_name);
    END IF;
    EXECUTE format('GRANT USAGE ON ALL SEQUENCES IN SCHEMA %I TO %I', current_schema(), p_role_name);
END;
$$;

REVOKE ALL ON FUNCTION admin.grant_core_tables_to_tenant_role(p_role_name text) FROM PUBLIC;
GRANT ALL ON FUNCTION admin.grant_core_tables_to_tenant_role(p_role_name text) TO cleat_app;
