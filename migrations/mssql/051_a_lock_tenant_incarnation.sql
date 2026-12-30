-- cleat#3552 S5e: admin.lock_tenant_incarnation locks the row of the tenant the session's context names and
-- returns that row's incarnation in its one OUTPUT parameter (NULL when there is no such row).
--
-- NO TENANT PARAMETER, on purpose. The tenant is SESSION_CONTEXT(N'tenant_id'), which the pool sets from
-- the authenticated request, so a caller cannot name another tenant's row: it can lock only the row of the
-- tenant that already scopes every other row its transaction reaches. With no tenant in the session the
-- procedure THROWs.
--
-- The lock is the drop's (UPDLOCK, ROWLOCK, auth/tenant_drop.go), so a guarded write and a tenant drop
-- serialise on one row. CALLERS OPEN A TRANSACTION FIRST: the lock lasts to the end of the caller's
-- transaction, and under autocommit it would be released as the EXEC ends, so a call outside one THROWs.
--
-- No EXECUTE AS: ownership chaining. The procedure and admin.tenants share an owner, so the caller needs
-- EXECUTE and nothing on the table. cleat_app_role already holds EXECUTE on SCHEMA::admin (001_schema.sql);
-- the grant below names it on the object as well.
--
-- Call, from a transaction on a connection whose session context carries the tenant:
--   DECLARE @i BIGINT; EXEC admin.lock_tenant_incarnation @incarnation = @i OUTPUT; SELECT @i;
-- read with QueryRow into a sql.NullInt64.
GO

CREATE OR ALTER PROCEDURE admin.lock_tenant_incarnation
    @incarnation BIGINT OUTPUT
AS
BEGIN
    SET NOCOUNT ON;
    IF @@TRANCOUNT = 0
        THROW 50052, 'admin.lock_tenant_incarnation requires an explicit transaction: its row lock lasts to the end of the caller''s transaction.', 1;
    DECLARE @t UNIQUEIDENTIFIER = TRY_CAST(SESSION_CONTEXT(N'tenant_id') AS UNIQUEIDENTIFIER);
    IF @t IS NULL
        THROW 50051, 'admin.lock_tenant_incarnation: no tenant context is set on this session', 1;
    SET @incarnation = NULL;
    SELECT @incarnation = incarnation FROM admin.tenants WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = @t;
END;
GO

-- After the routine, never before it: T-SQL resolves OBJECT:: at execution and refuses a securable that does
-- not exist yet (Msg 15151), which would fail this file on the first database any test or deploy builds.
REVOKE EXECUTE ON OBJECT::admin.lock_tenant_incarnation FROM PUBLIC;
GRANT EXECUTE ON OBJECT::admin.lock_tenant_incarnation TO cleat_app_role;
GO
