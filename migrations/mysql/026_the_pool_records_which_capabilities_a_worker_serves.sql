-- cleat#4946 slice 3a: which call.* capability ids some worker in the pool has ever served.
--
-- See migrations/postgres/028 for the full reasoning; this is the same change. The deploy
-- admission check (design tier-capabilities.md §9.9) needs a pool-wide fact that outlives a
-- worker's row, the whole tuple (capability_id, state, disabled_by) is the key so a restart
-- that flips an id from served to disabled cannot erase the earlier row, and the write is
-- insert-if-absent.
--
-- MySQL has no schemas, so the table is unprefixed, like workers and registered_plugins.
-- CREATE TABLE IF NOT EXISTS is already safe to run twice, so no guard procedure is needed.
--
-- capability_id and state are compared BYTE FOR BYTE (utf8mb4_bin). The default collation
-- folds case, and this record is matched against a worker's own exact id, so the record must
-- agree with the worker byte for byte. disabled_by keeps the default collation: its value is a
-- closed constant written by this code (today exactly one string, --enable-workflow-fetch),
-- and one value cannot collide with itself under a case-folding collation.
--
-- MySQL has no per-table privilege model here, so "nothing deletes from this table" is the
-- comment and the test, as migrations/mysql/008 says for registered_plugins.
CREATE TABLE IF NOT EXISTS registered_capabilities (
  capability_id varchar(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  state         varchar(16) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  disabled_by   varchar(128) NOT NULL DEFAULT '',
  first_seen_at timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  last_seen_at  timestamp(6) NOT NULL DEFAULT CURRENT_TIMESTAMP(6),
  PRIMARY KEY (capability_id, state, disabled_by),
  CONSTRAINT ck_registered_capabilities_state CHECK (state IN ('served', 'disabled'))
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
