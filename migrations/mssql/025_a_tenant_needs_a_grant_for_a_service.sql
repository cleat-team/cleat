-- cleat#4515 S4: per-tenant service grants. A service declared with grants: required is callable
-- only by a tenant the operator has granted it. See docs/operations/egress-policy.md and
-- docs/design/declared-services.md section 4; migrations/postgres/019 is the same change.
--
-- Constraints are inline and named so a second run (an interrupted deploy, or --migrate-only
-- re-applying the newest file) skips all of it. No GRANT: 001_schema.sql grants on SCHEMA::admin,
-- which this table inherits.
--
-- service is compared BINARY (Latin1_General_100_BIN2), as 008_registered_plugins.sql:12 does for
-- plugin_name: the database's default collation folds case, while the worker's declaration map is
-- an exact Go map, so a folding column would grant 'Billing' to a tenant granted 'billing'.
--
-- ON DELETE CASCADE from admin.tenants means admin.drop_tenant's sweep deletes the grant row with
-- the tenant, and the table also appears in the preview because it carries a tenant_id column.
IF OBJECT_ID(N'admin.tenant_service_grants', N'U') IS NULL
CREATE TABLE admin.tenant_service_grants (
    tenant_id uniqueidentifier NOT NULL,
    service nvarchar(255) COLLATE Latin1_General_100_BIN2 NOT NULL,
    created_at datetimeoffset(7) NOT NULL
        CONSTRAINT df_tenant_service_grants_created_at DEFAULT (sysutcdatetime()),
    CONSTRAINT pk_tenant_service_grants PRIMARY KEY CLUSTERED (tenant_id, service),
    CONSTRAINT fk_tenant_service_grants_tenant FOREIGN KEY (tenant_id)
        REFERENCES admin.tenants (tenant_id) ON DELETE CASCADE
);
GO
