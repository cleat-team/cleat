-- cleat#3707 slice S5 (part A): a tenant's read-logging level and retention windows, and the
-- operator's bounds on them. Design: docs/design/tenant-policy-audit-and-retention.md rows 12-17
-- and 19-24. NOTHING READS THESE VALUES YET: S4 reads the read-logging level, S6 reads the
-- retention windows.
--
-- tenant_settings gains seven nullable policy columns. NULL means "no value written", so an
-- upgrade changes no tenant's behaviour:
--   audit_read_logging            text, CHECK in ('all','writes_only')
--   retention_<arm>_days          integer, CHECK > 0 when not NULL
--   retention_<arm>_forever       boolean NOT NULL DEFAULT false
-- where <arm> is events, completed, dead_letter.
--
-- "Keep forever" is a flag beside a nullable number, not the number zero: the days CHECK is > 0
-- and a stored 0 would be a second spelling of "no value". A mutual-exclusion CHECK makes
-- "forever AND a number" unrepresentable, so the four combinations are: unset, forever, N days,
-- and the refused one.
--
-- tenant_policy_bounds is a NEW database-wide, single-row table: the operator's lowest allowed
-- read-logging level and, per retention arm, a floor and a ceiling. It has no tenant_id and no
-- row-level policy. It is seeded `writes_only` on the read floor (the lowest level: seeding
-- `all` would make every tenant resolve to `all` and the tenant's own setting inert, design
-- section 5.2) and NULL on all six retention bounds (no floor, no ceiling: an upgrade changes
-- nothing).
--
-- The application role may READ the bounds and may not write them. The REVOKE is load-bearing:
-- migrations/postgres/001_schema.sql's ALTER DEFAULT PRIVILEGES grants cleat_app
-- SELECT, INSERT, UPDATE, DELETE on every table the migration role creates, so without it the
-- application connection could rewrite the operator's bounds. The only write path is
-- admin.tenant_policy_set_bounds, a SECURITY DEFINER routine the operator calls -- the same
-- shape as change_feed_meta and admin.change_feed_set_retention (014, 017).
--
-- Idempotent: IF NOT EXISTS, DROP CONSTRAINT IF EXISTS + ADD CONSTRAINT (PostgreSQL 16 has no
-- ADD CONSTRAINT IF NOT EXISTS), ON CONFLICT DO NOTHING, CREATE OR REPLACE. No superuser and no
-- cleat_dispatcher role is needed.

ALTER TABLE tenant_settings ADD COLUMN IF NOT EXISTS audit_read_logging text;
ALTER TABLE tenant_settings ADD COLUMN IF NOT EXISTS retention_events_days integer;
ALTER TABLE tenant_settings ADD COLUMN IF NOT EXISTS retention_completed_days integer;
ALTER TABLE tenant_settings ADD COLUMN IF NOT EXISTS retention_dead_letter_days integer;
ALTER TABLE tenant_settings ADD COLUMN IF NOT EXISTS retention_events_forever boolean NOT NULL DEFAULT false;
ALTER TABLE tenant_settings ADD COLUMN IF NOT EXISTS retention_completed_forever boolean NOT NULL DEFAULT false;
ALTER TABLE tenant_settings ADD COLUMN IF NOT EXISTS retention_dead_letter_forever boolean NOT NULL DEFAULT false;

ALTER TABLE tenant_settings DROP CONSTRAINT IF EXISTS ck_tenant_settings_audit_read_logging;
ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_audit_read_logging
    CHECK (audit_read_logging IS NULL OR audit_read_logging IN ('all', 'writes_only'));

ALTER TABLE tenant_settings DROP CONSTRAINT IF EXISTS ck_tenant_settings_ret_events_days_positive;
ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_events_days_positive
    CHECK (retention_events_days IS NULL OR retention_events_days > 0);
ALTER TABLE tenant_settings DROP CONSTRAINT IF EXISTS ck_tenant_settings_ret_events_not_forever_and_days;
ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_events_not_forever_and_days
    CHECK (NOT (retention_events_forever AND retention_events_days IS NOT NULL));

ALTER TABLE tenant_settings DROP CONSTRAINT IF EXISTS ck_tenant_settings_ret_completed_days_positive;
ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_completed_days_positive
    CHECK (retention_completed_days IS NULL OR retention_completed_days > 0);
ALTER TABLE tenant_settings DROP CONSTRAINT IF EXISTS ck_tenant_settings_ret_completed_not_forever_and_days;
ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_completed_not_forever_and_days
    CHECK (NOT (retention_completed_forever AND retention_completed_days IS NOT NULL));

ALTER TABLE tenant_settings DROP CONSTRAINT IF EXISTS ck_tenant_settings_ret_dead_letter_days_positive;
ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_dead_letter_days_positive
    CHECK (retention_dead_letter_days IS NULL OR retention_dead_letter_days > 0);
ALTER TABLE tenant_settings DROP CONSTRAINT IF EXISTS ck_tenant_settings_ret_dead_letter_not_forever_and_days;
ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_dead_letter_not_forever_and_days
    CHECK (NOT (retention_dead_letter_forever AND retention_dead_letter_days IS NOT NULL));

CREATE TABLE IF NOT EXISTS tenant_policy_bounds (
    id boolean NOT NULL DEFAULT true,
    audit_read_floor text NOT NULL DEFAULT 'writes_only',
    retention_events_floor_days integer,
    retention_events_ceiling_days integer,
    retention_completed_floor_days integer,
    retention_completed_ceiling_days integer,
    retention_dead_letter_floor_days integer,
    retention_dead_letter_ceiling_days integer,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT tenant_policy_bounds_pkey PRIMARY KEY (id),
    CONSTRAINT ck_tenant_policy_bounds_single_row CHECK (id),
    CONSTRAINT ck_tenant_policy_bounds_read_floor CHECK (audit_read_floor IN ('all', 'writes_only')),
    CONSTRAINT ck_tenant_policy_bounds_events_floor_positive
        CHECK (retention_events_floor_days IS NULL OR retention_events_floor_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_events_ceiling_positive
        CHECK (retention_events_ceiling_days IS NULL OR retention_events_ceiling_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_events_floor_le_ceiling
        CHECK (retention_events_floor_days IS NULL OR retention_events_ceiling_days IS NULL
               OR retention_events_floor_days <= retention_events_ceiling_days),
    CONSTRAINT ck_tenant_policy_bounds_completed_floor_positive
        CHECK (retention_completed_floor_days IS NULL OR retention_completed_floor_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_completed_ceiling_positive
        CHECK (retention_completed_ceiling_days IS NULL OR retention_completed_ceiling_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_completed_floor_le_ceiling
        CHECK (retention_completed_floor_days IS NULL OR retention_completed_ceiling_days IS NULL
               OR retention_completed_floor_days <= retention_completed_ceiling_days),
    CONSTRAINT ck_tenant_policy_bounds_dead_letter_floor_positive
        CHECK (retention_dead_letter_floor_days IS NULL OR retention_dead_letter_floor_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_dead_letter_ceiling_positive
        CHECK (retention_dead_letter_ceiling_days IS NULL OR retention_dead_letter_ceiling_days > 0),
    CONSTRAINT ck_tenant_policy_bounds_dead_letter_floor_le_ceiling
        CHECK (retention_dead_letter_floor_days IS NULL OR retention_dead_letter_ceiling_days IS NULL
               OR retention_dead_letter_floor_days <= retention_dead_letter_ceiling_days)
);

INSERT INTO tenant_policy_bounds (id) VALUES (true) ON CONFLICT (id) DO NOTHING;

REVOKE INSERT, UPDATE, DELETE, TRUNCATE ON tenant_policy_bounds FROM cleat_app;
GRANT SELECT ON tenant_policy_bounds TO cleat_app;

CREATE OR REPLACE FUNCTION admin.tenant_policy_set_bounds(
    p_schema text,
    p_read_floor text,
    p_events_floor integer, p_events_ceiling integer,
    p_completed_floor integer, p_completed_ceiling integer,
    p_dead_letter_floor integer, p_dead_letter_ceiling integer)
    RETURNS void
    LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog
    AS $_$
DECLARE
    v_rows bigint;
BEGIN
    IF p_schema IS NULL OR p_schema = '' THEN
        RAISE EXCEPTION 'admin.tenant_policy_set_bounds: p_schema is required -- it names the schema holding this deployment''s cleat tables';
    END IF;
    IF to_regclass(format('%I.tenant_policy_bounds', p_schema)) IS NULL THEN
        RAISE EXCEPTION 'admin.tenant_policy_set_bounds: %.tenant_policy_bounds does not exist. Either p_schema is wrong or this deployment is not fully migrated', p_schema;
    END IF;

    -- The same predicates as the table's CHECKs, so the routine and the table cannot disagree.
    -- This validates in words so an operator gets one clear message; it does NOT replace the
    -- CHECKs, which are the enforcement layer the test asserts against directly.
    IF p_read_floor IS NULL OR p_read_floor NOT IN ('all', 'writes_only') THEN
        RAISE EXCEPTION 'admin.tenant_policy_set_bounds: the read floor must be ''all'' or ''writes_only'', and % is not', coalesce(p_read_floor, 'NULL')
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF (p_events_floor IS NOT NULL AND p_events_floor <= 0)
       OR (p_events_ceiling IS NOT NULL AND p_events_ceiling <= 0)
       OR (p_completed_floor IS NOT NULL AND p_completed_floor <= 0)
       OR (p_completed_ceiling IS NOT NULL AND p_completed_ceiling <= 0)
       OR (p_dead_letter_floor IS NOT NULL AND p_dead_letter_floor <= 0)
       OR (p_dead_letter_ceiling IS NOT NULL AND p_dead_letter_ceiling <= 0) THEN
        RAISE EXCEPTION 'admin.tenant_policy_set_bounds: every retention bound must be a positive number of days, or NULL for no bound'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;
    IF (p_events_floor IS NOT NULL AND p_events_ceiling IS NOT NULL AND p_events_floor > p_events_ceiling)
       OR (p_completed_floor IS NOT NULL AND p_completed_ceiling IS NOT NULL AND p_completed_floor > p_completed_ceiling)
       OR (p_dead_letter_floor IS NOT NULL AND p_dead_letter_ceiling IS NOT NULL AND p_dead_letter_floor > p_dead_letter_ceiling) THEN
        RAISE EXCEPTION 'admin.tenant_policy_set_bounds: a retention floor cannot exceed its ceiling'
            USING ERRCODE = 'invalid_parameter_value';
    END IF;

    EXECUTE format('UPDATE %I.tenant_policy_bounds
                       SET audit_read_floor = $1,
                           retention_events_floor_days = $2, retention_events_ceiling_days = $3,
                           retention_completed_floor_days = $4, retention_completed_ceiling_days = $5,
                           retention_dead_letter_floor_days = $6, retention_dead_letter_ceiling_days = $7,
                           updated_at = pg_catalog.now()
                     WHERE id', p_schema)
        USING p_read_floor, p_events_floor, p_events_ceiling,
              p_completed_floor, p_completed_ceiling, p_dead_letter_floor, p_dead_letter_ceiling;
    GET DIAGNOSTICS v_rows = ROW_COUNT;
    IF v_rows = 0 THEN
        RAISE EXCEPTION 'admin.tenant_policy_set_bounds: %.tenant_policy_bounds holds no row, so there is no bounds row to change. Restore it with INSERT INTO %.tenant_policy_bounds (id) VALUES (true)', p_schema, p_schema
            USING ERRCODE = 'object_not_in_prerequisite_state';
    END IF;
END;
$_$;

REVOKE ALL ON FUNCTION admin.tenant_policy_set_bounds(text, text, integer, integer, integer, integer, integer, integer) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION admin.tenant_policy_set_bounds(text, text, integer, integer, integer, integer, integer, integer) TO cleat_app;
