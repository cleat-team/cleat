-- READ: admin.drop_tenant in mssql/026 discovers tables with tenant_id.
IF OBJECT_ID(N'dbo.workflow_retention_sweeps', N'U') IS NULL
BEGIN
 CREATE TABLE dbo.workflow_retention_sweeps (
  tenant_id uniqueidentifier NOT NULL,
  arm nvarchar(32) NOT NULL,
  cutoff datetimeoffset(7) NOT NULL,
  swept_at datetimeoffset(7) NOT NULL,
  rows_deleted bigint NULL,
  rows_cleared bigint NULL,
  PRIMARY KEY CLUSTERED (tenant_id, arm),
  CONSTRAINT ck_workflow_retention_sweeps_arm CHECK (arm IN ('events', 'completed', 'dead_lettered'))
 );
END;
GO
IF OBJECT_ID(N'dbo.TenantFilter_WorkflowRetentionSweeps', N'SP') IS NULL
 EXEC(N'CREATE SECURITY POLICY dbo.TenantFilter_WorkflowRetentionSweeps
  ADD FILTER PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_retention_sweeps,
  ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_retention_sweeps AFTER INSERT,
  ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_retention_sweeps AFTER UPDATE,
  ADD BLOCK PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.workflow_retention_sweeps BEFORE UPDATE
  WITH (STATE = ON)');
GO
GRANT SELECT, INSERT, UPDATE, DELETE ON dbo.workflow_retention_sweeps TO cleat_app_role;
GO
