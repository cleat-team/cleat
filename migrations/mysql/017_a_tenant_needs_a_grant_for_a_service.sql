-- cleat#4515 S4: a service declared with grants: required is callable only by a tenant the
-- operator has granted it. See docs/operations/egress-policy.md and docs/design/declared-services.md
-- section 4; migrations/postgres/019 is the same change on the schema-qualified dialect.
--
-- MySQL has no admin schema, so the table is unprefixed, as tenant_egress_allow is. Safe to run
-- twice: CREATE TABLE IF NOT EXISTS is idempotent here (contrast ADD COLUMN, which MySQL 8 has no
-- IF NOT EXISTS for).
--
-- service is compared BYTE FOR BYTE (utf8mb4_bin), as 008_registered_plugins.sql:14 does for
-- plugin_name. The table default utf8mb4_0900_ai_ci folds case, so a grant for 'billing' would
-- also have admitted a separately declared 'Billing' -- while the worker's declaration map and
-- PostgreSQL's text comparison are both exact. A grant must not be wider on one dialect.
-- utf8mb4_bin is PAD SPACE ('x' = 'x '), which cannot matter here: the worker's name rule and
-- cleatctl's own charset both refuse a space, so no grant row can carry one.
CREATE TABLE IF NOT EXISTS tenant_service_grants (
  tenant_id char(36) NOT NULL,
  service varchar(255) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  created_at timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (tenant_id, service),
  CONSTRAINT tenant_service_grants_ibfk_1 FOREIGN KEY (tenant_id)
      REFERENCES tenants (tenant_id) ON DELETE CASCADE
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
