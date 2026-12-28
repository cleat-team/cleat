-- cleat#3552 S5e: admin.lock_tenant_incarnation() locks the row of the tenant the session's context
-- names, and returns that row's incarnation (NULL when there is no such row).
--
-- NO TENANT ARGUMENT, on purpose. A caller cannot name another tenant's row: it can lock only the row of
-- the tenant that already scopes every other row its transaction reaches (cleat.tenant_id, set from the
-- authenticated request), and it learns only the incarnation that tenant's own key already carries. The
-- setting is a writable session setting, so a role with direct SQL access could set it to any tenant; the
-- grant below assumes the role is the worker's own and is not handed to a tenant-controlled SQL path.
--
-- The lock is the drop's (FOR UPDATE, auth/tenant_drop.go), so a guarded write and a tenant drop
-- serialise on one row. CALLERS OPEN A TRANSACTION FIRST: the row lock lasts to the end of the caller's
-- transaction, and a call outside one releases it as soon as the statement ends.
--
-- SECURITY DEFINER, with a pinned search_path: the plugin pool may be another role (--plugin-db), which no
-- migration grants UPDATE on admin.tenants. That role gets EXECUTE on this one argument-free function
-- instead of a write grant on the tenants table. With the default configuration the pool is cleat_app, which
-- already holds that grant and loses nothing by the definer. Every name below is schema-qualified, so a
-- later --schema migration cannot rebind it.
--
-- The tenant is read into a variable FIRST. Written inline in the WHERE, cleat.assert_tenant_set() is a
-- row-level predicate that never runs when the table has no candidate row, and the missing-context error
-- would then depend on what the table holds.
--
-- Call: SELECT admin.lock_tenant_incarnation() into a sql.NullInt64.
CREATE OR REPLACE FUNCTION admin.lock_tenant_incarnation() RETURNS bigint
    LANGUAGE plpgsql VOLATILE SECURITY DEFINER
    SET search_path = pg_catalog, admin
    AS $$
DECLARE
    v_tid uuid;
    v_inc bigint;
BEGIN
    v_tid := cleat.assert_tenant_set();
    SELECT t.incarnation INTO v_inc FROM admin.tenants t WHERE t.tenant_id = v_tid FOR UPDATE;
    RETURN v_inc;
END;
$$;

-- PostgreSQL grants a new function's EXECUTE to PUBLIC.
REVOKE ALL ON FUNCTION admin.lock_tenant_incarnation() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION admin.lock_tenant_incarnation() TO cleat_app;
