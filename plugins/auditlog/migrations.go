package auditlog

import "github.com/cleat-team/cleat/plugin"

// Migrations returns the database schema for audit events.
func (p *Plugin) Migrations() []plugin.Migration {
	return []plugin.Migration{
		{
			Version: 1,
			Up: `
				CREATE TABLE IF NOT EXISTS audit_events (
					id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
					tenant_id   UUID NOT NULL,
					timestamp   TIMESTAMPTZ NOT NULL DEFAULT now(),
					method      TEXT NOT NULL,
					path        TEXT NOT NULL,
					status_code INTEGER,
					user_id     TEXT,
					ip_address  TEXT,
					user_agent  TEXT,
					duration_ms INTEGER,
					metadata    JSONB DEFAULT '{}'
				);

				CREATE INDEX IF NOT EXISTS idx_audit_events_tenant_ts
					ON audit_events (tenant_id, timestamp DESC);
				CREATE INDEX IF NOT EXISTS idx_audit_events_tenant_path
					ON audit_events (tenant_id, path);
				CREATE INDEX IF NOT EXISTS idx_audit_events_tenant_method
					ON audit_events (tenant_id, method);
			`,
			UpMySQL: `
				CREATE TABLE IF NOT EXISTS audit_events (
					id          CHAR(36) PRIMARY KEY,
					tenant_id   CHAR(36) NOT NULL,
					` + "`" + `timestamp` + "`" + ` TIMESTAMP(6) NOT NULL DEFAULT NOW(6),
					method      VARCHAR(255) NOT NULL,
					path        VARCHAR(700) NOT NULL,
					status_code INT,
					user_id     TEXT,
					ip_address  TEXT,
					user_agent  TEXT,
					duration_ms INT,
					metadata    JSON DEFAULT ('{}')
				);

				SET @idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_ts');
				SET @ddl := IF(@idx = 0, 'CREATE INDEX idx_audit_events_tenant_ts ON audit_events (tenant_id, ` + "`" + `timestamp` + "`" + ` DESC)', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_path');
				SET @ddl := IF(@idx = 0, 'CREATE INDEX idx_audit_events_tenant_path ON audit_events (tenant_id, path)', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_method');
				SET @ddl := IF(@idx = 0, 'CREATE INDEX idx_audit_events_tenant_method ON audit_events (tenant_id, method)', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;
			`,
			UpMSSQL: `
				IF NOT EXISTS (SELECT 1 FROM sys.tables WHERE name = 'audit_events')
				CREATE TABLE audit_events (
					id          UNIQUEIDENTIFIER PRIMARY KEY DEFAULT NEWID(),
					tenant_id   UNIQUEIDENTIFIER NOT NULL,
					[timestamp] DATETIMEOFFSET NOT NULL DEFAULT SYSUTCDATETIME(),
					method      NVARCHAR(255) NOT NULL,
					path        NVARCHAR(900) NOT NULL,
					status_code INT,
					user_id     NVARCHAR(MAX),
					ip_address  NVARCHAR(MAX),
					user_agent  NVARCHAR(MAX),
					duration_ms INT,
					metadata    NVARCHAR(MAX) DEFAULT ('{}')
				);

				IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_audit_events_tenant_ts' AND object_id = OBJECT_ID('audit_events'))
				CREATE INDEX idx_audit_events_tenant_ts ON audit_events (tenant_id, [timestamp] DESC);
				IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_audit_events_tenant_path' AND object_id = OBJECT_ID('audit_events'))
				CREATE INDEX idx_audit_events_tenant_path ON audit_events (tenant_id, path);
				IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_audit_events_tenant_method' AND object_id = OBJECT_ID('audit_events'))
				CREATE INDEX idx_audit_events_tenant_method ON audit_events (tenant_id, method);
			`,
			Down: `
				DROP TABLE IF EXISTS audit_events;
			`,
		},
		{
			// Tenant isolation for audit_events. cleat#1278.
			//
			// A separate version rather than a TenantScoped on v1, for the
			// reason kvstore's v2 gives: v1 is already recorded as applied
			// wherever auditlog runs, and a recorded migration never runs
			// again -- editing it would protect new databases and leave every
			// existing one open.
			//
			// WHAT MAKES THIS ONE DIFFERENT FROM kvstore, AND WHY IT IS THE
			// TEMPLATE TO COPY. kvstore qualified because every one of its
			// access sites is request-scoped; its own comment says a plugin
			// that also sweeps from a background loop "cannot adopt this yet".
			// auditlog does sweep, and adopts it anyway, because the policy is
			// not the obstacle -- an unnamed sweep is. The two non-request
			// writers were resolved in OPPOSITE directions, and telling them
			// apart is the whole judgement:
			//
			//	cleanupRetention  deletes by timestamp for everyone. Genuinely
			//	                  cross-tenant, so it names itself with
			//	                  plugin.AcrossAllTenants and the policy lifts.
			//
			//	recordAudit       writes ONE tenant's row and had the tenant in
			//	                  hand the whole time -- it built its insert
			//	                  context from context.Background() to survive a
			//	                  cancelled request, and dropped the tenant on
			//	                  the way. That is a LOST tenant, not a
			//	                  cross-tenant operation. It carries the tenant
			//	                  now.
			//
			// Bypassing in the second case would have worked, passed every
			// test, and silently disabled isolation for every audit write --
			// which is the failure this mechanism exists to make impossible.
			// Reach for AcrossAllTenants only when there is no tenant to be
			// had, never when there is one that went missing.
			//
			// Up is empty on purpose: the policy is emitted by the runtime from
			// TenantScoped. On MySQL and SQL Server this version is recorded
			// and does nothing, which is what the field documents.
			Version:      2,
			TenantScoped: []string{"audit_events"},
		},
		{
			// The per-tenant hash chain (cleat#2047). See chain.go for what is hashed.
			//
			// seq, prev_hash and row_hash are NULLABLE: a row written before this
			// version has none, and is reported by verify as unchained rather than
			// broken. 0.3.0 needs a fresh database, so on a real deployment they are
			// filled for every row.
			//
			// UNIQUE (tenant_id, seq) is what makes a forked chain impossible to
			// store: two appenders that both read the same head cannot both insert
			// seq+1. PostgreSQL and MySQL let a unique index hold many NULLs, so the
			// unchained rows do not collide there; SQL Server treats NULLs as equal,
			// so its index is filtered to chained rows.
			//
			// audit_chain_heads has one row per tenant: the last seq and hash, and the
			// floor (floor_ts is the UTC epoch-microsecond timestamp of the last row
			// retention removed, so a floor that covers rows too young to have
			// expired can be seen). The head row is also the per-tenant lock (SELECT ... FOR UPDATE /
			// UPDLOCK), which is why it is a table and not an advisory lock: a chain
			// alone cannot see that its last rows were deleted, and the head can.
			// floor_seq / floor_hash record what retention removed, so that a deleted
			// prefix is a recorded fact and not a hole.
			Version: 3,
			Up: `
				ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS seq BIGINT;
				ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS prev_hash CHAR(64);
				ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS row_hash CHAR(64);

				CREATE UNIQUE INDEX IF NOT EXISTS idx_audit_events_tenant_seq
					ON audit_events (tenant_id, seq) WHERE seq IS NOT NULL;

				CREATE TABLE IF NOT EXISTS audit_chain_heads (
					tenant_id  UUID PRIMARY KEY,
					seq        BIGINT NOT NULL,
					hash       CHAR(64) NOT NULL,
					floor_seq  BIGINT NOT NULL DEFAULT 0,
					floor_hash CHAR(64) NOT NULL DEFAULT '0000000000000000000000000000000000000000000000000000000000000000',
					floor_ts   BIGINT NOT NULL DEFAULT 0
				);
			`,
			// MySQL: the timestamp column becomes DATETIME(6), holding UTC wall-clock
			// time. TIMESTAMP(6) overflows in 2038, and this is the version that
			// touches the table anyway. DATETIME does no zone conversion, so a
			// session's time_zone cannot change what a row holds. (Rows that already
			// exist are converted from the migrating session's zone; on a fresh
			// database there are none.)
			UpMySQL: `
				ALTER TABLE audit_events
					MODIFY COLUMN ` + "`" + `timestamp` + "`" + ` DATETIME(6) NOT NULL DEFAULT (UTC_TIMESTAMP(6));

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND column_name = 'seq');
				SET @ddl := IF(@col = 0, 'ALTER TABLE audit_events ADD COLUMN seq BIGINT NULL', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND column_name = 'prev_hash');
				SET @ddl := IF(@col = 0, 'ALTER TABLE audit_events ADD COLUMN prev_hash CHAR(64) NULL', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND column_name = 'row_hash');
				SET @ddl := IF(@col = 0, 'ALTER TABLE audit_events ADD COLUMN row_hash CHAR(64) NULL', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @idx := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_seq');
				SET @ddl := IF(@idx = 0, 'CREATE UNIQUE INDEX idx_audit_events_tenant_seq ON audit_events (tenant_id, seq)', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				CREATE TABLE IF NOT EXISTS audit_chain_heads (
					tenant_id  CHAR(36) PRIMARY KEY,
					seq        BIGINT NOT NULL,
					hash       CHAR(64) NOT NULL,
					floor_seq  BIGINT NOT NULL DEFAULT 0,
					floor_hash CHAR(64) NOT NULL DEFAULT '0000000000000000000000000000000000000000000000000000000000000000',
					floor_ts   BIGINT NOT NULL DEFAULT 0
				);
			`,
			UpMSSQL: `
				IF COL_LENGTH('audit_events', 'seq') IS NULL
					ALTER TABLE audit_events ADD seq BIGINT NULL, prev_hash CHAR(64) NULL, row_hash CHAR(64) NULL;

				IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_audit_events_tenant_seq' AND object_id = OBJECT_ID('audit_events'))
				CREATE UNIQUE INDEX idx_audit_events_tenant_seq ON audit_events (tenant_id, seq) WHERE seq IS NOT NULL;

				IF NOT EXISTS (SELECT 1 FROM sys.tables WHERE name = 'audit_chain_heads')
				CREATE TABLE audit_chain_heads (
					tenant_id  UNIQUEIDENTIFIER PRIMARY KEY,
					seq        BIGINT NOT NULL,
					hash       CHAR(64) NOT NULL,
					floor_seq  BIGINT NOT NULL DEFAULT 0,
					floor_hash CHAR(64) NOT NULL DEFAULT '0000000000000000000000000000000000000000000000000000000000000000',
					floor_ts   BIGINT NOT NULL DEFAULT 0
				);
			`,
			Down: `
				DROP TABLE IF EXISTS audit_chain_heads;
			`,
			TenantScoped: []string{"audit_chain_heads"},
		},
		{
			// Two chains per tenant: `access` (what the HTTP middleware records) and
			// `domain` (what a workflow's record_event writes). cleat#4543 slice S1.
			//
			// S1 is the schema and the stream-aware statements only. Nothing writes a
			// `domain` row yet, so every row and every append is `access` and nothing
			// observable changes. That is what makes it safe to ship alone: no slice
			// writes a `domain` row before every statement that reads, verifies,
			// exports or deletes a chain is stream-aware.
			//
			// The head table's primary key widens from `tenant_id` to
			// `(tenant_id, stream)`: two chains of one tenant need two heads, and the
			// head row is also the chain's lock (see chain_store.go). The events index
			// widens to match. Both keep the shape v3 gave them otherwise -- the events
			// index keeps its `WHERE seq IS NOT NULL` filter on PostgreSQL and SQL
			// Server (SQL Server treats NULLs in a unique index as equal) and is
			// unfiltered on MySQL, as v3's is.
			//
			// run_id is nullable and unindexed: S2 reads it, and an index nobody has
			// measured a query for is a cost with no evidence behind it. `stream` is
			// TEXT on PostgreSQL, as v1's user_id is; on MySQL and SQL Server it is
			// VARCHAR(16)/NVARCHAR(16) because it joins a unique index and MySQL cannot
			// index TEXT without a prefix length.
			//
			// NOT TenantScoped: both tables' policies were declared by v2 and v3, and
			// applyTenantScoping acts only on tables the CURRENT migration declares. The
			// policies bind the tenant_id column, which this version does not change.
			Version: 4,
			Up: `
				ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS stream TEXT NOT NULL DEFAULT 'access';
				ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS run_id TEXT;

				DROP INDEX IF EXISTS idx_audit_events_tenant_seq;
				CREATE UNIQUE INDEX idx_audit_events_tenant_seq
					ON audit_events (tenant_id, stream, seq) WHERE seq IS NOT NULL;

				ALTER TABLE audit_chain_heads ADD COLUMN IF NOT EXISTS stream TEXT NOT NULL DEFAULT 'access';

				ALTER TABLE audit_chain_heads
					DROP CONSTRAINT IF EXISTS audit_chain_heads_pkey,
					ADD CONSTRAINT audit_chain_heads_pkey PRIMARY KEY (tenant_id, stream);
			`,
			UpMySQL: `
				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND column_name = 'stream');
				SET @ddl := IF(@col = 0, 'ALTER TABLE audit_events ADD COLUMN stream VARCHAR(16) NOT NULL DEFAULT ''access''', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND column_name = 'run_id');
				SET @ddl := IF(@col = 0, 'ALTER TABLE audit_events ADD COLUMN run_id TEXT NULL', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @has := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_seq');
				SET @wide := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_seq' AND column_name = 'stream');
				SET @ddl := IF(@wide > 0, 'DO 0', IF(@has > 0, 'ALTER TABLE audit_events DROP INDEX idx_audit_events_tenant_seq', 'DO 0'));
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @has := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_seq');
				SET @ddl := IF(@has = 0, 'CREATE UNIQUE INDEX idx_audit_events_tenant_seq ON audit_events (tenant_id, stream, seq)', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_chain_heads' AND column_name = 'stream');
				SET @ddl := IF(@col = 0, 'ALTER TABLE audit_chain_heads ADD COLUMN stream VARCHAR(16) NOT NULL DEFAULT ''access''', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @wide := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_chain_heads' AND index_name = 'PRIMARY' AND column_name = 'stream');
				SET @has := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_chain_heads' AND index_name = 'PRIMARY');
				SET @ddl := IF(@wide > 0, 'DO 0', IF(@has > 0, 'ALTER TABLE audit_chain_heads DROP PRIMARY KEY, ADD PRIMARY KEY (tenant_id, stream)', 'ALTER TABLE audit_chain_heads ADD PRIMARY KEY (tenant_id, stream)'));
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;
			`,
			UpMSSQL: `
				IF COL_LENGTH('audit_events', 'stream') IS NULL
					ALTER TABLE audit_events ADD stream NVARCHAR(16) NOT NULL CONSTRAINT DF_audit_events_stream DEFAULT N'access';
				IF COL_LENGTH('audit_events', 'run_id') IS NULL
					ALTER TABLE audit_events ADD run_id NVARCHAR(MAX) NULL;

				IF EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_audit_events_tenant_seq' AND object_id = OBJECT_ID('audit_events'))
					AND NOT EXISTS (SELECT 1 FROM sys.index_columns ic
									  JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
									  JOIN sys.indexes i ON i.object_id = ic.object_id AND i.index_id = ic.index_id
									 WHERE i.name = 'idx_audit_events_tenant_seq' AND i.object_id = OBJECT_ID('audit_events')
									   AND c.name = 'stream')
					DROP INDEX idx_audit_events_tenant_seq ON audit_events;
				IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_audit_events_tenant_seq' AND object_id = OBJECT_ID('audit_events'))
					CREATE UNIQUE INDEX idx_audit_events_tenant_seq ON audit_events (tenant_id, stream, seq) WHERE seq IS NOT NULL;

				IF COL_LENGTH('audit_chain_heads', 'stream') IS NULL
					ALTER TABLE audit_chain_heads ADD stream NVARCHAR(16) NOT NULL CONSTRAINT DF_audit_chain_heads_stream DEFAULT N'access';

				DECLARE @pkname sysname
				SELECT @pkname = kc.name FROM sys.key_constraints kc
				 WHERE kc.parent_object_id = OBJECT_ID('audit_chain_heads') AND kc.type = 'PK'
				   AND kc.name <> 'pk_audit_chain_heads_tenant_stream'
				IF @pkname IS NOT NULL EXEC('ALTER TABLE audit_chain_heads DROP CONSTRAINT [' + @pkname + ']')
				IF NOT EXISTS (SELECT 1 FROM sys.key_constraints WHERE parent_object_id = OBJECT_ID('audit_chain_heads') AND type = 'PK')
					ALTER TABLE audit_chain_heads ADD CONSTRAINT pk_audit_chain_heads_tenant_stream PRIMARY KEY (tenant_id, stream);
			`,
			// The Down REFUSES while any `stream = 'domain'` row exists, and otherwise
			// restores v3's shape. The refusal lives here, in S1, so that S3 never
			// edits an applied migration: a domain row exists only once S3 writes one,
			// and reversal is possible only while none does.
			//
			// The guard is not a shipped constraint. PostgreSQL and MySQL add a CHECK,
			// let its validation scan refuse, and drop it again in the same reversal;
			// SQL Server raises from a row count, because its filter predicate applies
			// even to `sa` and a read with no session tenant would see nothing.
			Down: `
				ALTER TABLE audit_events NO FORCE ROW LEVEL SECURITY;
				ALTER TABLE audit_events ADD CONSTRAINT audit_events_no_domain_rows CHECK (stream = 'access');
				ALTER TABLE audit_events DROP CONSTRAINT audit_events_no_domain_rows;
				ALTER TABLE audit_events FORCE ROW LEVEL SECURITY;

				DROP INDEX IF EXISTS idx_audit_events_tenant_seq;
				CREATE UNIQUE INDEX idx_audit_events_tenant_seq
					ON audit_events (tenant_id, seq) WHERE seq IS NOT NULL;

				ALTER TABLE audit_events DROP COLUMN IF EXISTS stream;
				ALTER TABLE audit_events DROP COLUMN IF EXISTS run_id;

				ALTER TABLE audit_chain_heads DROP CONSTRAINT IF EXISTS audit_chain_heads_pkey;
				ALTER TABLE audit_chain_heads DROP COLUMN IF EXISTS stream;
				ALTER TABLE audit_chain_heads ADD CONSTRAINT audit_chain_heads_pkey PRIMARY KEY (tenant_id);
			`,
			// MySQL auto-commits DDL, so the ORDER is the safety here: both statements
			// that can refuse for a data reason (the CHECK, and the head key swap) run
			// before any column is dropped, so a failed reversal leaves a schema that
			// can be retried. Step 1 clears a CHECK left behind by a process death
			// between steps 2 and 3 (the constraint is named, so an operator can find
			// it); step 2's `stream` guard is skipped when the column is already gone,
			// which is the only way the column is absent while v4 is still recorded.
			DownMySQL: `
				SET @has := (SELECT COUNT(*) FROM information_schema.table_constraints WHERE constraint_schema = DATABASE() AND table_name = 'audit_events' AND constraint_name = 'audit_events_no_domain_rows' AND constraint_type = 'CHECK');
				SET @ddl := IF(@has > 0, 'ALTER TABLE audit_events DROP CHECK audit_events_no_domain_rows', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND column_name = 'stream');
				SET @ddl := IF(@col > 0, 'ALTER TABLE audit_events ADD CONSTRAINT audit_events_no_domain_rows CHECK (stream = ''access'')', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @has := (SELECT COUNT(*) FROM information_schema.table_constraints WHERE constraint_schema = DATABASE() AND table_name = 'audit_events' AND constraint_name = 'audit_events_no_domain_rows' AND constraint_type = 'CHECK');
				SET @ddl := IF(@has > 0, 'ALTER TABLE audit_events DROP CHECK audit_events_no_domain_rows', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @wide := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_chain_heads' AND index_name = 'PRIMARY' AND column_name = 'stream');
				SET @has := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_chain_heads' AND index_name = 'PRIMARY');
				SET @ddl := IF(@wide > 0, 'ALTER TABLE audit_chain_heads DROP PRIMARY KEY, ADD PRIMARY KEY (tenant_id)', IF(@has = 0, 'ALTER TABLE audit_chain_heads ADD PRIMARY KEY (tenant_id)', 'DO 0'));
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @wide := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_seq' AND column_name = 'stream');
				SET @ddl := IF(@wide > 0, 'ALTER TABLE audit_events DROP INDEX idx_audit_events_tenant_seq', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @has := (SELECT COUNT(*) FROM information_schema.statistics WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND index_name = 'idx_audit_events_tenant_seq');
				SET @ddl := IF(@has = 0, 'CREATE UNIQUE INDEX idx_audit_events_tenant_seq ON audit_events (tenant_id, seq)', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND column_name = 'run_id');
				SET @ddl := IF(@col > 0, 'ALTER TABLE audit_events DROP COLUMN run_id', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_events' AND column_name = 'stream');
				SET @ddl := IF(@col > 0, 'ALTER TABLE audit_events DROP COLUMN stream', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;

				SET @col := (SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'audit_chain_heads' AND column_name = 'stream');
				SET @ddl := IF(@col > 0, 'ALTER TABLE audit_chain_heads DROP COLUMN stream', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;
			`,
			// The guard cannot be a CHECK here: SQL Server's filter predicate applies
			// to `sa` too, so a read with no session tenant sees zero rows and a
			// guard built on it is silently inert. It reads through the plugin's own
			// cross-tenant bypass key, and clears that key BEFORE it raises, so a
			// fired guard leaves no bypass on the pinned session.
			//
			// The whole guard is ONE fragment (no `;` anywhere): splitStatements cuts
			// on every literal semicolon, and a cut would take @domain_rows out of
			// scope. RAISERROR rather than THROW for the same reason -- THROW requires
			// the statement before it to be semicolon-terminated, and inserting that
			// semicolon would split the fragment.
			//
			// The last five statements are one fragment on purpose: @pkname does not
			// outlive its batch. The PK lookup drops WHICHEVER key exists -- the Up's
			// `kc.name <> 'pk_audit_chain_heads_tenant_stream'` exclusion belongs to
			// the Up only; repeating it here would skip the very key that references
			// `stream` and then fail to drop the column (error 5074).
			DownMSSQL: `
				EXEC sp_set_session_context @key = N'cross_tenant', @value = N'audit-log migration 4 down'
				DECLARE @domain_rows int
				SELECT @domain_rows = COUNT(*) FROM audit_events WHERE stream = N'domain'
				EXEC sp_set_session_context @key = N'cross_tenant', @value = NULL
				IF @domain_rows > 0 RAISERROR(N'audit-log: migration 4 cannot be reversed while domain-stream rows exist', 16, 1)

				IF EXISTS (SELECT 1 FROM sys.default_constraints WHERE name = 'DF_audit_events_stream' AND parent_object_id = OBJECT_ID('audit_events'))
					ALTER TABLE audit_events DROP CONSTRAINT DF_audit_events_stream;
				IF EXISTS (SELECT 1 FROM sys.default_constraints WHERE name = 'DF_audit_chain_heads_stream' AND parent_object_id = OBJECT_ID('audit_chain_heads'))
					ALTER TABLE audit_chain_heads DROP CONSTRAINT DF_audit_chain_heads_stream;

				IF EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_audit_events_tenant_seq' AND object_id = OBJECT_ID('audit_events'))
					AND EXISTS (SELECT 1 FROM sys.index_columns ic
								  JOIN sys.columns c ON c.object_id = ic.object_id AND c.column_id = ic.column_id
								  JOIN sys.indexes i ON i.object_id = ic.object_id AND i.index_id = ic.index_id
								 WHERE i.name = 'idx_audit_events_tenant_seq' AND i.object_id = OBJECT_ID('audit_events')
								   AND c.name = 'stream')
					DROP INDEX idx_audit_events_tenant_seq ON audit_events;
				IF NOT EXISTS (SELECT 1 FROM sys.indexes WHERE name = 'idx_audit_events_tenant_seq' AND object_id = OBJECT_ID('audit_events'))
					CREATE UNIQUE INDEX idx_audit_events_tenant_seq ON audit_events (tenant_id, seq) WHERE seq IS NOT NULL;

				IF COL_LENGTH('audit_events', 'run_id') IS NOT NULL ALTER TABLE audit_events DROP COLUMN run_id;
				IF COL_LENGTH('audit_events', 'stream') IS NOT NULL ALTER TABLE audit_events DROP COLUMN stream;

				DECLARE @pkname sysname
				SELECT @pkname = kc.name FROM sys.key_constraints kc
				 WHERE kc.parent_object_id = OBJECT_ID('audit_chain_heads') AND kc.type = 'PK'
				IF @pkname IS NOT NULL EXEC('ALTER TABLE audit_chain_heads DROP CONSTRAINT [' + @pkname + ']')
				IF COL_LENGTH('audit_chain_heads', 'stream') IS NOT NULL ALTER TABLE audit_chain_heads DROP COLUMN stream
				IF NOT EXISTS (SELECT 1 FROM sys.key_constraints WHERE parent_object_id = OBJECT_ID('audit_chain_heads') AND type = 'PK')
					ALTER TABLE audit_chain_heads ADD CONSTRAINT pk_audit_chain_heads_tenant PRIMARY KEY (tenant_id);
			`,
		},
		{
			// cleat#3884: an audit event's metadata is stored as written on MySQL, as it already is on SQL Server
			// and, in digits, on PostgreSQL. audit_events.metadata stayed a JSON column when the event-triggers
			// plugin converted its own (cleat#1622, cleat#3873), so a number outside what MySQL's JSON type keeps
			// exactly was respelled in the stored text:
			//
			//     sent    {"x":123456789012345678901234567890}
			//     stored  {"x": 1.2345678901234566e29}
			//
			// The chain hashes the STORED text (chain_store.go reads it back before hashing), so the chain stayed
			// consistent while the record said a different number than the caller wrote. Converting the column
			// does not change that for rows already stored: their digits were lost at write time and cannot be
			// recovered, and the ALTER keeps each row's text exactly, which is what keeps them verifying. What
			// changes is every write from here on.
			//
			// LONGTEXT with the CHECK that restores the validation the JSON type gave. The column was nullable with
			// DEFAULT ('{}') and still is.
			//
			// A NEW VERSION, for the reason eventtriggers' step 13 gives: an UpMySQL added to a version MySQL has
			// already recorded would never run on a database that has migrated.
			//
			// ONE ALTER, ONE COPY. The type change and the CHECK are one statement, so the table is rebuilt once;
			// ADD CONSTRAINT ... CHECK asks for a copy on its own. ALGORITHM=COPY, LOCK=SHARED is stated outright:
			// reads continue and writers wait for the copy, and the copy scales with the table. Measured 2026-12-27
			// on MySQL 8.4.11 in a local arm64 container: 3.88 s for 500,000 rows of about 250 bytes, on a table
			// that had the columns but not the secondary indexes of the real one, so a floor and not a forecast.
			// audit_events is the plugin's largest table; size the window from its row count.
			//
			// Guarded on the column's current type, so a re-run after a crash between the ALTER and the version
			// record does nothing (MySQL DDL is not transactional).
			//
			// Not TenantScoped: the policies come from versions 2 and 3, and this step touches neither tenant_id
			// nor a policy.
			Version:         5,
			Up:              "",
			DialectSpecific: "MySQL only: PostgreSQL's JSONB already keeps the digits and SQL Server's column is NVARCHAR(MAX), so neither has anything to do. cleat#3884.",
			UpMySQL: `
				SET @typ := (SELECT DATA_TYPE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'audit_events' AND COLUMN_NAME = 'metadata');
				SET @ddl := IF(@typ = 'json', 'ALTER TABLE audit_events MODIFY metadata LONGTEXT NULL DEFAULT (''{}''), ADD CONSTRAINT ck_audit_events_metadata CHECK (metadata IS NULL OR JSON_VALID(metadata)), ALGORITHM=COPY, LOCK=SHARED', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;
			`,
			// Reversal restores the JSON type and with it the narrowing: a value stored intact while this step was
			// applied is rewritten by the ALTER itself, so this is lossy, and it changes what the chain's stored
			// text is for any row that held such a number. It costs the same copy.
			DownMySQL: `
				SET @typ := (SELECT DATA_TYPE FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = 'audit_events' AND COLUMN_NAME = 'metadata');
				SET @ddl := IF(@typ <> 'json', 'ALTER TABLE audit_events DROP CONSTRAINT ck_audit_events_metadata, MODIFY metadata JSON NULL DEFAULT (''{}''), ALGORITHM=COPY, LOCK=SHARED', 'DO 0');
				PREPARE stmt FROM @ddl; EXECUTE stmt; DEALLOCATE PREPARE stmt;
			`,
		},
	}
}
