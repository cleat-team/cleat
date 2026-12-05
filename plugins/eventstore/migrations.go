package eventstore

import "github.com/cleat-team/cleat/plugin"

// Migrations returns the database schema for event streams. Tables are
// idempotent (IF NOT EXISTS) and safe to run multiple times.
func (p *Plugin) Migrations() []plugin.Migration {
	return []plugin.Migration{
		{
			Version: 1,
			Up: `
				CREATE TABLE IF NOT EXISTS event_stream (
					tenant_id   UUID NOT NULL,
					stream_id   TEXT NOT NULL,
					sequence    BIGINT NOT NULL,
					event       JSONB NOT NULL,
					created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
					PRIMARY KEY (tenant_id, stream_id, sequence)
				);

				CREATE INDEX IF NOT EXISTS idx_event_stream_lookup
					ON event_stream (tenant_id, stream_id, sequence);
			`,
			UpMySQL: `
				CREATE TABLE IF NOT EXISTS event_stream (
					tenant_id   CHAR(36) NOT NULL,
					stream_id   VARCHAR(255) NOT NULL,
					sequence    BIGINT NOT NULL,
					event       JSON NOT NULL,
					created_at  TIMESTAMP(6) NOT NULL DEFAULT NOW(6),
					PRIMARY KEY (tenant_id, stream_id, sequence)
				);

				SET @idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'event_stream' AND index_name = 'idx_event_stream_lookup');
				SET @ddl := IF(@idx = 0, 'CREATE INDEX idx_event_stream_lookup ON event_stream (tenant_id, stream_id, sequence)', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;
			`,
			UpMSSQL: `
				IF NOT EXISTS (SELECT 1 FROM sys.tables WHERE name = 'event_stream')
				CREATE TABLE event_stream (
					tenant_id   UNIQUEIDENTIFIER NOT NULL,
					stream_id   NVARCHAR(255) NOT NULL,
					sequence    BIGINT NOT NULL,
					event       NVARCHAR(MAX) NOT NULL,
					created_at  DATETIMEOFFSET NOT NULL DEFAULT SYSUTCDATETIME(),
					PRIMARY KEY (tenant_id, stream_id, sequence)
				);

				IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_event_stream_lookup' AND object_id = OBJECT_ID('event_stream'))
				CREATE INDEX idx_event_stream_lookup
					ON event_stream (tenant_id, stream_id, sequence);
			`,
			Down: `
				DROP TABLE IF EXISTS event_stream;
			`,
		},
		{
			// Tenant isolation for event_stream. cleat#1512.
			//
			// A NEW VERSION, NEVER AN EDIT TO v1. A recorded migration never
			// runs again, so editing v1 would protect databases created after
			// this lands and leave every existing one open.
			//
			// Up and Down are empty on purpose. The runtime emits ENABLE /
			// FORCE / the policy from TenantScoped (plugin.applyTenantScoping),
			// using cleat.tenant_row_is_visible so a sweep that named itself
			// through plugin.AcrossAllTenants is admitted and an unmarked one
			// still fails closed. There is no statement for an author to write
			// and no policy an author could drop -- the runtime owns it. On
			// MySQL and SQL Server this version is recorded and installs
			// nothing, which is what the field means.
			//
			// EVERY ACCESS SITE MUST CARRY A TENANT, because the policy calls
			// cleat.assert_tenant_set(), which RAISEs when none is in scope.
			// There are five, and they fall into three kinds rather than the
			// two cleat#1512's table implies:
			//
			//   - the cleanup in background.go, which is genuinely global and
			//     says so via plugin.AcrossAllTenants;
			//   - three handlers in routes.go on r.Context(), which the auth
			//     middleware has already populated (auth/middleware.go:108);
			//   - the poll loop inside handleSSE, which LOOKS like a background
			//     loop -- a 1s ticker inside for/select -- and is not. Its ctx
			//     is r.Context(), so it already carries the tenant. Marking it
			//     would silently widen every SSE read to every tenant, which is
			//     the class of answer this mechanism exists to make impossible.
			//
			// eventstore registered no host calls when this migration was
			// written; the host functions added by cleat#4518 S4 run on a
			// context the engine tenant-scopes
			// (engine/plugin_call_context.go), so the cleat#1492 path that
			// featureflags needed does not arise here.
			Version:      2,
			TenantScoped: []string{"event_stream"},
		},
		{
			// A caller's JSON is stored as TEXT on MySQL, as it already is on
			// SQL Server.
			//
			// cleat#1622, the plugin half of cleat#1022. MySQL's JSON type
			// keeps an integer as INT64 or UINT64 and falls back to DOUBLE
			// when it fits neither, so a value outside [-2^63, 2^64-1] -- and
			// any decimal needing more precision than a float64 holds -- is
			// REWRITTEN on the way in. Nothing errors, and the result is still
			// valid JSON of the right shape:
			//
			//     sent    {"x":123456789012345678901234567890}
			//     stored  {"x": 1.2345678901234566e29}
			//
			// The narrowing belongs to the JSON TYPE, not to any column: the
			// same INSERT into a TEXT column in the same row keeps the digits.
			// This is migrations/mysql/070 applied to eventstore, including the
			// CHECK that restores the validation LONGTEXT gives up.
			//
			// The CHECK is not optional: dropping to LONGTEXT surrenders the
			// JSON type's validation, and invalid JSON would become storable
			// where the column refuses it today. JSON_VALID restores that and
			// nothing else. It is parsed and IGNORED before MySQL 8.0.16, a
			// pre-existing dependency this repo already has.
			//
			// Existing rows are untouched and already-degraded values stay as
			// they are -- the digits were lost at write time and there is
			// nothing to recover. What changes is every write from here on.
			//
			// PostgreSQL and SQL Server need nothing: JSONB preserves, and
			// SQL Server has always used NVARCHAR(MAX) + ISJSON here.
			Version:         3,
			Up:              "",
			DialectSpecific: "MySQL only: converting this plugin's JSON columns to LONGTEXT. PostgreSQL's JSONB preserves a large number already and SQL Server has always used NVARCHAR(MAX) here, so neither has anything to do and an arm for them would be a statement that must not exist. cleat#1622.",
			UpMySQL: `
				ALTER TABLE event_stream
					MODIFY event LONGTEXT NOT NULL;

				ALTER TABLE event_stream
					ADD CONSTRAINT ck_event_stream_event CHECK (JSON_VALID(event));
			`,
			// Reversal is MySQL-only because the change is. It restores the
			// JSON type and with it the narrowing -- a value stored intact
			// while this migration was applied is rewritten by the ALTER
			// itself, so this is lossy and is only here because a migration
			// that writes SQL must be reversible.
			DownMySQL: `
				ALTER TABLE event_stream
					DROP CONSTRAINT ck_event_stream_event;

				ALTER TABLE event_stream
					MODIFY event JSON NOT NULL;
			`,
		},
		{
			// cleat#2268 (follow-up to cleat#2260/#2265): replaces the
			// read-MAX(sequence)-then-insert-with-retry shape with real
			// per-stream serialization. See queries.go's upsertStreamHead for
			// the mechanism. event_stream_head holds one row per stream; the
			// row lock an UPSERT takes on it is held for the lifetime of the
			// enclosing transaction, so a second concurrent appender to the
			// SAME stream blocks on that row until the first commits, instead
			// of racing a read against the same MAX(sequence) and retrying on
			// a duplicate-key error. Appends to DIFFERENT streams share no
			// row and don't contend at all.
			//
			// The backfill seeds head_sequence from each existing stream's
			// current MAX(sequence) so the first post-migration append to an
			// already-populated stream continues from the right value rather
			// than colliding with sequence 1, which event_stream's own
			// primary key already has for any stream with history. A
			// genuinely new stream has no event_stream row yet, so the
			// backfill has nothing to seed for it; its head row is created on
			// first append by the same UPSERT every append already uses.
			//
			// RunMigrations wraps each version in one tx, and on Postgres
			// and SQL Server DDL is transactional, so a failure here rolls
			// back the CREATE TABLE too and the version is retried cleanly,
			// never partially applied. MySQL's CREATE TABLE commits
			// implicitly -- a crash between it and the backfill below
			// leaves the table present and empty, and a retry re-runs the
			// backfill against it. That is why the MySQL backfill below is
			// ON DUPLICATE KEY UPDATE rather than a bare INSERT: a bare one
			// would die on the PRIMARY key the first retry, leaving the
			// worker unable to boot (cleat-review, cleat#2268 round 1).
			// VALUES(head_sequence) is deprecated as of MySQL 8.0.20 in
			// favour of a row alias (coordinator, cleat#2268 round 2) --
			// still kept here because the alias form only parses directly
			// after a VALUES(...) list, not after an INSERT ... SELECT ...
			// GROUP BY (measured: MySQL rejects "AS new_head" there with a
			// syntax error). VALUES() still works on the pinned 8.4.11 and
			// is not scheduled for removal.
			Version: 4,
			Up: `
				CREATE TABLE IF NOT EXISTS event_stream_head (
					tenant_id     UUID NOT NULL,
					stream_id     TEXT NOT NULL,
					head_sequence BIGINT NOT NULL,
					PRIMARY KEY (tenant_id, stream_id)
				);

				INSERT INTO event_stream_head (tenant_id, stream_id, head_sequence)
				SELECT tenant_id, stream_id, MAX(sequence)
				FROM event_stream
				GROUP BY tenant_id, stream_id;
			`,
			UpMySQL: `
				CREATE TABLE IF NOT EXISTS event_stream_head (
					tenant_id     CHAR(36) NOT NULL,
					stream_id     VARCHAR(255) NOT NULL,
					head_sequence BIGINT NOT NULL,
					PRIMARY KEY (tenant_id, stream_id)
				);

				INSERT INTO event_stream_head (tenant_id, stream_id, head_sequence)
				SELECT tenant_id, stream_id, MAX(sequence)
				FROM event_stream
				GROUP BY tenant_id, stream_id
				ON DUPLICATE KEY UPDATE
					head_sequence = GREATEST(head_sequence, VALUES(head_sequence));
			`,
			UpMSSQL: `
				IF NOT EXISTS (SELECT 1 FROM sys.tables WHERE name = 'event_stream_head')
				CREATE TABLE event_stream_head (
					tenant_id     UNIQUEIDENTIFIER NOT NULL,
					stream_id     NVARCHAR(255) NOT NULL,
					head_sequence BIGINT NOT NULL,
					PRIMARY KEY (tenant_id, stream_id)
				);

				INSERT INTO event_stream_head (tenant_id, stream_id, head_sequence)
				SELECT tenant_id, stream_id, MAX(sequence)
				FROM event_stream
				GROUP BY tenant_id, stream_id;
			`,
			Down: `
				DROP TABLE IF EXISTS event_stream_head;
			`,
			DownMySQL: `
				DROP TABLE IF EXISTS event_stream_head;
			`,
			DownMSSQL: `
				IF EXISTS (SELECT 1 FROM sys.tables WHERE name = 'event_stream_head')
				DROP TABLE event_stream_head;
			`,
			TenantScoped: []string{"event_stream_head"},
		},
		{
			// The append dedup token, and the token SWEEP's only table.
			// cleat#4518 S4.
			//
			// One row per (tenant, token): a token is a namespaced hash of the
			// caller's (tenant, function, workflow, run, step), derived in
			// host_functions.go. The row is inserted as the FIRST statement of
			// appendOnce's transaction with a NULL result, and updated with the
			// assigned sequence once the event is written; both commit together,
			// so a committed row's result is never NULL. A duplicate insert is
			// how a re-execution is recognised -- it means the step already ran,
			// and the stored answer is replayed instead of writing a second
			// event.
			//
			// MIRRORS kv_dedup (plugins/kvstore/migrations.go, Version 4),
			// deliberately: the same token construction (SHA-256 hex, 64 ASCII
			// bytes), the same 30-day retention swept by the plugin's existing
			// Run (background.go's sweepDedupTokens), and the same per-dialect
			// types. The MySQL result column is LONGTEXT rather than JSON for
			// the reason v3 records above: MySQL's JSON type narrows large
			// numbers on the way in, and this column stores a JSON answer.
			//
			// THE VERSION IS RECORDED ONCE AND NEVER EDITED. A recorded
			// migration never runs again, so editing this one would protect
			// databases created after the edit and leave every existing one
			// without the table. No guard checks this number; it was read at the
			// head (Versions 1-4 existed) and must stay 5 forever.
			//
			// The age index is the sweep's ONLY predicate. On MySQL it is inline
			// because MySQL has no CREATE INDEX IF NOT EXISTS; on PostgreSQL and
			// SQL Server it is a separately guarded statement, matching each
			// arm's idempotency guard.
			Version: 5,
			Up: `
				CREATE TABLE IF NOT EXISTS event_stream_dedup (
					tenant_id   UUID NOT NULL,
					token       VARCHAR(64) NOT NULL,
					result      JSONB NULL,
					created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
					PRIMARY KEY (tenant_id, token)
				);

				CREATE INDEX IF NOT EXISTS idx_event_stream_dedup_created_at
					ON event_stream_dedup (created_at);
			`,
			UpMySQL: `
				CREATE TABLE IF NOT EXISTS event_stream_dedup (
					tenant_id   CHAR(36) NOT NULL,
					token       VARCHAR(64) NOT NULL,
					result      LONGTEXT NULL,
					created_at  TIMESTAMP(6) NOT NULL DEFAULT NOW(6),
					PRIMARY KEY (tenant_id, token),
					INDEX idx_event_stream_dedup_created_at (created_at)
				);
			`,
			UpMSSQL: `
				IF NOT EXISTS (SELECT 1 FROM sys.tables WHERE name = 'event_stream_dedup')
				CREATE TABLE event_stream_dedup (
					tenant_id   UNIQUEIDENTIFIER NOT NULL,
					token       NVARCHAR(64) NOT NULL,
					result      NVARCHAR(MAX) NULL,
					created_at  DATETIMEOFFSET NOT NULL DEFAULT SYSUTCDATETIME(),
					PRIMARY KEY (tenant_id, token)
				);
				IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_event_stream_dedup_created_at' AND object_id = OBJECT_ID('event_stream_dedup'))
				CREATE INDEX idx_event_stream_dedup_created_at ON event_stream_dedup (created_at);
			`,
			Down: `
				DROP TABLE IF EXISTS event_stream_dedup;
			`,
			DownMySQL: `
				DROP TABLE IF EXISTS event_stream_dedup;
			`,
			DownMSSQL: `
				IF EXISTS (SELECT 1 FROM sys.tables WHERE name = 'event_stream_dedup')
				DROP TABLE event_stream_dedup;
			`,
			TenantScoped: []string{"event_stream_dedup"},
		},
	}
}
