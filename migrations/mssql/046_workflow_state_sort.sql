-- Replayed by the test harness when restoring dbo.fn_tenant_filter.
SET NOCOUNT ON;

IF COL_LENGTH(N'dbo.workflow_defs', N'sortable_state_keys') IS NULL
    ALTER TABLE dbo.workflow_defs ADD sortable_state_keys nvarchar(600) NULL;
GO
IF OBJECT_ID(N'dbo.ck_workflow_defs_sortable_state_keys', N'C') IS NULL
    ALTER TABLE dbo.workflow_defs ADD CONSTRAINT ck_workflow_defs_sortable_state_keys
        CHECK (ISJSON(sortable_state_keys, ARRAY) = 1);

IF OBJECT_ID(N'dbo.workflow_state_sort', N'U') IS NULL
    CREATE TABLE dbo.workflow_state_sort (
        tenant_id uniqueidentifier NOT NULL,
        run_id nvarchar(255) NOT NULL,
        state_key nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
        sort_bytes varbinary(512) NOT NULL,
        CONSTRAINT pk_workflow_state_sort PRIMARY KEY CLUSTERED (run_id, state_key),
        CONSTRAINT fk_workflow_state_sort_run FOREIGN KEY (run_id)
            REFERENCES dbo.workflow_instances(id) ON DELETE CASCADE
    );

IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE object_id = OBJECT_ID(N'dbo.workflow_state_sort')
               AND name = N'ix_workflow_state_sort_order')
    CREATE NONCLUSTERED INDEX ix_workflow_state_sort_order
        ON dbo.workflow_state_sort (tenant_id, state_key, sort_bytes, run_id);

DENY INSERT, UPDATE ON dbo.workflow_state_sort TO cleat_app_role;

IF OBJECT_ID(N'dbo.TenantFilter_WorkflowStateSort', N'SP') IS NULL
    EXEC(N'CREATE SECURITY POLICY dbo.TenantFilter_WorkflowStateSort
        ADD FILTER PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_state_sort,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_state_sort AFTER INSERT,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_state_sort AFTER UPDATE,
        ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_state_sort BEFORE UPDATE
        WITH (STATE = ON);');
GO

CREATE OR ALTER TRIGGER dbo.trg_workflow_defs_sortable_state_keys
ON dbo.workflow_defs AFTER UPDATE
AS
BEGIN
    IF ROWCOUNT_BIG() = 0 RETURN;
    SET NOCOUNT ON;
    IF NOT UPDATE(sortable_state_keys) RETURN;

    -- Keep the join between the two images unambiguous.
    IF UPDATE(tenant_id) OR UPDATE(name) OR UPDATE(version)
        THROW 50052, 'sortable_state_keys cannot be assigned alongside definition identity columns', 1;

    IF EXISTS (
        SELECT 1 FROM inserted AS i
        JOIN deleted AS d ON d.tenant_id = i.tenant_id AND d.name = i.name AND d.version = i.version
        WHERE (i.sortable_state_keys IS NULL AND d.sortable_state_keys IS NOT NULL)
           OR (i.sortable_state_keys IS NOT NULL AND d.sortable_state_keys IS NULL)
           OR DATALENGTH(i.sortable_state_keys) <> DATALENGTH(d.sortable_state_keys)
           OR i.sortable_state_keys COLLATE Latin1_General_100_BIN2
                <> d.sortable_state_keys COLLATE Latin1_General_100_BIN2
    )
        THROW 50052, 'sortable_state_keys is immutable for a workflow version', 1;
END;
GO

-- This and trg_workflow_instances_change_feed touch disjoint tables. Their firing order is immaterial.
-- Static dbo references use the ownership chain for writes while RLS keeps the caller's tenant context.
CREATE OR ALTER TRIGGER dbo.trg_workflow_instances_state_sort
ON dbo.workflow_instances AFTER INSERT, UPDATE
AS
BEGIN
    IF ROWCOUNT_BIG() = 0 RETURN;
    SET NOCOUNT ON;

    -- MERGE can insert a run in the same statement as a status-only update.
    -- Pair the images before rejecting irrelevant writes.
    DECLARE @affected TABLE (
        tenant_id uniqueidentifier NOT NULL,
        run_id nvarchar(255) NOT NULL PRIMARY KEY,
        def_name nvarchar(255) COLLATE Latin1_General_100_BIN2 NOT NULL,
        def_version int NOT NULL,
        definition_moved bit NOT NULL,
        query_state nvarchar(max)
    );
    INSERT INTO @affected
    SELECT i.tenant_id, i.id, i.def_name, i.def_version, change.definition_moved, i.query_state
    FROM inserted AS i
    LEFT JOIN deleted AS d ON d.id = i.id
    CROSS APPLY (VALUES (CASE WHEN d.id IS NOT NULL AND
        (d.tenant_id <> i.tenant_id OR d.def_name <> i.def_name OR d.def_version <> i.def_version)
        THEN 1 ELSE 0 END)) AS change(definition_moved)
    WHERE CASE
        WHEN d.id IS NULL THEN CASE WHEN i.query_state IS NOT NULL AND i.query_state <> N'{}' THEN 1 ELSE 0 END
        WHEN change.definition_moved = 1 THEN 1
        WHEN NOT UPDATE(query_state) THEN 0
        WHEN i.query_state IS NULL AND d.query_state IS NOT NULL THEN 1
        WHEN i.query_state IS NOT NULL AND d.query_state IS NULL THEN 1
        WHEN DATALENGTH(i.query_state) <> DATALENGTH(d.query_state) THEN 1
        WHEN i.query_state COLLATE Latin1_General_100_BIN2 <> d.query_state COLLATE Latin1_General_100_BIN2 THEN 1
        ELSE 0
    END = 1;
    IF @@ROWCOUNT = 0 RETURN;

    -- Under RCSI the firing statement's snapshot can predate a definition
    -- change that committed while the writer waited for the run lock.
    DECLARE @definitions TABLE (
        run_id nvarchar(255) NOT NULL PRIMARY KEY,
        sortable_state_keys nvarchar(600)
    );
    INSERT INTO @definitions
    SELECT a.run_id, d.sortable_state_keys
    FROM @affected AS a
    JOIN dbo.workflow_defs AS d WITH (READCOMMITTEDLOCK)
      ON d.tenant_id = a.tenant_id AND d.name = a.def_name AND d.version = a.def_version
    WHERE d.sortable_state_keys IS NOT NULL OR a.definition_moved = 1;
    IF @@ROWCOUNT = 0 RETURN;

    DECLARE @projected TABLE (
        tenant_id uniqueidentifier NOT NULL,
        run_id nvarchar(255) NOT NULL,
        state_key nvarchar(64) COLLATE Latin1_General_100_BIN2 NOT NULL,
        sort_bytes varbinary(512) NOT NULL,
        PRIMARY KEY (run_id, state_key)
    );

    -- OPENJSON's default value column is nvarchar(max). Count matching
    -- members before checking type so duplicates of any type are rejected.
    ;WITH strings AS (
        SELECT a.tenant_id, a.run_id, k.state_key COLLATE Latin1_General_100_BIN2 AS state_key,
               MAX(j.value) AS value
        FROM @affected AS a
        JOIN @definitions AS d ON d.run_id = a.run_id
        CROSS APPLY OPENJSON(d.sortable_state_keys) WITH (state_key nvarchar(64) '$') AS k
        CROSS APPLY OPENJSON(CASE WHEN ISJSON(a.query_state, OBJECT) = 1 THEN a.query_state ELSE N'{}' END) AS j
        WHERE j.[key] COLLATE Latin1_General_100_BIN2 = k.state_key COLLATE Latin1_General_100_BIN2
          AND DATALENGTH(j.[key]) = DATALENGTH(k.state_key)
        GROUP BY a.tenant_id, a.run_id, k.state_key COLLATE Latin1_General_100_BIN2
        HAVING COUNT(*) = 1 AND MAX(j.type) = 1
    )
    INSERT INTO @projected
    SELECT s.tenant_id, s.run_id, s.state_key,
           SUBSTRING(CONVERT(varbinary(4096),
               CONVERT(varchar(4096), LEFT(s.value, 1024) COLLATE Latin1_General_100_BIN2_UTF8)), 1, 512)
    FROM strings AS s;

    -- Trim after the byte cut. Casting arbitrary bytes to varchar can
    -- transcode them under the database default collation. Hex digits are
    -- ASCII, so find the first nonzero nibble from the end in their text form.
    -- Two zero nibbles make a zero byte. All-zero cuts have no match.
    UPDATE p SET sort_bytes = SUBSTRING(p.sort_bytes, 1,
        CASE WHEN suffix.first_nonzero = 0 THEN 0
             ELSE DATALENGTH(p.sort_bytes) - (suffix.first_nonzero - 1) / 2 END)
    FROM @projected AS p
    CROSS APPLY (VALUES (
        PATINDEX('%[^0]%', REVERSE(CONVERT(varchar(1024), p.sort_bytes, 2)) COLLATE Latin1_General_100_BIN2)
    )) AS suffix(first_nonzero)
    WHERE DATALENGTH(p.sort_bytes) > 0
      AND SUBSTRING(p.sort_bytes, DATALENGTH(p.sort_bytes), 1) = 0x00;

    DELETE prior
    FROM dbo.workflow_state_sort AS prior WITH (UPDLOCK, ROWLOCK)
    JOIN @affected AS a ON a.tenant_id = prior.tenant_id AND a.run_id = prior.run_id
    JOIN @definitions AS d ON d.run_id = a.run_id
    WHERE NOT EXISTS (SELECT 1 FROM @projected AS p
                      WHERE p.tenant_id = prior.tenant_id AND p.run_id = prior.run_id AND p.state_key = prior.state_key);

    UPDATE prior SET sort_bytes = p.sort_bytes
    FROM dbo.workflow_state_sort AS prior WITH (UPDLOCK, ROWLOCK)
    JOIN @projected AS p ON p.tenant_id = prior.tenant_id AND p.run_id = prior.run_id AND p.state_key = prior.state_key
    WHERE prior.sort_bytes <> p.sort_bytes OR DATALENGTH(prior.sort_bytes) <> DATALENGTH(p.sort_bytes);

    INSERT INTO dbo.workflow_state_sort (tenant_id, run_id, state_key, sort_bytes)
    SELECT p.tenant_id, p.run_id, p.state_key, p.sort_bytes FROM @projected AS p
    WHERE NOT EXISTS (SELECT 1 FROM dbo.workflow_state_sort AS prior WITH (UPDLOCK, ROWLOCK)
                      WHERE p.tenant_id = prior.tenant_id AND p.run_id = prior.run_id AND p.state_key = prior.state_key);
END;
GO
