package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/wasm"
	"github.com/go-sql-driver/mysql"
	"github.com/google/go-cmp/cmp"
	"github.com/google/uuid"
)

const s6Version = 7

type s6Lifecycle struct {
	Exposure               string
	Disabled               sql.NullTime
	GC, ValidationDisabled bool
}
type s6Definition struct {
	Tenant, Name, Queue               string
	Version, ABI, MinVersion, History int
	WASM                              []byte
	Deps, Schemas                     any
	Lifecycle                         s6Lifecycle
}
type s6Direct struct {
	db                          *sql.DB
	dsn, database, name, plugin string
	dialect                     dbDialect
}

func TestADirectDeployPersistsFieldsAndPreservesConflictsOnPostgres(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}
	if os.Getenv("CLEAT_TEST_POSTGRES") == "" && os.Getenv("CLEAT_TEST_DB") == "" {
		t.Skip("PostgreSQL DSN is not set")
	}
	db := testutil.ScratchDatabase(t, testutil.DialectPostgres, "deploy_s6")
	runS6Direct(t, s6Direct{db: db, dsn: s3DSN(t, db, nil), dialect: dialectPostgres})
}

func TestADirectDeployPersistsFieldsAndPreservesConflictsOnSQLServer(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}
	base := os.Getenv("CLEAT_TEST_MSSQL")
	if base == "" {
		t.Skip("CLEAT_TEST_MSSQL is not set")
	}
	db := testutil.ScratchDatabase(t, testutil.DialectMSSQL, "deploy_s6")
	var database string
	if err := db.QueryRow("SELECT DB_NAME()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	// Versioned reads let the preliminary listing pass the holder's X lock.
	// The replacement read uses UPDLOCK/HOLDLOCK and must wait on that lock.
	s6Exec(t, s6Open(t, dialectMSSQL, base), "ALTER DATABASE ["+database+"] SET READ_COMMITTED_SNAPSHOT ON WITH ROLLBACK IMMEDIATE")
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal("invalid SQL Server DSN")
	}
	q := u.Query()
	q.Set("database", database)
	u.RawQuery = q.Encode()
	runS6Direct(t, s6Direct{db: s6Open(t, dialectMSSQL, u.String()), dsn: u.String(), database: database, dialect: dialectMSSQL})
}

func TestADirectDeployPersistsFieldsAndPreservesConflictsOnMySQL(t *testing.T) {
	if testing.Short() || cleatBinary == "" {
		t.Skip("needs the cleat binary, which TestMain does not build in short mode")
	}
	base := os.Getenv("CLEAT_TEST_MYSQL")
	if base == "" {
		t.Skip("CLEAT_TEST_MYSQL is not set")
	}
	cfg, err := mysql.ParseDSN(base)
	if err != nil {
		t.Fatal("invalid MySQL DSN")
	}
	cfg.DBName = ""
	admin := s6Open(t, dialectMySQL, cfg.FormatDSN())
	cfg.DBName = "deploy_s6_" + randHex(t, 8)
	s6Exec(t, admin, "CREATE DATABASE "+cfg.DBName)
	t.Cleanup(func() { s6Exec(t, admin, "DROP DATABASE "+cfg.DBName) })
	// Use server-side parameters so the lock probe can read the statement template
	// without binary arguments truncating the active statement text.
	cfg.ParseTime, cfg.Loc, cfg.InterpolateParams = true, time.UTC, false
	registry := s6Open(t, dialectMySQL, cfg.FormatDSN())
	testutil.SetupMySQLFullSchema(t, registry)
	tenantCfg := *cfg
	tenantCfg.DBName = ""
	factory := engine.NewMySQLStoreFactory(registry, tenantCfg.FormatDSN())
	t.Cleanup(func() { _ = factory.Close() })
	db, err := factory.TenantDB(context.Background(), engine.DefaultTenantUUID)
	if err != nil {
		t.Fatal("prepare MySQL tenant database:", err)
	}
	testutil.SetupMySQLFullSchema(t, db)
	var database string
	if err := db.QueryRow("SELECT DATABASE()").Scan(&database); err != nil {
		t.Fatal(err)
	}
	f := s6Direct{db: db, dsn: cfg.FormatDSN(), database: database, dialect: dialectMySQL, name: "s6-" + randHex(t, 8), plugin: "s6_" + randHex(t, 8)}
	registryWriter := engine.PluginNameRegistry{DB: registry, Dialect: engine.DialectMySQL}
	if err := registryWriter.Record(context.Background(), []string{f.plugin}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s6Exec(t, db, "DELETE FROM workflow_defs WHERE tenant_id = ? AND name = ? AND version = ?", engine.DefaultTenantUUID, f.name, s6Version)
	})
	runS6Direct(t, f)
}

func s6Open(t *testing.T, dialect dbDialect, dsn string) *sql.DB {
	t.Helper()
	db, err := openDialectDB(dialect, dsn)
	if err != nil {
		t.Fatalf("open %s test database: %T", dialect, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func s6Exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := db.ExecContext(ctx, query, args...); err != nil {
		t.Fatal(err)
	}
}

func s6JSON(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode persisted or fixture JSON: %v", err)
	}
	return value
}

func (f s6Direct) predicate() string {
	switch f.dialect {
	case dialectMySQL:
		return "tenant_id = ? AND name = ? AND version = ?"
	case dialectMSSQL:
		return "tenant_id = @p1 AND name = @p2 AND version = @p3"
	default:
		return "tenant_id = $1 AND name = $2 AND version = $3"
	}
}

func (f s6Direct) begin(t *testing.T, ctx context.Context, tenant string) *sql.Tx {
	t.Helper()
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	switch f.dialect {
	case dialectMSSQL:
		_, err = tx.ExecContext(ctx, "EXEC sp_set_session_context @key=N'tenant_id', @value=@p1", tenant)
	case dialectPostgres:
		_, err = tx.ExecContext(ctx, "SELECT set_config('cleat.tenant_id', $1, true)", tenant)
	}
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func (f s6Direct) check(t *testing.T, label string, want s6Definition) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tx := f.begin(t, ctx, want.Tenant)
	defer tx.Rollback()
	var got s6Definition
	var deps, schemas []byte
	tenantColumn := "tenant_id"
	if f.dialect == dialectMSSQL {
		tenantColumn = "LOWER(CONVERT(varchar(36), tenant_id))"
	}
	err := tx.QueryRowContext(ctx, "SELECT "+tenantColumn+`, name, version, wasm_bytes, abi_version, min_version,
  plugin_deps, entry_point_schemas, max_history_length, task_queue, exposure, disabled_at,
  gc_eligible, input_validation_disabled FROM workflow_defs WHERE `+f.predicate(), want.Tenant, f.name, s6Version).
		Scan(&got.Tenant, &got.Name, &got.Version, &got.WASM, &got.ABI, &got.MinVersion, &deps, &schemas,
			&got.History, &got.Queue, &got.Lifecycle.Exposure, &got.Lifecycle.Disabled, &got.Lifecycle.GC, &got.Lifecycle.ValidationDisabled)
	if err != nil {
		t.Fatalf("%s: read definition: %v", label, err)
	}
	if got.Lifecycle.Disabled.Valid {
		got.Lifecycle.Disabled.Time = got.Lifecycle.Disabled.Time.UTC()
	}
	got.Deps, got.Schemas = s6JSON(t, deps), s6JSON(t, schemas)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Fatalf("%s: definition mismatch (-want +got):\n%s", label, diff)
	}
}

func (f s6Direct) artifact(t *testing.T, tenant, queue string, revision int) (string, s6Definition) {
	t.Helper()
	deps := map[string]string{f.plugin: fmt.Sprintf("%d.0.0", revision)}
	meta := &wasm.Metadata{WorkflowName: f.name, WorkflowVersion: s6Version, ABIVersion: 5 + revision, MinCompatibleVersion: 1 + revision, PluginDeps: deps}
	data, err := wasm.WriteMetadata([]byte("\x00asm\x01\x00\x00\x00"), meta)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), f.name+".wasm")
	schema := []byte(fmt.Sprintf(`{"run":{"params":{"type":"object","title":"input %d"},"result":{"type":"integer"}}}`, revision))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".schema.json", schema, 0600); err != nil {
		t.Fatal(err)
	}
	return path, s6Definition{
		Tenant: tenant, Name: f.name, Queue: queue, Version: s6Version, ABI: 5 + revision, MinVersion: 1 + revision, History: 400 + revision,
		WASM: data, Deps: map[string]any{f.plugin: deps[f.plugin]}, Schemas: s6JSON(t, schema),
		Lifecycle: s6Lifecycle{Exposure: "auth"},
	}
}

func (f s6Direct) command(ctx context.Context, path string, want s6Definition, setQueue bool) *exec.Cmd {
	var args []string
	if want.Tenant != engine.DefaultTenantUUID {
		args = append(args, "--tenant", want.Tenant)
	}
	args = append(args, "deploy", "--db", f.dsn, "--name", f.name, "--max-history-length", fmt.Sprint(want.History))
	if setQueue {
		args = append(args, "--task-queue", want.Queue)
	}
	if f.dialect != dialectMySQL {
		args = append(args, "--allow-missing-plugins")
	}
	cmd := exec.CommandContext(ctx, cleatBinary, append(args, path)...)
	cmd.Dir = filepath.Dir(path)
	cmd.Env = append(os.Environ(), "CLEAT_DATABASE_URL=", "CLEAT_API=", "CLEAT_TENANT_ID=", "CLEAT_API_KEY=", "CLEAT_API_KEY_FILE=")
	return cmd
}

func (f s6Direct) deploy(t *testing.T, label, path string, want s6Definition, refusal string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := f.command(ctx, path, want, true).CombinedOutput()
	if refusal != "" {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || ctx.Err() != nil || !strings.Contains(string(out), refusal) {
			t.Fatalf("%s: expected CLI refusal %q, exit result %v", label, refusal, err)
		}
		return
	}
	if err != nil {
		t.Fatalf("%s: CLI failed: %v", label, err)
	}
}

func runS6Direct(t *testing.T, f s6Direct) {
	t.Helper()
	if f.name == "" {
		f.name, f.plugin = "s6-"+randHex(t, 8), "s6_"+randHex(t, 8)
	}
	a, b := engine.DefaultTenantUUID, uuid.NewString()
	if f.dialect == dialectPostgres {
		s6Exec(t, f.db, "INSERT INTO admin.tenants (tenant_id, name) VALUES ($1, $2)", b, f.name)
	}
	if f.dialect == dialectMSSQL {
		s6Exec(t, f.db, "INSERT INTO admin.tenants (tenant_id, name) VALUES (@p1, @p2)", b, f.name)
	}
	path, first := f.artifact(t, a, "s6-first", 1)
	f.deploy(t, "initial A", path, first, "")
	f.check(t, "initial A", first)
	path, second := f.artifact(t, b, "s6-other", 2)
	if f.dialect == dialectMySQL {
		f.deploy(t, "second tenant refusal", path, second, "MySQL has one tenant")
	} else {
		f.deploy(t, "initial B", path, second, "")
		f.check(t, "initial B", second)
	}
	f.check(t, "A after B deploy attempt", first)

	path, replacement := f.artifact(t, a, first.Queue, 3)
	replacement.Lifecycle = s6Lifecycle{
		Exposure: "internal", Disabled: sql.NullTime{Time: time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC), Valid: true},
		GC: true, ValidationDisabled: true,
	}
	f.replaceWhileLocked(t, path, replacement)
	f.check(t, "implicit queue replacement", replacement)
	if f.dialect != dialectMySQL {
		f.check(t, "B after implicit queue replacement", second)
	}
	path, explicit := f.artifact(t, a, "s6-replaced", 4)
	explicit.Lifecycle = replacement.Lifecycle
	f.deploy(t, "explicit queue replacement", path, explicit, "")
	f.check(t, "explicit queue replacement", explicit)
	if f.dialect != dialectMySQL {
		f.check(t, "B after explicit queue replacement", second)
	}
}

func (f s6Direct) replaceWhileLocked(t *testing.T, path string, want s6Definition) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	holder := f.begin(t, ctx, want.Tenant)
	defer holder.Rollback()
	idQuery, stamp, truth := "SELECT pg_backend_pid()", "$4", "TRUE"
	args := []any{want.Tenant, f.name, s6Version, want.Lifecycle.Disabled.Time}
	switch f.dialect {
	case dialectMySQL:
		idQuery, stamp = "SELECT CONNECTION_ID()", "?"
		args = []any{want.Lifecycle.Disabled.Time, want.Tenant, f.name, s6Version}
	case dialectMSSQL:
		idQuery, stamp, truth = "SELECT @@SPID", "@p4", "1"
	}
	var holderID int
	if err := holder.QueryRowContext(ctx, idQuery).Scan(&holderID); err != nil {
		t.Fatal(err)
	}
	res, err := holder.ExecContext(ctx, "UPDATE workflow_defs SET exposure = 'internal', gc_eligible = "+truth+
		", input_validation_disabled = "+truth+", disabled_at = "+stamp+" WHERE "+f.predicate(), args...)
	if err != nil {
		t.Fatalf("seed locked lifecycle row: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("seed locked lifecycle row: affected %d, error %v", n, err)
	}
	cmd := f.command(ctx, path, want, false)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	var exitErr error
	go func() { exitErr = cmd.Wait(); close(done) }()
	defer func() { cancel(); <-done }()
	f.observeReplacement(t, ctx, holderID, done)
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	<-done
	if exitErr != nil {
		t.Fatalf("CLI failed after lifecycle commit: %v", exitErr)
	}
}

func (f s6Direct) observeReplacement(t *testing.T, ctx context.Context, holder int, done <-chan struct{}) {
	t.Helper()
	probe, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var last, wait string
	for {
		statement, kind, err := f.blockedStatement(probe, holder)
		if err == nil {
			last, wait = statement, kind
			upper := strings.ToUpper(statement)
			if strings.Contains(upper, "WORKFLOW_DEFS") && (strings.Contains(upper, "FOR UPDATE") || strings.Contains(upper, "UPDLOCK") && strings.Contains(upper, "HOLDLOCK")) {
				t.Logf("observed %s replacement read waiting on holder %d (%s)", f.dialect, holder, kind)
				return
			}
		} else if !errors.Is(err, sql.ErrNoRows) && probe.Err() == nil {
			t.Fatalf("UNMEASURED: %s replacement observation: %v", f.dialect, err)
		}
		select {
		case <-done:
			t.Fatalf("UNMEASURED: %s CLI exited before replacement wait (holder %d, last wait %q, statement %q)", f.dialect, holder, wait, last)
		case <-probe.Done():
			t.Fatalf("UNMEASURED: %s replacement wait timed out (holder %d, last wait %q, statement %q)", f.dialect, holder, wait, last)
		case <-tick.C:
		}
	}
}

func (f s6Direct) blockedStatement(ctx context.Context, holder int) (statement, wait string, err error) {
	var row *sql.Row
	switch f.dialect {
	case dialectPostgres:
		row = f.db.QueryRowContext(ctx, `SELECT query, wait_event FROM pg_stat_activity
   WHERE datname = current_database() AND wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, holder)
	case dialectMySQL:
		// Execute text can be truncated at an embedded NUL in the WASM parameter.
		// A sole prepared statement on the waiting thread gives its unbound SQL.
		row = f.db.QueryRowContext(ctx, `SELECT COALESCE(prepared.SQL_TEXT, s.DIGEST_TEXT, s.SQL_TEXT, r.PROCESSLIST_INFO, ''), l.LOCK_MODE
   FROM performance_schema.data_lock_waits w
   JOIN performance_schema.data_locks l ON l.ENGINE_LOCK_ID = w.REQUESTING_ENGINE_LOCK_ID AND l.ENGINE = w.ENGINE
   JOIN performance_schema.threads b ON b.THREAD_ID = w.BLOCKING_THREAD_ID
   JOIN performance_schema.threads r ON r.THREAD_ID = w.REQUESTING_THREAD_ID
   LEFT JOIN performance_schema.events_statements_current s ON s.THREAD_ID = r.THREAD_ID
   LEFT JOIN (
    SELECT OWNER_THREAD_ID, MAX(SQL_TEXT) AS SQL_TEXT
    FROM performance_schema.prepared_statements_instances
    GROUP BY OWNER_THREAD_ID HAVING COUNT(*) = 1
   ) prepared ON prepared.OWNER_THREAD_ID = r.THREAD_ID
   WHERE b.PROCESSLIST_ID = ? AND l.OBJECT_SCHEMA = ? AND l.OBJECT_NAME = 'workflow_defs'`, holder, f.database)
	case dialectMSSQL:
		row = f.db.QueryRowContext(ctx, `SELECT SUBSTRING(s.text, r.statement_start_offset/2 + 1,
   (CASE r.statement_end_offset WHEN -1 THEN DATALENGTH(s.text) ELSE r.statement_end_offset END - r.statement_start_offset)/2 + 1), r.wait_type
   FROM sys.dm_exec_requests r CROSS APPLY sys.dm_exec_sql_text(r.sql_handle) s
   WHERE r.database_id = DB_ID() AND r.blocking_session_id = @p1 AND r.wait_type LIKE 'LCK[_]M[_]%'`, holder)
	}
	err = row.Scan(&statement, &wait)
	return
}
