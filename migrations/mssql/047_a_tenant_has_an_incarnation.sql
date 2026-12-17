IF OBJECT_ID(N'admin.tenant_incarnation_seq', N'SO') IS NULL
    CREATE SEQUENCE admin.tenant_incarnation_seq AS bigint START WITH 1 MINVALUE 1 NO CYCLE;
GO

IF COL_LENGTH(N'admin.tenants', N'incarnation') IS NULL
    ALTER TABLE admin.tenants ADD incarnation bigint NULL;
GO

IF COLUMNPROPERTY(OBJECT_ID(N'admin.tenants'), N'incarnation', 'AllowsNull') = 1
BEGIN
    UPDATE admin.tenants SET incarnation = NEXT VALUE FOR admin.tenant_incarnation_seq WHERE incarnation IS NULL;
    ALTER TABLE admin.tenants ALTER COLUMN incarnation bigint NOT NULL;
    ALTER TABLE admin.tenants ADD CONSTRAINT df_tenants_incarnation
        DEFAULT (NEXT VALUE FOR admin.tenant_incarnation_seq) FOR incarnation;
END;
GO

IF COL_LENGTH(N'admin.tenant_tombstones', N'incarnation') IS NULL
    ALTER TABLE admin.tenant_tombstones ADD incarnation bigint NULL;
GO
