-- cleat#4946 slice 3b: each use of the capability-admission override.
--
-- See migrations/postgres/029 for the full reasoning; this is the same change. A deploy through
-- POST /api/definitions refuses a module requiring a call.* id no worker has ever served, and
-- allow_missing_capabilities: true overrides that refusal; each use is recorded here BEFORE the
-- definition is written, and a deploy whose row cannot be written is refused.
--
-- MySQL has no schemas, so the table is unprefixed, like workers, registered_plugins and
-- plugin_dep_overrides. CREATE TABLE IF NOT EXISTS is already safe to run twice.
--
-- definition_name is utf8mb4_0900_bin, the collation migration 012 gave every stored definition
-- name (and plugin_dep_overrides.definition_name): NO PAD byte comparison. The default would
-- fold case and accent, so this audit record would be the one definition-name column that
-- disagrees with the schema's rule. For_tenant_id keeps the default collation, as the sibling
-- audit table's does: nothing looks either up by it.
--
-- MySQL has no per-table privilege model here, so "nothing updates or deletes" is the comment
-- and the test, as migrations/mysql/008 says for plugin_dep_overrides.
CREATE TABLE IF NOT EXISTS capability_admission_overrides (
  override_id          varchar(64) NOT NULL,
  occurred_at          timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  for_tenant_id        varchar(64) NOT NULL,
  definition_name      varchar(255) COLLATE utf8mb4_0900_bin NOT NULL,
  definition_version   int NOT NULL,
  via                  varchar(64) NOT NULL,
  actor                varchar(255) NOT NULL DEFAULT '',
  missing_capabilities text NOT NULL,
  PRIMARY KEY (override_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
