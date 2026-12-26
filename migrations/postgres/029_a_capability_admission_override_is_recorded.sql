-- cleat#4946 slice 3b: each use of the capability-admission override.
--
-- A deploy through POST /api/definitions refuses a definition whose module requires a call.*
-- id no worker in the pool has ever served (design tier-capabilities.md §9.9 item 2).
-- allow_missing_capabilities: true overrides that refusal, so each use is a decision someone
-- should be able to find afterwards -- and a log line is not that, because logs rotate and are
-- not queryable by tenant or definition. A use writes a row here BEFORE the definition is
-- written, and a deploy whose row cannot be written is refused. There is no override without a
-- record of it.
--
-- The row says the check was bypassed for that attempt and which call ids were missing. It does
-- not say the deploy then succeeded: a later refusal (open runs on the version, say) leaves the
-- row, exactly as admin.plugin_dep_overrides' rows behave.
--
-- Shape and privileges copied from admin.plugin_dep_overrides (008): append-only by privilege,
-- so the application role may read and insert and may not update or delete.
--
-- KEPT AFTER A TENANT DROP, DELIBERATELY, which is why the tenant column is for_tenant_id and
-- never tenant_id: SQL Server's admin.drop_tenant deletes from every table that has a column of
-- that name, so a table carrying tenant_id is not retained there. This is an audit record of an
-- operator-level act, it names the tenant it was taken for, and it outlives that tenant. It
-- holds no payloads. internal/tenantdrop.Retained lists it, and
-- internal/tenantdrop's scan fails if an admin table that names a tenant this way is missing
-- from that list.
--
-- definition_name is compared BYTE FOR BYTE on every definition-name column the schema stores
-- (cleat#3640), and this migration declares it so up front rather than leaving it to a later
-- conversion: the migration that made the decision-name family exact would otherwise have to
-- find this one. There is nothing that looks this column up to authorize anything -- it is an
-- audit record -- but the schema's rule is that a stored definition name is exact, and a
-- sibling audit table (plugin_dep_overrides) already follows it.
--
-- In `admin`, so it is shared by every --schema pool in a database, like admin.workers --
-- see migration/the_shared_schema_surface_is_a_declared_list_test.go.
--
-- Re-runnable: the whole definition lives in one CREATE TABLE IF NOT EXISTS, and GRANT/REVOKE
-- are idempotent.
CREATE TABLE IF NOT EXISTS admin.capability_admission_overrides (
    override_id          text NOT NULL,
    occurred_at          timestamptz NOT NULL DEFAULT now(),
    for_tenant_id        text NOT NULL,
    definition_name      text NOT NULL,
    definition_version   integer NOT NULL,
    via                  text NOT NULL,
    actor                text NOT NULL DEFAULT '',
    missing_capabilities text NOT NULL,   -- JSON array of {id, code, detail}
    CONSTRAINT pk_capability_admission_overrides PRIMARY KEY (override_id)
);

GRANT SELECT, INSERT ON admin.capability_admission_overrides TO cleat_app;
REVOKE UPDATE, DELETE ON admin.capability_admission_overrides FROM cleat_app;
