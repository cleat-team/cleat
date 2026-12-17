-- cleat#5116: current permit evidence and permanent lineage vetoes have
-- separate writers and lifetimes. The platform binds and serializes permits.
CREATE TABLE IF NOT EXISTS admin.schedule_coverage_state (
    deployment_id uuid NOT NULL,
    engine_lineage_id uuid NOT NULL,
    destination_incarnation_id uuid NOT NULL,
    generation_id uuid NOT NULL,
    PRIMARY KEY (deployment_id, engine_lineage_id)
);

CREATE TABLE IF NOT EXISTS admin.schedule_coverage_marks (
    engine_lineage_id uuid NOT NULL,
    event_id uuid NOT NULL,
    is_sharded boolean NOT NULL,
    is_split boolean NOT NULL,
    affected_engine_lineage_ids jsonb NOT NULL,
    destination_ids jsonb NOT NULL,
    scheduler_destination_id uuid,
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    PRIMARY KEY (engine_lineage_id, event_id),
    CHECK (is_sharded OR is_split),
    CHECK (is_split = (scheduler_destination_id IS NOT NULL)),
    CHECK (jsonb_typeof(affected_engine_lineage_ids) = 'array' AND affected_engine_lineage_ids <> '[]'::jsonb),
    CHECK (jsonb_typeof(destination_ids) = 'array' AND destination_ids <> '[]'::jsonb)
);

-- Roles are shared across databases, including concurrent migration runs.
DO $$
BEGIN
    CREATE ROLE cleat_coverage_publisher NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
END $$;

DO $$
BEGIN
    CREATE ROLE cleat_coverage_mark_writer NOLOGIN;
EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
END $$;

CREATE OR REPLACE FUNCTION admin.record_schedule_coverage_mark(
    p_engine_lineage_id uuid, p_event_id uuid, p_is_sharded boolean, p_is_split boolean,
    p_affected_engine_lineage_ids jsonb, p_destination_ids jsonb, p_scheduler_destination_id uuid
) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, pg_temp
AS $$
BEGIN
    INSERT INTO admin.schedule_coverage_marks (
        engine_lineage_id, event_id, is_sharded, is_split,
        affected_engine_lineage_ids, destination_ids, scheduler_destination_id
    ) VALUES (
        p_engine_lineage_id, p_event_id, p_is_sharded, p_is_split,
        p_affected_engine_lineage_ids, p_destination_ids, p_scheduler_destination_id
    ) ON CONFLICT (engine_lineage_id, event_id) DO NOTHING;
    IF FOUND THEN
        RETURN;
    END IF;

    -- This separate statement sees the committed winner under READ COMMITTED.
    IF NOT EXISTS (
        SELECT 1 FROM admin.schedule_coverage_marks
        WHERE engine_lineage_id = p_engine_lineage_id AND event_id = p_event_id
          AND is_sharded = p_is_sharded AND is_split = p_is_split
          AND affected_engine_lineage_ids = p_affected_engine_lineage_ids
          AND destination_ids = p_destination_ids
          AND scheduler_destination_id IS NOT DISTINCT FROM p_scheduler_destination_id
    ) THEN
        RAISE EXCEPTION 'schedule coverage mark replay has different evidence';
    END IF;
END;
$$;

-- The baseline grants app DML on new tables and app EXECUTE on new functions.
REVOKE ALL ON admin.schedule_coverage_state, admin.schedule_coverage_marks FROM PUBLIC, cleat_app;
GRANT SELECT ON admin.schedule_coverage_state, admin.schedule_coverage_marks TO cleat_app;
GRANT USAGE ON SCHEMA admin TO cleat_coverage_publisher, cleat_coverage_mark_writer;
GRANT SELECT, INSERT, UPDATE, DELETE ON admin.schedule_coverage_state TO cleat_coverage_publisher;
REVOKE ALL ON FUNCTION admin.record_schedule_coverage_mark(uuid, uuid, boolean, boolean, jsonb, jsonb, uuid) FROM PUBLIC, cleat_app;
GRANT EXECUTE ON FUNCTION admin.record_schedule_coverage_mark(uuid, uuid, boolean, boolean, jsonb, jsonb, uuid) TO cleat_coverage_mark_writer;
