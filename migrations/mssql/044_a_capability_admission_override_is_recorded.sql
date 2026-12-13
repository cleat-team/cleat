-- cleat#4946 slice 3b: each use of the capability-admission override.
--
-- See migrations/postgres/029 for the full reasoning; this is the same change. A deploy through
-- POST /api/definitions refuses a module requiring a call.* id no worker has ever served, and
-- allow_missing_capabilities: true overrides that refusal; each use is recorded here BEFORE the
-- definition is written, and a deploy whose row cannot be written is refused.
--
-- definition_name is Latin1_General_100_BIN2, the collation migration 011 gave every stored
-- definition name (and admin.plugin_dep_overrides.definition_name): the database's default
-- collation folds case, and the schema's rule is that a stored definition name is exact.
--
-- for_tenant_id is NOT tenant_id, deliberately: admin.drop_tenant deletes from every table with
-- a column named tenant_id, and this audit record is kept after a tenant drop.
--
-- Guarded on the table, so a re-run is a no-op.
IF OBJECT_ID(N'admin.capability_admission_overrides', N'U') IS NULL
    CREATE TABLE admin.capability_admission_overrides (
        override_id          NVARCHAR(64) NOT NULL,
        occurred_at          DATETIMEOFFSET(7) NOT NULL
            CONSTRAINT df_capability_admission_overrides_at DEFAULT SYSUTCDATETIME(),
        for_tenant_id        NVARCHAR(64) NOT NULL,
        definition_name      NVARCHAR(255) COLLATE Latin1_General_100_BIN2 NOT NULL,
        definition_version   INT NOT NULL,
        via                  NVARCHAR(64) NOT NULL,
        actor                NVARCHAR(255) NOT NULL
            CONSTRAINT df_capability_admission_overrides_actor DEFAULT N'',
        missing_capabilities NVARCHAR(MAX) NOT NULL,
        CONSTRAINT pk_capability_admission_overrides PRIMARY KEY CLUSTERED (override_id)
    );
GO

-- Append-only: the application role keeps the admin schema's SELECT and INSERT (001) and may
-- not update or delete a row. Both DENYs, as 008 does for plugin_dep_overrides --
-- cleat_app_role can otherwise UPDATE.
DENY UPDATE ON [admin].[capability_admission_overrides] TO [cleat_app_role];
GO
DENY DELETE ON [admin].[capability_admission_overrides] TO [cleat_app_role];
GO
