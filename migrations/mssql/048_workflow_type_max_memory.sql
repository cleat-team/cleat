-- cleat#4202: zero selects the operator default, including for existing definitions.
IF COL_LENGTH(N'dbo.workflow_defs', N'max_memory_mb') IS NULL
    ALTER TABLE dbo.workflow_defs ADD max_memory_mb INT NOT NULL
        CONSTRAINT DF_workflow_defs_max_memory_mb DEFAULT 0
        CONSTRAINT CK_workflow_defs_max_memory_mb_nonnegative CHECK (max_memory_mb >= 0);
GO
