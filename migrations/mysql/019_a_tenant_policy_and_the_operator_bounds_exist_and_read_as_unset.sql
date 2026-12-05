-- cleat#3707 slice S5 (part A): a tenant's read-logging level and retention windows, and the
-- operator's bounds on them. Design: docs/design/tenant-policy-audit-and-retention.md rows 12-17
-- and 19-24. NOTHING READS THESE VALUES YET: S4 reads the read-logging level, S6 reads the
-- retention windows.
--
-- This mirrors migrations/postgres/022. tenant_settings gains seven nullable policy columns
-- (NULL means "no value written"), and tenant_policy_bounds is a new database-wide, single-row
-- table seeded `writes_only` with six NULL retention bounds.
--
-- No privilege statements. migrations/mysql/*.sql contains no GRANT or REVOKE and MySQL has no
-- row-level security (docs/reference/multi-tenancy.md), so "the application role cannot write
-- the bounds" has no enforcement on this dialect. That is recorded in the PR body rather than a
-- layer being invented here; the operator writer (part B) uses the operator DSN.
--
-- MUST BE SAFE TO RUN TWICE. MySQL 8 has no ADD COLUMN IF NOT EXISTS and no
-- ADD CONSTRAINT IF NOT EXISTS, and DDL is not transactional, so an interrupted run can leave
-- half of this applied. The guard is 016's throwaway procedure: ask information_schema for each
-- object and add only what is missing.
DROP PROCEDURE IF EXISTS cleat_migrate_019_tenant_policy;

DELIMITER ;;
CREATE PROCEDURE cleat_migrate_019_tenant_policy()
BEGIN
    -- The seven columns, one guard each.
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND COLUMN_NAME = 'audit_read_logging') THEN
        ALTER TABLE tenant_settings ADD COLUMN audit_read_logging varchar(32) NULL;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND COLUMN_NAME = 'retention_events_days') THEN
        ALTER TABLE tenant_settings ADD COLUMN retention_events_days int NULL;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND COLUMN_NAME = 'retention_completed_days') THEN
        ALTER TABLE tenant_settings ADD COLUMN retention_completed_days int NULL;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND COLUMN_NAME = 'retention_dead_letter_days') THEN
        ALTER TABLE tenant_settings ADD COLUMN retention_dead_letter_days int NULL;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND COLUMN_NAME = 'retention_events_forever') THEN
        ALTER TABLE tenant_settings ADD COLUMN retention_events_forever tinyint(1) NOT NULL DEFAULT 0;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND COLUMN_NAME = 'retention_completed_forever') THEN
        ALTER TABLE tenant_settings ADD COLUMN retention_completed_forever tinyint(1) NOT NULL DEFAULT 0;
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.COLUMNS
                    WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND COLUMN_NAME = 'retention_dead_letter_forever') THEN
        ALTER TABLE tenant_settings ADD COLUMN retention_dead_letter_forever tinyint(1) NOT NULL DEFAULT 0;
    END IF;

    -- The seven CHECKs, one guard each, named the same as PostgreSQL's.
    IF NOT EXISTS (SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
                    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND CONSTRAINT_NAME = 'ck_tenant_settings_audit_read_logging') THEN
        ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_audit_read_logging
            CHECK (audit_read_logging IS NULL OR audit_read_logging IN ('all', 'writes_only'));
    END IF;

    IF NOT EXISTS (SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
                    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND CONSTRAINT_NAME = 'ck_tenant_settings_ret_events_days_positive') THEN
        ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_events_days_positive
            CHECK (retention_events_days IS NULL OR retention_events_days > 0);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
                    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND CONSTRAINT_NAME = 'ck_tenant_settings_ret_events_not_forever_and_days') THEN
        ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_events_not_forever_and_days
            CHECK (NOT (retention_events_forever <> 0 AND retention_events_days IS NOT NULL));
    END IF;

    IF NOT EXISTS (SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
                    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND CONSTRAINT_NAME = 'ck_tenant_settings_ret_completed_days_positive') THEN
        ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_completed_days_positive
            CHECK (retention_completed_days IS NULL OR retention_completed_days > 0);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
                    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND CONSTRAINT_NAME = 'ck_tenant_settings_ret_completed_not_forever_and_days') THEN
        ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_completed_not_forever_and_days
            CHECK (NOT (retention_completed_forever <> 0 AND retention_completed_days IS NOT NULL));
    END IF;

    IF NOT EXISTS (SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
                    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND CONSTRAINT_NAME = 'ck_tenant_settings_ret_dead_letter_days_positive') THEN
        ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_dead_letter_days_positive
            CHECK (retention_dead_letter_days IS NULL OR retention_dead_letter_days > 0);
    END IF;
    IF NOT EXISTS (SELECT 1 FROM information_schema.TABLE_CONSTRAINTS
                    WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'tenant_settings'
                      AND CONSTRAINT_NAME = 'ck_tenant_settings_ret_dead_letter_not_forever_and_days') THEN
        ALTER TABLE tenant_settings ADD CONSTRAINT ck_tenant_settings_ret_dead_letter_not_forever_and_days
            CHECK (NOT (retention_dead_letter_forever <> 0 AND retention_dead_letter_days IS NOT NULL));
    END IF;
END ;;
DELIMITER ;

CALL cleat_migrate_019_tenant_policy();
DROP PROCEDURE cleat_migrate_019_tenant_policy;

CREATE TABLE IF NOT EXISTS tenant_policy_bounds (
    id tinyint NOT NULL DEFAULT 1,
    audit_read_floor varchar(32) NOT NULL DEFAULT 'writes_only',
    retention_events_floor_days int NULL,
    retention_events_ceiling_days int NULL,
    retention_completed_floor_days int NULL,
    retention_completed_ceiling_days int NULL,
    retention_dead_letter_floor_days int NULL,
    retention_dead_letter_ceiling_days int NULL,
    updated_at timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
    PRIMARY KEY (id),
    CONSTRAINT ck_tenant_policy_bounds_single_row CHECK (id = 1),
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- A replay must keep the existing row: ON DUPLICATE KEY UPDATE id = id is a no-op.
INSERT INTO tenant_policy_bounds (id) VALUES (1) ON DUPLICATE KEY UPDATE id = id;
