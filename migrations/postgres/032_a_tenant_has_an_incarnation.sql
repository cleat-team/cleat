-- The sequence is shared by all worker schemas. Replay leaves assigned incarnations intact.
CREATE SEQUENCE IF NOT EXISTS admin.tenant_incarnation_seq AS bigint START WITH 1 MINVALUE 1 NO CYCLE;
GRANT USAGE ON SEQUENCE admin.tenant_incarnation_seq TO cleat_app;

ALTER TABLE admin.tenants ADD COLUMN IF NOT EXISTS incarnation bigint NOT NULL
    DEFAULT nextval('admin.tenant_incarnation_seq'::regclass);
ALTER TABLE admin.tenant_tombstones ADD COLUMN IF NOT EXISTS incarnation bigint;
