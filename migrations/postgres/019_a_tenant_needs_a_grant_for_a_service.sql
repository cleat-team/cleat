-- cleat#4515 S4: a service declared with grants: required is callable only by a tenant the
-- operator has granted it. See docs/operations/egress-policy.md and docs/design/declared-services.md
-- section 4.
--
-- Mirrors admin.tenant_egress_allow in every respect that matters: an admin.* table with NO
-- row-level policy (its reads carry an explicit tenant_id predicate, as the egress table's do),
-- a (tenant, name) primary key, and ON DELETE CASCADE from admin.tenants so a dropped tenant
-- leaves no grant behind. Safe to run twice: the CREATE is guarded and the GRANT is idempotent.
--
-- service is text, and text equality is EXACT here: PostgreSQL's default collation is
-- deterministic, so 'billing' does not match 'Billing'. That is load-bearing -- the worker's
-- declaration map is an exact Go map -- and the two other dialects carry an explicit binary
-- collation to agree with it.
CREATE TABLE IF NOT EXISTS admin.tenant_service_grants (
    tenant_id uuid NOT NULL,
    service text NOT NULL,
    created_at TIMESTAMPTZ DEFAULT now() NOT NULL,
    CONSTRAINT tenant_service_grants_pkey PRIMARY KEY (tenant_id, service),
    CONSTRAINT tenant_service_grants_tenant_id_fkey FOREIGN KEY (tenant_id)
        REFERENCES admin.tenants(tenant_id) ON DELETE CASCADE
);

GRANT SELECT,INSERT,DELETE,UPDATE ON TABLE admin.tenant_service_grants TO cleat_app;
