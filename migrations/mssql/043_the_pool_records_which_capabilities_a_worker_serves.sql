-- cleat#4946 slice 3a: which call.* capability ids some worker in the pool has ever served.
--
-- See migrations/postgres/028 for the full reasoning; this is the same change. The deploy
-- admission check (design tier-capabilities.md §9.9) needs a pool-wide fact that outlives a
-- worker's row, the whole tuple (capability_id, state, disabled_by) is the key so a restart
-- that flips an id from served to disabled cannot erase the earlier row, and the write is
-- insert-if-absent.
--
-- Guarded on the table, so a re-run is a no-op. Never deleted from by anything.
--
-- capability_id and state are compared BINARY (Latin1_General_100_BIN2), for the reason
-- registered_plugins.plugin_name is: the database's default collation folds case, and this
-- record is matched against a worker's own exact id. disabled_by keeps the default collation
-- (a closed constant written by this code; one value cannot collide with itself).
--
-- The application role already has SELECT, INSERT and UPDATE on the admin schema (001), which
-- is all the registration write and the deploy check need. DELETE is DENIED on this table, as
-- 001 does for deployment_secrets and 008 does for registered_plugins: "never deleted" is a
-- privilege, not only a promise in this comment.
IF OBJECT_ID(N'admin.registered_capabilities', N'U') IS NULL
    CREATE TABLE admin.registered_capabilities (
        capability_id NVARCHAR(128) COLLATE Latin1_General_100_BIN2 NOT NULL,
        state         NVARCHAR(16) COLLATE Latin1_General_100_BIN2 NOT NULL,
        disabled_by   NVARCHAR(128) NOT NULL
            CONSTRAINT df_registered_capabilities_disabled_by DEFAULT N'',
        first_seen_at DATETIMEOFFSET(7) NOT NULL
            CONSTRAINT df_registered_capabilities_first DEFAULT SYSUTCDATETIME(),
        last_seen_at  DATETIMEOFFSET(7) NOT NULL
            CONSTRAINT df_registered_capabilities_last DEFAULT SYSUTCDATETIME(),
        CONSTRAINT pk_registered_capabilities PRIMARY KEY CLUSTERED (capability_id, state, disabled_by),
        CONSTRAINT ck_registered_capabilities_id CHECK (LEN(capability_id) BETWEEN 1 AND 128),
        CONSTRAINT ck_registered_capabilities_state CHECK (state IN ('served', 'disabled')),
        CONSTRAINT ck_registered_capabilities_disabled_by CHECK (LEN(disabled_by) <= 128)
    );
GO

DENY DELETE ON [admin].[registered_capabilities] TO [cleat_app_role];
GO
