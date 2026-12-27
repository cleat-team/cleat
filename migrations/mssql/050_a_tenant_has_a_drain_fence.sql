IF OBJECT_ID(N'admin.tenant_drain_fence_seq', N'SO') IS NULL
    CREATE SEQUENCE admin.tenant_drain_fence_seq AS bigint START WITH 1 MINVALUE 1 NO CYCLE;
GO

IF COL_LENGTH(N'admin.tenants', N'drain_fence') IS NULL
    ALTER TABLE admin.tenants ADD drain_fence bigint NULL;
GO

IF COLUMNPROPERTY(OBJECT_ID(N'admin.tenants'), N'drain_fence', 'AllowsNull') = 1
BEGIN
    UPDATE admin.tenants SET drain_fence = NEXT VALUE FOR admin.tenant_drain_fence_seq WHERE drain_fence IS NULL;
    ALTER TABLE admin.tenants ALTER COLUMN drain_fence bigint NOT NULL;
    ALTER TABLE admin.tenants ADD CONSTRAINT df_tenants_drain_fence
        DEFAULT (NEXT VALUE FOR admin.tenant_drain_fence_seq) FOR drain_fence;
END;
GO

IF COL_LENGTH(N'admin.tenant_tombstones', N'drain_fence') IS NULL
    ALTER TABLE admin.tenant_tombstones ADD drain_fence bigint NULL;
GO
