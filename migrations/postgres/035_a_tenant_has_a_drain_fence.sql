-- The sequence is global and shared by all worker schemas. Replay leaves assigned fences intact.
CREATE SEQUENCE IF NOT EXISTS admin.tenant_drain_fence_seq AS bigint START WITH 1 MINVALUE 1 NO CYCLE;
GRANT USAGE ON SEQUENCE admin.tenant_drain_fence_seq TO cleat_app;

ALTER TABLE admin.tenants ADD COLUMN IF NOT EXISTS drain_fence bigint NOT NULL
    DEFAULT nextval('admin.tenant_drain_fence_seq'::regclass);
ALTER TABLE admin.tenant_tombstones ADD COLUMN IF NOT EXISTS drain_fence bigint;
