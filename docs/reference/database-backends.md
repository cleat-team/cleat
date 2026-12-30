# Database Backends

> Corrected 2026-08-09: every `internal/host/...` path below has been
> `engine/...` since commit `3eeb74e` (2026-06-01) — see CLAUDE.md's note on
> paths in older commits. This included four `go test ./internal/host/...`
> commands that could not run at all. Also corrected the PostgreSQL minimum
> version (was "14+", `tiers.yaml` grants `>=16` as of 2026-08-08) and the
> `WorkflowStore` method count (was "74", actually 97 as of 2026-08-09 —
> `awk '/type WorkflowStore interface/,/^}/' engine/store_interface.go | grep
> -cE '^\s+[A-Za-z][A-Za-z0-9_]*\('`).

Cleat's durable workflow engine runs on three production-quality relational
database backends. All three provide the full `WorkflowStore` interface
(97 methods) behind a common `StoreFactory` abstraction — application code
never needs to know which database is in use. Choose the backend that fits
your existing infrastructure.

---

## 1. Overview

The `WorkflowStore` interface (`engine/db.go`) defines every operation
the engine needs: workflow lifecycle, event history, signals, scheduling,
promises, concurrency control, version management, memory statistics, and
tenant isolation. Each backend has a complete implementation:

- **PostgreSQLStore** (`engine/db.go`) — the original implementation
- **MySQLStore** (`engine/mysql_store.go`) — MySQL 8.0+, MariaDB 10.6+
- **MSSQLStore** (`engine/mssql_store.go`) — SQL Server 2022+, Azure SQL

Each backend also has a `StoreFactory` that encapsulates connection management,
schema setup, and tenant isolation:

- `PostgresStoreFactory` — takes an open `*sql.DB` and optional schema name
- `MySQLStoreFactory` — manages per-tenant databases with dedicated connection pools
- `MSSQLStoreFactory` — wraps connections with RLS session context

```go
type StoreFactory interface {
    OpenStore(ctx context.Context, tenantID string, taskQueues ...string) (WorkflowStore, io.Closer, error)
    DriverName() string       // "postgres", "mysql", or "mssql"
    Dialect() Dialect         // DialectPostgres, DialectMySQL, or DialectMSSQL
}
```

---

## 2. Supported Versions

| Backend | Minimum Version | Recommended Version | Notes |
|---------|----------------|---------------------|-------|
| PostgreSQL | 16 | 16 | RLS, `SKIP LOCKED`, `gen_random_uuid()`, and `JSONB` all available since 9.5+, and nothing in the codebase checks `server_version`. `tiers.yaml` (DECIDED 2026-08-08) states the claim as 16+ because that is what CI has ever actually tested, not because anything below it is known to fail — see `tiers.yaml`'s `dialect_versions` comment for the full reasoning. |
| MySQL | 8.0 | 8.4 | `SKIP LOCKED` requires 8.0+. `NOW(6)` for microsecond precision. |
| MariaDB | 10.6 | 11.x | Tested alongside MySQL 8.4. Supports `SKIP LOCKED`. Does not support RLS. |
| SQL Server | 2022 | 2022 | `ISJSON(x, VALUE)` — used by the payload CHECK constraints and, since `019_a_json_scalar_result_is_stored.sql`, the three `result` ones, so a JSON scalar is accepted, as PostgreSQL and MySQL do — requires 2022. Azure SQL Database fully supported. See IMPROVEMENT-PLAN §3.18. |

---

## 3. Feature Comparison

| Capability | PostgreSQL | MySQL 8.0+ / MariaDB | SQL Server 2022+ |
|------------|-----------|----------------------|-------------------|
| **Tenant isolation** | RLS via `set_config()` + `CREATE POLICY` | Separate database per tenant (application-level `WHERE tenant_id = ?`) | RLS via `sp_set_session_context()` + `CREATE SECURITY POLICY` |
| **Atomic claim read** | `UPDATE ... RETURNING *` (single statement) | SELECT + UPDATE + SELECT (three statements in a transaction) | `UPDATE ... OUTPUT INSERTED.*` (single statement) |
| **Skip locked rows** | `FOR UPDATE SKIP LOCKED` | `FOR UPDATE SKIP LOCKED` | `WITH (READPAST, UPDLOCK, ROWLOCK)` |
| **JSON querying** | `JSONB` with full operators (`->`, `->>`, `@>`, `?`) | `JSON` with `JSON_EXTRACT`, `JSON_UNQUOTE` | `NVARCHAR(MAX)` with `JSON_VALUE`, `JSON_QUERY` |
| **Full-text search** | `tsvector` / `tsquery` | `MATCH ... AGAINST` (FULLTEXT index) | `CONTAINS` / `FREETEXT` (full-text indexes) |
| **Native SHA-256** | `digest(x, 'sha256')` via pgcrypto | Not available (computed in Go) | `HASHBYTES('SHA2_256', x)` |
| **Native percentiles** | `percentile_cont()` | Not available (computed in Go) | `PERCENTILE_CONT()` |
| **Partial indexes** | `CREATE INDEX ... WHERE ...` | Not supported | `CREATE INDEX ... WHERE ...` (filtered indexes) |
| **Upsert** | `ON CONFLICT DO UPDATE` / `DO NOTHING` | `ON DUPLICATE KEY UPDATE` / `INSERT IGNORE` | `MERGE` / `INSERT ... WHERE NOT EXISTS` |
| **Event idempotency** | `ON CONFLICT DO NOTHING` | `INSERT IGNORE` | `INSERT ... SELECT ... WHERE NOT EXISTS` |
| **Signal upsert** | `ON CONFLICT DO UPDATE` | `ON DUPLICATE KEY UPDATE` | `MERGE` |
| **Timestamp precision** | `TIMESTAMPTZ` (microsecond) | `TIMESTAMP(6)` (microsecond) | `DATETIMEOFFSET` (100 nanosecond) |
| **UUID generation** | `gen_random_uuid()` or Go-side | Go-side only | `NEWID()` or Go-side |
| **Full WorkflowStore** | 74/74 methods | 74/74 methods | 74/74 methods |
| **Migration files** | 10 | 10 | 10 |
| **CI-tested** | Yes (primary) | Yes (dedicated workflow) | Yes (dedicated workflow) |

---

## 4. Configuration Per Backend

### 4.1 PostgreSQL

**Connection string format (DSN):**

```
postgres://username:password@host:port/dbname?sslmode=disable&search_path=public
```

Examples:

```
postgres://cleat:cleat@localhost:5432/cleat?sslmode=disable
postgres://cleat:cleat@postgres:5432/cleat?sslmode=disable
postgres://cleat:cleat@cleat-db.internal:5432/cleat?sslmode=require&search_path=cleat
```

**Environment variable (used by tests):**

```
CLEAT_TEST_POSTGRES=postgres://cleat:cleat@localhost:5432/cleat?sslmode=disable
```

Fallback: `CLEAT_TEST_DB`, then `postgres://localhost:5432/cleat?sslmode=disable`.

**Go driver:**

```go
import _ "github.com/lib/pq"
```

**Factory setup:**

```go
// NewPostgresStoreFactory takes an already-open *sql.DB and a schema name.
// The schemaName defaults to "public" if empty.
factory := host.NewPostgresStoreFactory(db, "public")

// OpenStore creates a PostgresStore scoped to the given tenant.
// It creates the schema if needed (CREATE SCHEMA IF NOT EXISTS).
store, closer, err := factory.OpenStore(ctx, tenantID, "default")
defer closer.Close()
```

**Key connection pool parameters (set on `*sql.DB`):**

| Parameter | Recommended | Notes |
|-----------|-------------|-------|
| `SetMaxOpenConns` | 25 | Per connection pool; tune based on workload concurrency. |
| `SetMaxIdleConns` | 10 | Keep idle connections ready to avoid connection storms on the database. |
| `SetConnMaxLifetime` | 30 minutes | Prevent stale connections from accumulating. |
| `SetConnMaxIdleTime` | 5 minutes | Close idle connections during lulls. |

**Docker Compose:**

```yaml
postgres:
  image: postgres:16
  container_name: cleat-postgres
  environment:
    POSTGRES_USER: cleat
    POSTGRES_PASSWORD: cleat
    POSTGRES_DB: cleat
  ports:
    - "5432:5432"
  healthcheck:
    test: ["CMD-SHELL", "pg_isready -U cleat -d cleat"]
    interval: 3s
    timeout: 5s
    retries: 10
    start_period: 10s
  volumes:
    - pgdata:/var/lib/postgresql/data
```

---

### 4.2 MySQL / MariaDB

**Connection string format (Go MySQL driver DSN):**

```
username:password@tcp(host:port)/dbname?parseTime=true&multiStatements=true&charset=utf8mb4
```

Examples:

```
root:cleat@tcp(127.0.0.1:3306)/cleat?parseTime=true&multiStatements=true
cleat:cleat@tcp(mysql:3306)/cleat?parseTime=true&multiStatements=true&charset=utf8mb4
```

The `parseTime=true` parameter is required — the Go MySQL driver does not scan
`TIMESTAMP`/`DATETIME` columns into `time.Time` without it.

The `multiStatements=true` parameter is required for running migration scripts
that contain multiple SQL statements in a single `Exec`.

**Environment variable (used by tests):**

```
CLEAT_TEST_MYSQL=root:cleat@tcp(127.0.0.1:3306)/cleat?parseTime=true&multiStatements=true
```

CI uses `root:cleat@tcp(127.0.0.1:3306)/cleat` (without query parameters;
the factory adds what it needs). Tests are skipped if `CLEAT_TEST_MYSQL` is not
set.

**Go driver:**

```go
import _ "github.com/go-sql-driver/mysql"
```

**Factory setup:**

The MySQL factory uses a separate-database-per-tenant isolation model. It
requires a "master" connection (without a default database) for administrative
operations like `CREATE DATABASE`, plus a base DSN template that the factory
uses to build per-tenant connection strings.

```go
// Step 1: Open a master connection with no default database.
// The trailing slash before ? is important -- it means "no database."
masterDB, err := sql.Open("mysql", "root:cleat@tcp(127.0.0.1:3306)/?parseTime=true&multiStatements=true")

// Step 2: Create the factory with the base DSN template (also no database).
factory := host.NewMySQLStoreFactory(masterDB, "root:cleat@tcp(127.0.0.1:3306)/?parseTime=true&multiStatements=true")

// Step 3: Open a store scoped to a tenant. The factory creates the
// cleat_<tenant_id> database if it does not already exist and opens a
// dedicated connection pool for it.
store, closer, err := factory.OpenStore(ctx, tenantID, "default")
defer closer.Close()
```

The factory configures per-tenant connection pools with:

```go
tenantDB.SetMaxOpenConns(15)
tenantDB.SetMaxIdleConns(5)
tenantDB.SetConnMaxLifetime(5 * time.Minute)
```

**Key connection pool parameters:**

| Parameter | Recommended | Notes |
|-----------|-------------|-------|
| `SetMaxOpenConns` | 15 per tenant pool | MySQL connection overhead is higher than PostgreSQL; be conservative. |
| `SetMaxIdleConns` | 5 per tenant pool | Enough to avoid reconnect latency under light load. |
| `SetConnMaxLifetime` | 5 minutes | MySQL's `wait_timeout` defaults to 8 hours; shorter lifetime avoids stale connection errors. |
| `charset` | `utf8mb4` | Required for correct Unicode handling. |

**Docker Compose:**

```yaml
mysql:
  image: mysql:8.4
  container_name: cleat-mysql
  environment:
    MYSQL_ROOT_PASSWORD: cleat
    MYSQL_DATABASE: cleat
  ports:
    - "3306:3306"
  healthcheck:
    test: ["CMD", "mysqladmin", "ping", "-h", "localhost"]
    interval: 5s
    timeout: 5s
    retries: 10
    start_period: 30s
  volumes:
    - mysqldata:/var/lib/mysql
```

---

### 4.3 SQL Server

**Connection string format (URL style):**

```
sqlserver://username:password@host:port?database=dbname&connection+timeout=30&encrypt=false
```

Examples:

```
sqlserver://sa:CleatTest123!@127.0.0.1:1433?database=master&connection+timeout=30&encrypt=false
sqlserver://cleat:cleat@mssql:1433?database=cleat&connection+timeout=30&encrypt=true
```

ADO-style format (alternative):

```
Server=host,port;Database=dbname;User Id=user;Password=pass;Encrypt=false;
```

A helper function is available:

```go
func MSSQLConnectionString(host string, port int, user, password, database string) string {
    return fmt.Sprintf("sqlserver://%s:%s@%s:%d?database=%s&connection+timeout=30&encrypt=false",
        user, password, host, port, database)
}
```

**Environment variable (used by tests):**

```
CLEAT_TEST_MSSQL=sqlserver://sa:CleatTest123!@127.0.0.1:1433?database=master
```

CI uses `database=master` because the test suite creates its own tables.
For production, specify your application database. Tests are skipped if
`CLEAT_TEST_MSSQL` is not set.

**Go driver:**

```go
import _ "github.com/microsoft/go-mssqldb"
```

**Factory setup:**

The MSSQL factory manages per-tenant connection pools with RLS session context
baked into every connection. The `tenantSessionConnector` wraps the driver's
connector to call `sp_set_session_context @key=N'tenant_id', @value=N'...'`
on every new connection.

```go
factory := host.NewMSSQLStoreFactory(
    "sqlserver://sa:CleatTest123!@127.0.0.1:1433?database=cleat&connection+timeout=30",
)

// OpenStore creates a connection pool wrapped with the RLS connector.
store, closer, err := factory.OpenStore(ctx, tenantID, "default")
defer closer.Close()
```

The factory configures per-tenant connection pools with:

```go
tenantDB.SetMaxOpenConns(15)
tenantDB.SetMaxIdleConns(5)
tenantDB.SetConnMaxLifetime(5 * time.Minute)
```

**Key connection pool parameters:**

| Parameter | Recommended | Notes |
|-----------|-------------|-------|
| `SetMaxOpenConns` | 15 per tenant pool | Azure SQL Database throttles logins; stay conservative. |
| `SetMaxIdleConns` | 5 per tenant pool | Pool fragmentation is a concern with many tenants; avoid excessive idle connections. |
| `SetConnMaxLifetime` | 5 minutes | Azure SQL Gateway can drop idle connections; shorter lifetime ensures fresh connections. |
| `encrypt` | `false` for dev, `true` for production | Production should use TLS 1.2+ (Azure SQL requires it). |
| `connection+timeout` | 30 | Seconds to wait for initial connection. |

**Docker Compose:**

```yaml
mssql:
  image: mcr.microsoft.com/mssql/server:2022-latest
  container_name: cleat-mssql
  environment:
    ACCEPT_EULA: "Y"
    MSSQL_SA_PASSWORD: "CleatTest123!"
  ports:
    - "1433:1433"
  healthcheck:
    test: ["CMD", "/opt/mssql-tools18/bin/sqlcmd", "-S", "localhost", "-U", "sa", "-P", "CleatTest123!", "-Q", "SELECT 1", "-C"]
    interval: 5s
    timeout: 5s
    retries: 15
    start_period: 30s
  volumes:
    - mssqldata:/var/opt/mssql
```

---

## 5. Tenant Isolation

### PostgreSQL — Row-Level Security

PostgreSQL uses `CREATE POLICY` with a session variable for tenant isolation.
This is a true database-enforced security boundary.

**How it works:**

1. **Session setup**: Each transaction calls `set_config('cleat.tenant_id', $1, true)`
   (`engine/db.go`, `setRLSOnTx`). This sets a session-local variable
   scoped to the current transaction.

2. **RLS policies**: The PostgreSQL baseline `001_schema.sql` enables RLS on
   tenant-scoped tables and creates policies with `USING` clauses:

   ```sql
   -- ILLUSTRATION: PostgreSQL row-level security policy shape.
   ALTER TABLE workflow_instances ENABLE ROW LEVEL SECURITY;

   CREATE POLICY tenant_isolation_instances ON workflow_instances
       FOR ALL USING (
           tenant_id = COALESCE(
               current_setting('cleat.tenant_id', true),
               '00000000-0000-0000-0000-000000000000'
           )::uuid
       );
   ```

3. **Fail-closed**: If no tenant context is set, `COALESCE` falls back to the
   default tenant UUID. Only superusers bypass RLS.

4. **Schema routing** (optional): The `PostgresStoreFactory` accepts a
   `schemaName` parameter and creates the schema on demand via
   `CREATE SCHEMA IF NOT EXISTS`. PostgreSQL's `search_path` DSN parameter
   routes queries to the correct schema.

### MySQL — Separate Database per Tenant

MySQL has no row-level security. Tenant isolation is enforced at the
application layer by scoping each tenant to its own database.

**How it works:**

1. **Per-tenant databases**: The `MySQLStoreFactory` creates a database per
   tenant: `cleat_<tenant_id>` (hyphens replaced with underscores). For
   example, tenant `550e8400-e29b-41d4-a716-446655440000` gets database
   `cleat_550e8400_e29b_41d4_a716_446655440000`. The tenant id must be the
   canonical UUID form (lower-case, hyphenated, as `uuid.UUID.String()` prints
   it); any other spelling (braces, a `urn:uuid:` prefix, upper case, 32 bare
   hex digits) is refused by name rather than renamed. A MySQL database that
   was created under another spelling is no longer opened: dump it and restore
   it as `cleat_` plus the lower-case id. To look for one:
   `SELECT schema_name FROM information_schema.schemata WHERE schema_name LIKE 'cleat\_%' AND BINARY schema_name <> LOWER(schema_name);`

2. **Dedicated connection pool**: Each tenant gets its own `*sql.DB` pool
   scoped to that tenant's database. The factory opens a new pool using the
   base DSN with the tenant database name inserted.

3. **Defense-in-depth**: Even though the connection is already scoped to the
   tenant's database, all queries retain `WHERE tenant_id = ?` clauses as an
   additional safeguard.

4. **Factory API**:
   - `CreateTenantDatabase(ctx, tenantID)` creates the database and returns
     a connection pool (idempotent — `CREATE DATABASE IF NOT EXISTS`).
   - `DropTenantDatabase(tenantID)` removes the database and closes the pool.
   - `OpenStore(ctx, tenantID, taskQueues...)` calls `CreateTenantDatabase`
     if no pool exists yet.

5. **Validation**: Tenant IDs must be valid UUIDs. This prevents SQL injection
   through backtick-quoted database identifiers in `CREATE DATABASE` statements.

### SQL Server — Row-Level Security via Security Policies

SQL Server implements RLS through a security policy bound to an inline
table-valued function (TVF) that checks `SESSION_CONTEXT()`.

**How it works:**

1. **Connection-level setup**: The `tenantSessionConnector` (`engine/mssql_store.go`)
   wraps every new connection and calls
   `EXEC sp_set_session_context @key=N'tenant_id', @value=N'<tenantID>'`
   at connection open time.

2. **Per-transaction defense-in-depth**: Each transactional method also calls
   `setSessionContext(tx)` as a belt-and-suspenders approach:

   ```go
   func (s *MSSQLStore) setSessionContext(tx *sql.Tx) error {
       _, err := tx.Exec(`EXEC sp_set_session_context @key=N'tenant_id', @value=@p1`, s.tenantID)
       return err
   }
   ```

3. **Security predicate**: The inline TVF `fn_tenant_filter()` checks:

   ```sql
   CREATE FUNCTION dbo.fn_tenant_filter()
   RETURNS TABLE
   AS RETURN
       SELECT 1 AS fn_tenant_filter_result
       WHERE CAST(SESSION_CONTEXT(N'tenant_id') AS UNIQUEIDENTIFIER) = tenant_id
          OR IS_MEMBER('db_owner') = 1;
   ```

4. **Security policy binding**: Each tenant-scoped table gets filter and block
   predicates via `CREATE SECURITY POLICY` (`migrations/mssql/003_procedures.sql`).

5. **db_owner bypass**: Members of `db_owner` role bypass the filter, which
   is standard SQL Server RLS behavior.

---

## 6. Migrating Between Backends

Cleat does **not** provide a cross-database data migration tool. Migrating
between backends requires draining the workflow queue and replaying workflow
state. The `WorkflowStore` interface and schema structure are equivalent across
all backends, but data must be recreated.

### Schema parity

All three backends share the same migration structure:

```
migrations/
  postgres/       001_initial_schema.sql   through   011_add_event_checksum.sql
  mysql/          001_initial_schema.sql   through   011_add_event_checksum.sql
  mssql/          001_initial_schema.sql   through   011_add_event_checksum.sql
```

Each migration number implements the same logical schema change, adapted for
the target dialect's syntax.

### PostgreSQL to MySQL

| Consideration | Details |
|---------------|---------|
| **No RETURNING** | MySQL does not support `UPDATE ... RETURNING`. The claim pattern uses three statements (SELECT FOR UPDATE SKIP LOCKED, UPDATE, SELECT) inside a single transaction. |
| **No RLS** | Tenant isolation switches to separate databases per tenant. See Section 5. |
| **No partial indexes** | Indexes that filter by `WHERE status = 'ready'` in PostgreSQL become full indexes on `(status, next_wake_at)`. Larger index, but query plans still use them effectively. |
| **No native SHA-256** | SHA-256 hashing for idempotency keys and event checksums is computed in Go (Go standard library `crypto/sha256`). |
| **No native percentiles** | `LoadMemoryStats` loads all samples and computes percentiles in Go. |
| **JSONB becomes JSON** | MySQL JSON is a binary JSON type. Use `JSON_EXTRACT` and `JSON_UNQUOTE` instead of PostgreSQL's `->` / `->>`. |
| **TIMESTAMPTZ becomes TIMESTAMP(6)** | Stored as UTC; no timezone awareness in the column type. Go driver handles conversion with `parseTime=true`. |
| **BYTEA becomes LONGBLOB** | Maximum 4 GB. Sufficient for WASM binaries and serialized state. |
| **BOOLEAN becomes TINYINT(1)** | `true` = 1, `false` = 0. |
| **TEXT[] becomes JSON** | Array fields (e.g., `entry_points`) use JSON arrays instead of native PostgreSQL arrays. |
| **Placeholder syntax** | `$1`, `$2` becomes `?`. |

### PostgreSQL to SQL Server

| Consideration | Details |
|---------------|---------|
| **No RETURNING** | SQL Server uses `UPDATE ... OUTPUT INSERTED.*` instead. This is a single-statement pattern — arguably cleaner than PostgreSQL's approach. |
| **RLS maps cleanly** | `set_config()` becomes `sp_set_session_context()`; `CREATE POLICY` becomes `CREATE SECURITY POLICY` with inline TVF. Same isolation model. |
| **LIKE is case-insensitive** | SQL Server's `LIKE` is case-insensitive by default with default collation, matching PostgreSQL's `ILIKE` behavior. |
| **Workflow names compare exactly** | Every workflow-definition name column is `Latin1_General_100_BIN2` (migration `011`, cleat#3635), so `Acme.checkout` and `acme.checkout` are two workflows, as on PostgreSQL. The database default collation, which is case-insensitive, still applies to every other string column, including the names plugins store (cleat#3641). MySQL compares them exactly too since migration `012` (cleat#3640, `utf8mb4_0900_bin`). |
| **OFFSET/LIMIT becomes OFFSET/FETCH** | Use `ORDER BY ... OFFSET 0 ROWS FETCH NEXT N ROWS ONLY`. |
| **ON CONFLICT becomes MERGE** | SQL Server uses `MERGE` for upsert. For idempotent insert, use `INSERT ... SELECT ... WHERE NOT EXISTS`. |
| **JSONB becomes NVARCHAR(MAX)** | JSON stored as Unicode text. Use `JSON_VALUE` / `JSON_QUERY` for extraction. |
| **TIMESTAMPTZ becomes DATETIMEOFFSET** | Full timezone-aware datetime type. |
| **BYTEA becomes VARBINARY(MAX)** | Handles binary data up to 2 GB. |
| **BOOLEAN becomes BIT** | `true` = 1, `false` = 0. |
| **TEXT becomes NVARCHAR(MAX)** | Unicode text type. |
| **Placeholder syntax** | `$1` becomes `@p1` (positional named parameters). |
| **now() becomes SYSUTCDATETIME()** | UTC-based current time with timezone offset. |
| **gen_random_uuid()** | `NEWID()` in T-SQL, or generate UUIDs in Go application code. |

### Data Type Translation Matrix

| PostgreSQL | MySQL | SQL Server | Go Type |
|------------|-------|------------|---------|
| `UUID` | `CHAR(36)` | `UNIQUEIDENTIFIER` | `string` (Go-generated UUID v4) |
| `TEXT` | `TEXT` / `VARCHAR(255)` | `NVARCHAR(MAX)` / `NVARCHAR(255)` | `string` |
| `JSONB` | `JSON` | `NVARCHAR(MAX)` | `json.RawMessage` |
| `BYTEA` | `LONGBLOB` | `VARBINARY(MAX)` | `[]byte` |
| `TIMESTAMPTZ` | `TIMESTAMP(6)` | `DATETIMEOFFSET` | `time.Time` |
| `BIGSERIAL` | `BIGINT AUTO_INCREMENT` | `BIGINT IDENTITY(1,1)` | `int64` |
| `BOOLEAN` | `TINYINT(1)` | `BIT` | `bool` |
| `DOUBLE PRECISION` | `DOUBLE` | `FLOAT(53)` | `float64` |
| `TEXT[]` | `JSON` (array) | `NVARCHAR(MAX)` (JSON array) | `[]string` (via JSON) |

---

## 7. Known Limitations

### 7.1 MySQL

1. **No RETURNING clause**: The atomic claim pattern requires three statements
   (SELECT FOR UPDATE SKIP LOCKED to lock candidate IDs, UPDATE to claim them,
   SELECT to read back the full rows) instead of PostgreSQL's single
   `UPDATE ... RETURNING`. The transaction ensures atomicity, but there is a
   marginal performance cost from the extra round trips.

2. **No Row-Level Security**: Tenant isolation depends on separate databases
   per tenant and application-level `WHERE tenant_id = ?` clauses. A missing
   clause in a query could cause a cross-tenant data leak. The defense-in-depth
   approach of scoping the entire connection pool to one database per tenant
   mitigates this significantly.

3. **No partial (filtered) indexes**: Indexes in migration 002 are full
   indexes instead of filtered indexes. The `idx_instances_tenant_ready` index
   covers all statuses, not just `ready`, making it larger than the equivalent
   PostgreSQL or SQL Server index (`idx_instances_tenant_claimable`, filtered
   on `status IN ('ready', 'terminating')`). Query plans still use it
   effectively — and MySQL needed no change when the claim widened, for exactly
   this reason.

4. **No native SHA-256**: Idempotency key hashing and event checksums are
   computed in Go using `crypto/sha256`. No measurable performance impact.

5. **No native percentiles**: `LoadMemoryStats` loads all memory samples for
   a definition and computes percentiles in Go. For definitions with very
   large sample counts, consider rate-limiting or pre-aggregation.

6. **`TEXT` primary key limitation**: MySQL requires explicit prefix lengths
   on `TEXT` columns used as indexes or primary keys. Workflow instance IDs
   and similar columns use `VARCHAR(255)` instead of `TEXT` to avoid this
   limitation.

7. **No `DROP INDEX IF EXISTS`**: Migration scripts must ensure indexes
   exist before dropping them. The MySQL migration files include comments
   noting this requirement.

8. **`DESC` in index definitions ignored**: MySQL ignores sort direction in
   `CREATE INDEX` for most purposes (InnoDB). Index definitions that use
   `DESC` in PostgreSQL become simple multi-column indexes.

### 7.2 SQL Server

1. **`READPAST` and snapshot isolation**: `READPAST` skips rows locked by
   other transactions, but under `READ COMMITTED SNAPSHOT` isolation, readers
   do not block writers — `READPAST` may not provide the expected skip-locked
   behavior for read-only queries. The implementation uses `WITH (READPAST,
   UPDLOCK, ROWLOCK)` on all claim queries to ensure correct skip-locked
   behavior with update locks.

2. **`UNIQUEIDENTIFIER` performance**: SQL Server's `UNIQUEIDENTIFIER` (UUID)
   type is 16 bytes but is not sequentially ordered. When used as a clustered
   index key, inserts cause page splits. Cleat uses `NVARCHAR(64)` for
   workflow instance IDs (not `UNIQUEIDENTIFIER`), avoiding this issue.

3. **No `CREATE TABLE IF NOT EXISTS`**: Table creation uses a wrapper pattern
   with `IF NOT EXISTS (SELECT 1 FROM sys.tables WHERE name = ...)` before
   each `CREATE TABLE` statement. Migration files contain these wrappers.

4. **`STRING_SPLIT` output order**: `STRING_SPLIT` does not guarantee output
   order. Task queue filtering uses `STRING_SPLIT` for `IN`-clause emulation;
   the ordering does not affect correctness.

5. **`sp_set_session_context` parameter typing**: The `@value` parameter
   expects `NVARCHAR(128)` / `SQL_VARIANT`. The tenant ID is passed as a Go
   string and the TVF predicate casts it to `UNIQUEIDENTIFIER`.

6. **Azure SQL Database specifics**:
   - No `USE` statement available; the connection string specifies the database.
   - Mandatory TLS 1.2.
   - Connection resiliency: transient fault handling is essential; Azure SQL
     Gateway can drop idle connections.
   - Database-level settings (`MAXDOP`, `cost threshold for parallelism`) are
     managed through Azure portal or `ALTER DATABASE SCOPED CONFIGURATION`.

### 7.3 All Backends

1. **No cross-backend data migration tool**: Switching backends requires
   draining the workflow queue and replaying state.

2. **Memory statistics accuracy**: Percentile computations (MySQL) and EWMA
   estimates (all backends) are approximate. PostgreSQL and SQL Server have
   native window functions that are exact; MySQL computes from all samples in
   Go.


### 7.4 What a workflow result may contain

**The contract for a workflow result is the INTERSECTION of what all three
backends accept. cleat does not normalise them to agree** (cleat#1025).

A result is stored in `workflow_instances.result`, which is a different type on
each backend, and the type is the constraint:

| backend | column | behaviour |
|---|---|---|
| PostgreSQL | `JSONB` | validates **and normalises** |
| MySQL | `LONGTEXT` + `CHECK (JSON_VALID(result))` | validates, depth-limited, stores bytes as given |
| SQL Server | `NVARCHAR(MAX)` + `CHECK (ISJSON(result) = 1)` | validates, stores bytes as given |

**MySQL's row changed in cleat#1022** (`migrations/mysql/070`). It was `JSON`,
which silently rewrote any integer outside `[-2^63, 2^64-1]` and any decimal
needing more precision than a `float64` holds. It now matches SQL Server, which
never had the defect for exactly this reason: a text column stores the text.

Two consequences worth knowing. **The depth limit survives** — `JSON_VALID`
parses, so it still refuses depth 101 — but the rejection now comes from the
CHECK constraint rather than the column type, so the error is `3819` rather
than `3157`. And **CHECK constraints are parsed and ignored before MySQL
8.0.16**, so on such a server these columns get neither validation nor the
depth limit. cleat already depends on that for `tenant_settings`
(`migrations/mysql/036`, tested at runtime by
`engine/mysql_tenant_settings_test.go`); CI pins 8.4.11.

Nothing upstream catches a violation. `coerceResultJSON`
(`engine/store_lifecycle.go`) checks `json.Valid` and object shape and *reports*
rather than rejects — every case below is valid JSON and an object, so it passes
all of them. The rejection happens in the database, at
`FinalizeWorkflowSegment`, **after the workflow body and its side effects have
already run**: the work is done and the record says `failed`.

#### The limits

Measured 2026-09-13 against the schema the migrations build, on PostgreSQL
16.15, MySQL 8.4.11 and SQL Server 2022 (16.0.4275.2):

| what you write | PostgreSQL | MySQL | SQL Server |
|---|---|---|---|
| a `\u0000` escape in a string | **rejected** `22P05` | accepted | accepted |
| a lone surrogate (`\ud800`) | **rejected** `22P02` | **rejected** `3140` | accepted |
| nesting depth 100 | accepted | accepted | accepted |
| nesting depth 101 | accepted | **rejected** `3157` | accepted |
| nesting depth 129 | accepted | **rejected** `3157` | **rejected** |
| integer up to 2^64−1 | exact | exact | exact |
| integer 2^64 | exact | exact *(degraded before cleat#1022)* | exact |

So the contract is:

- **No `\u0000` escape.** PostgreSQL cannot store a NUL in text.
- **No unpaired surrogate.** Two of three reject it.
- **Nesting depth at most 100** — MySQL's limit, and the tightest of the three.
  SQL Server's is 128; PostgreSQL accepted 10 000.
- **Integers are exact on every backend.** MySQL used to degrade beyond
  `2^64−1` to a `DOUBLE`; `migrations/mysql/070` and `071` removed that
  (cleat#1022). The old bound is recorded here because it is still the shape of
  the failure if it returns, and because it was **not** "must fit `BIGINT`":
  `9223372036854775808` is past signed `BIGINT` and was always kept exactly, so
  a limit written to the signed bound was wrong by a factor of two on the
  positive side.

  Two migrations were needed, not one. The column type fixes the plain `UPDATE`
  that `CompleteWorkflow` issues. It does **not** fix the FINALIZE half of the
  two-phase terminal transition, which goes through the
  `finalize_workflow_status` procedure — that wrote
  `result = CAST(p_result AS JSON)`, and a cast re-degrades the value *before*
  it reaches the column, LONGTEXT or not.

  **Plugin tables have the same fix, and two columns deliberately do not.**
  Plugin schemas are a separate migration system and were out of scope above;
  cleat#1622 converted nine of their JSON columns the same way, and cleat#3884
  converted `audit_events.metadata` after them. What stayed `JSON` on MySQL, and
  why:

  | column | why it was left |
  |---|---|
  | `blob_index.tags` | queried with `JSON_CONTAINS`, so it cannot be text without rewriting the read — degraded, like `workflow_instances.query_state` |
  | `webhook_config.events`, `webhook_events.headers` | `[]string` and `map[string]string`; they cannot carry a number |

  `audit_events.metadata` was in this table until cleat#3884, on the reasoning
  that it held only `{}`; `record_event` (a workflow's `details`) and
  `auth.NoteAuditMetadata` both fill it. The audit-log plugin's migration 5
  converted it to `LONGTEXT` with a `JSON_VALID` check, so a number outside
  MySQL's exact range is stored as written. Chains written while it was `JSON`
  still verify, because the chain hashes the stored value.

  One column was beyond a migration's reach until cleat#1641: `ingested_events.event_data`
  arrived through `map[string]any`, and Go's decoder turns a JSON number into a
  `float64` before any column type has a say, so converting it would have measured
  clean and changed nothing. cleat#1641 removed that decode; the eventtriggers
  plugin's step 13 (cleat#3873) then converted the column on MySQL, with the same
  `JSON_VALID` check as the others.

**No backend is "the strict one", which is the whole reason this is written
down.** A NUL escape passes on MySQL and SQL Server and fails on PostgreSQL;
depth 120 passes on PostgreSQL and SQL Server and fails on MySQL. A workflow
validated against one backend can fail on another.

#### And acceptance is not the whole contract

A result accepted by all three can still **read back differently**, because two
of the three normalise:

| | key order preserved | duplicate keys preserved |
|---|---|---|
| PostgreSQL `JSONB` | no — reordered | no — last wins |
| MySQL `LONGTEXT` | yes | yes |
| SQL Server `NVARCHAR` | yes | yes |

Measured: `{"b":1,"a":2}` reads back as `{"a": 2, "b": 1}` on PostgreSQL and
byte-identical on MySQL and SQL Server; `{"a":1,"a":2}` becomes `{"a": 2}` on
PostgreSQL only.

**MySQL's two rows moved with its column type** (cleat#1022). They were both
`no`, and that is why the sentence below used to read "two of three reorder".

So, independently of what is accepted: **never depend on key order, and never
send duplicate keys.** PostgreSQL still does both, so the advice is unchanged —
what changed is that fewer backends enforce it for you by accident, which makes
it easier to write a workflow that passes on two backends and surprises you on
the third. Every consumer in cleat reads these through `json.Unmarshal`, which
takes the last of a duplicate pair on all three regardless.

#### Re-deriving this

Every figure above comes from writing the payload into
`workflow_instances.result` on a schema built from `migrations/<dialect>/` and
reading it back. Two things make the measurement easy to get wrong, both met
while taking it:

- **SQL Server needs session context set on the connection you measure with.**
  `dbo.TenantFilter_Instances` is a FILTER PREDICATE, so without it the row is
  invisible: the `UPDATE` matches zero rows and *reports success*, and the
  read-back returns nothing. Nothing errors. Set
  `sp_set_session_context @key=N'tenant_id'` and hold the connection —
  `database/sql` calls `ResetSession` when a connection returns to the pool and
  go-mssqldb implements that as `sp_reset_connection`, which clears it.
- **Do not type a NUL escape into a shell.** The payload is the four characters
  `\u0000`, not a NUL byte; build it in the program.
- **Measure against `workflow_instances` itself, never a probe table built to
  mirror the column.** The constraint is not in the column type. In
  `migrations/mssql/001_schema.sql` the type is at line 190 and the validation
  is 23 lines below it, inside the same `CREATE TABLE`:

      CONSTRAINT ck_workflow_instances_result CHECK (result IS NULL OR ISJSON(result) = 1)

  A probe table built as bare `NVARCHAR(MAX)` — which is what line 190 says on
  its own — accepts every payload on this list, and reports a clean, complete,
  entirely wrong table. That is how the first attempt at this section concluded
  SQL Server validates nothing: **the instrument was constructed from the
  hypothesis it existed to test, so it could not disagree.** Found by a second
  session measuring the real column and getting a different answer.

`TestAWorkflowResultContractIsTheIntersection` (`engine/`) asserts every row of
both tables above on all three dialects, so a backend changing its limits turns
this section red rather than stale.

---

## 8. Performance Tuning

### 8.1 Connection Pool Sizing

The factory defaults are conservative. Tune based on your workload:

| Scenario | MaxOpenConns | MaxIdleConns | ConnMaxLifetime |
|----------|-------------|-------------|-----------------|
| Light (10 workflows/sec) | 10 | 5 | 30 minutes |
| Moderate (100 workflows/sec) | 25 | 10 | 30 minutes |
| Heavy (1000+ workflows/sec) | 50-100 | 25 | 15 minutes |

For MySQL and SQL Server, each tenant gets its own pool. The total database
connections = (number of tenants) x (MaxOpenConns). Plan accordingly.

### 8.2 Index Strategy

All required indexes are created by the migration files. The critical indexes
for workflow dispatch:

| Purpose | Columns | Partial filter | Backend |
|---------|---------|---------------|---------|
| Ready queue polling | `(tenant_id, status, next_wake_at)` | `WHERE status = 'ready'` | PostgreSQL, SQL Server |
| Ready queue polling | `(tenant_id, status, next_wake_at)` | Full index (no filter) | MySQL |
| Heartbeat updates | `(assigned_to, heartbeat_at)` | `WHERE status = 'running'` | PostgreSQL, SQL Server |
| Heartbeat updates | `(assigned_to, heartbeat_at)` | Full index | MySQL |
| Stale instance reaper | `(status, heartbeat_at)` | `WHERE status = 'running'` | PostgreSQL, SQL Server |
| Stale instance reaper | `(status, heartbeat_at)` | Full index | MySQL |
| Sticky worker | `(sticky_worker_id)` | `WHERE sticky_worker_id IS NOT NULL` | PostgreSQL, SQL Server |
| Sticky worker | `(sticky_worker_id)` | Full index | MySQL |

### 8.3 PostgreSQL-Specific Tuning

**work_mem:**

Set per operation memory. Too low causes disk spills during sorts (the claim
query sorts by sticky worker priority and creation time):

```ini
work_mem = 16MB
```

**effective_cache_size:**

Tell the planner how much filesystem cache is available:

```ini
effective_cache_size = 4GB   # 50-75% of total RAM
```

**maintenance_work_mem:**

For `VACUUM` and `CREATE INDEX` operations:

```ini
maintenance_work_mem = 512MB
```

**Autovacuum tuning:**

The `workflow_instances` table has high update volume (status changes,
heartbeat updates). Aggressive autovacuum prevents bloat:

```ini
autovacuum_vacuum_scale_factor = 0.01
autovacuum_analyze_scale_factor = 0.005
```

### 8.4 MySQL-Specific Tuning

**InnoDB buffer pool:**

Set to 70-80% of available RAM. This is the single most important MySQL
performance parameter:

```ini
[mysqld]
innodb_buffer_pool_size = 8G
innodb_buffer_pool_instances = 4  # 1 instance per ~2 GB of pool
```

**Skip locked contention:**

Ensure `idx_instances_tenant_ready` exists on `workflow_instances(tenant_id,
status, next_wake_at)` — named `idx_instances_tenant_claimable` on PostgreSQL
and SQL Server, where it is filtered on `status IN ('ready', 'terminating')`.
Without this index, `SELECT ... FOR UPDATE SKIP LOCKED` performs a full table
scan under lock, serializing all claim attempts.

**Connection timeouts:**

Set MySQL `wait_timeout` higher than the Go `ConnMaxLifetime`:

```ini
[mysqld]
wait_timeout = 600        # 10 minutes
interactive_timeout = 600
max_connections = 500      # Adjust based on (tenant count) x (pool size)
```

**Transaction isolation:**

Use `READ COMMITTED` to reduce gap locking:

```ini
[mysqld]
transaction_isolation = READ-COMMITTED
```

### 8.5 SQL Server-Specific Tuning

**READ COMMITTED SNAPSHOT ISOLATION (RCSI):**

Enable RCSI to reduce contention between readers and writers:

```sql
ALTER DATABASE cleat SET READ_COMMITTED_SNAPSHOT ON;
ALTER DATABASE cleat SET ALLOW_SNAPSHOT_ISOLATION ON;
```

Note: Under RCSI, the claim queries use `UPDLOCK` + `READPAST` together to
ensure correct skip-locked behavior. Test your workload after enabling RCSI.

**Tempdb configuration:**

Tempdb can become a bottleneck under heavy concurrent load. Use multiple data
files (one per CPU core, up to 8) of equal size:

```sql
ALTER DATABASE tempdb ADD FILE (
    NAME = tempdev2,
    FILENAME = 'C:\temp\tempdb2.ndf',
    SIZE = 1024MB,
    FILEGROWTH = 512MB
);
```

**MAXDOP:**

For OLTP workloads, limit parallelism:

```sql
sp_configure 'max degree of parallelism', 4;
RECONFIGURE;
```

**Cost threshold for parallelism:**

Raise the default (5) to avoid trivial queries getting parallel plans:

```sql
sp_configure 'cost threshold for parallelism', 50;
RECONFIGURE;
```

**Azure SQL Database:**

Azure SQL automatically manages tempdb and most system-level settings. Focus on:
- Right-size DTU / vCore (monitor via `sys.dm_db_resource_stats`)
- Connection retry logic (Azure SQL Gateway can drop connections)
- `encrypt=true` in connection string (mandatory for Azure SQL)

---

## 9. CI / Testing Your Backend

### How Tests Detect Backends

Tests in `engine/...` use environment variables via the `TestDB` helper
in `engine/testutil/schema.go`:

| Backend | Environment Variable | Default |
|---------|---------------------|---------|
| PostgreSQL | `CLEAT_TEST_POSTGRES` | `postgres://localhost:5432/cleat?sslmode=disable` |
| MySQL | `CLEAT_TEST_MYSQL` | (skipped if not set) |
| SQL Server | `CLEAT_TEST_MSSQL` | (skipped if not set) |

Fallback for PostgreSQL: `CLEAT_TEST_DB` (legacy).

All database tests are skipped in short mode (`go test -short`).

### Running Tests Locally

**Start the databases:**

The project provides a Docker Compose file at `docker-compose.cluster.yml`
that runs all three databases:

```bash
docker compose -f docker-compose.cluster.yml up -d postgres mysql mssql
```

**Run tests against a specific backend:**

```bash
# PostgreSQL (always runs if PostgreSQL is available)
CLEAT_TEST_POSTGRES="postgres://cleat:cleat@localhost:5432/cleat?sslmode=disable" \
  go test -count=1 -timeout=300s ./engine/...

# MySQL
CLEAT_TEST_MYSQL="root:cleat@tcp(127.0.0.1:3306)/cleat?parseTime=true&multiStatements=true" \
  go test -count=1 -timeout=300s ./engine/...

# SQL Server
CLEAT_TEST_MSSQL="sqlserver://sa:CleatTest123!@127.0.0.1:1433?database=master&connection+timeout=30" \
  go test -count=1 -timeout=300s ./engine/...
```

**Run against all three backends:**

```bash
CLEAT_TEST_POSTGRES="postgres://cleat:cleat@localhost:5432/cleat?sslmode=disable" \
CLEAT_TEST_MYSQL="root:cleat@tcp(127.0.0.1:3306)/cleat?parseTime=true&multiStatements=true" \
CLEAT_TEST_MSSQL="sqlserver://sa:CleatTest123!@127.0.0.1:1433?database=master&connection+timeout=30" \
  go test -race -count=1 -timeout=300s ./engine/...
```

### CI Workflow

The CI pipeline (`.github/workflows/multi-db-ci.yml`) runs MySQL and SQL Server
tests using GitHub Actions service containers:

```yaml
jobs:
  test-mysql:
    services:
      mysql:
        image: mysql:8.4
        env:
          MYSQL_ROOT_PASSWORD: cleat
          MYSQL_DATABASE: cleat
    env:
      CLEAT_TEST_MYSQL: root:cleat@tcp(127.0.0.1:3306)/cleat

  test-mssql:
    services:
      mssql:
        image: mcr.microsoft.com/mssql/server:2022-latest
        env:
          ACCEPT_EULA: Y
          MSSQL_SA_PASSWORD: CleatTest123!
    env:
      CLEAT_TEST_MSSQL: sqlserver://sa:CleatTest123!@127.0.0.1:1433?database=master
```

PostgreSQL tests run as part of the main CI suite. MySQL and SQL Server have
dedicated CI jobs that trigger on pushes to `main` and `feature/**` branches,
and on pull requests targeting `main`.

### Test Infrastructure Reference

Test helpers are in `engine/testutil/schema.go`:

| Function | Description |
|----------|-------------|
| `TestDB(t, dialect)` | Opens a connection for the given dialect using the appropriate env var, creates minimal schema, and returns `*sql.DB`. |
| `SetupMinimalSchema(t, db, dialect)` | Creates the four core tables (idempotent): `workflow_defs`, `workflow_instances`, `event_history`, `workflow_signals`. |
| `SetupFullSchema(t, db, dialect)` | Calls `SetupMinimalSchema` then adds schedules, concurrency_keys, workflow_promises, memory stats tables, and all indexes. |
| `CleanupTestData(t, db, dialect, runID)` | Removes test data matching a given ID pattern (e.g., `"test-%"`) from all tables. |

### Migration Directory Structure

```
migrations/
  postgres/       10 files (001 through 011)
  mysql/          10 files (001 through 011)
  mssql/          10 files (001 through 011)
```

| Migration | Purpose |
|-----------|---------|
| `001_initial_schema.sql` | Core tables: `workflow_defs`, `workflow_instances`, `event_history`, `workflow_signals` |
| `002_tenant_foundation.sql` | Tenant metadata tables, tenant_id columns, RLS policies, tenant-scoped indexes |
| `003_task_routing.sql` | Task queue columns, sticky worker support |
| `005_exactly_once.sql` | Idempotency keys, deduplication infrastructure |
| `006_history_compaction.sql` | Event history compaction state |
| `007_jsonb_payload.sql` | JSON payload columns on event history |
| `008_workflow_versioning.sql` | Workflow definition version management |
| `009_tenant_roles.sql` | Tenant provisioning roles and permissions |
| `010_workflow_memory_stats.sql` | Memory sampling and EWMA statistics tables |
| `011_add_event_checksum.sql` | SHA-256 checksum column for event integrity verification |

---

## Quick Reference

| | PostgreSQL | MySQL / MariaDB | SQL Server |
|--|-----------|-----------------|------------|
| **Go driver** | `github.com/lib/pq` | `github.com/go-sql-driver/mysql` | `github.com/microsoft/go-mssqldb` |
| **Driver name** | `"postgres"` | `"mysql"` | `"mssql"` |
| **Dialect constant** | `DialectPostgres` | `DialectMySQL` | `DialectMSSQL` |
| **Placeholder** | `$1`, `$2`, ... | `?` | `@p1`, `@p2`, ... |
| **Factory type** | `PostgresStoreFactory` | `MySQLStoreFactory` | `MSSQLStoreFactory` |
| **Factory input** | `*sql.DB` + schema name | `*sql.DB` + base DSN string | Connection string |
| **Now function** | `now()` | `NOW(6)` | `SYSUTCDATETIME()` |
| **Pool defaults** | 25 / 10 / 30 min | 15 / 5 / 5 min | 15 / 5 / 5 min |
| **Tenant isolation** | RLS (set_config + policies) | Separate databases | RLS (sp_set_session_context + security policies) |
| **Enum env var** | `CLEAT_TEST_POSTGRES` | `CLEAT_TEST_MYSQL` | `CLEAT_TEST_MSSQL` |
