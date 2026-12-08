package engine

// cleat#4553 (SQL Server, producers): helpers shared by the change feed's SQL Server schema tests.
//
// Every test here opens its OWN database rather than using testutil.MSSQLTestDB's shared one. Two
// reasons: the migration tests must apply 026 to a database that has not already recorded it, and
// the switch's TRUNCATE empties the feed tables for every tenant -- on the shared database that
// would be visible to, and raced by, every other SQL Server test in the binary.

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// mssqlFeedRequire is the ONE place the feed's SQL Server tests skip, so
// scripts/check-skips.sh records one baseline line and the skip names stay the individual tests.
func mssqlFeedRequire(t *testing.T) {
	t.Helper()
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping SQL Server tests")
	}
}

// mssqlFeedAdminDSN is the DSN the configured server is reached on. mssqlFeedRequire has already
// established that CLEAT_TEST_MSSQL is set when this is called.
func mssqlFeedAdminDSN() string { return os.Getenv("CLEAT_TEST_MSSQL") }

// mssqlFeedDSNFor replaces a sqlserver DSN's database. The database lives in the QUERY string for
// this driver, not the path, which is why engine/schema_bootstrap_test.go's swapDatabase (that
// sets the path) cannot be reused here.
func mssqlFeedDSNFor(base, dbName string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("database", dbName)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// mssqlFeedScratchDB creates an empty database, dropped on cleanup, and returns a pool on it
// together with its DSN. It applies NO schema; callers that want the shipped one call mssqlFeedDB.
func mssqlFeedScratchDB(t *testing.T, suffix string) (*sql.DB, string) {
	t.Helper()
	mssqlFeedRequire(t)
	ctx := context.Background()
	base := mssqlFeedAdminDSN()
	dbName := "cleat_test_4553_feed_" + suffix

	raw, err := sql.Open("sqlserver", base)
	if err != nil {
		t.Fatalf("open admin connection: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if err := raw.PingContext(ctx); err != nil {
		// Configured and unreachable is a FAILURE, not a skip -- the same distinction
		// testutil.TestDB draws. An unset DSN skipped above.
		t.Fatalf("CLEAT_TEST_MSSQL is set but unreachable: %v", err)
	}

	drop := fmt.Sprintf(
		"IF DB_ID('%s') IS NOT NULL BEGIN ALTER DATABASE [%s] SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE [%s]; END",
		dbName, dbName, dbName)
	if _, err := raw.ExecContext(ctx, drop); err != nil {
		t.Fatalf("drop any %s left by a prior interrupted run: %v", dbName, err)
	}
	if _, err := raw.ExecContext(ctx, "CREATE DATABASE ["+dbName+"]"); err != nil {
		t.Fatalf("create %s: %v", dbName, err)
	}
	// Registered BEFORE the pool opens, so LIFO runs db.Close first and the drop second.
	t.Cleanup(func() {
		if _, err := raw.ExecContext(context.Background(), drop); err != nil {
			t.Logf("cleanup: drop %s: %v", dbName, err)
		}
	})

	dsn, err := mssqlFeedDSNFor(base, dbName)
	if err != nil {
		t.Fatalf("derive DSN for %s: %v", dbName, err)
	}
	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		t.Fatalf("open %s: %v", dbName, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.PingContext(ctx); err != nil {
		t.Fatalf("ping %s: %v", dbName, err)
	}
	return db, dsn
}

// mssqlFeedDB is a private database carrying the shipped SQL Server schema, which includes 026.
func mssqlFeedDB(t *testing.T, suffix string) (*sql.DB, string) {
	t.Helper()
	db, dsn := mssqlFeedScratchDB(t, suffix)
	testutil.SetupMSSQLFullSchema(t, db)
	return db, dsn
}

// mssqlFeedConn pins a connection and points its security-policy key at one tenant. A *sql.Conn and
// not the pool: sp_set_session_context is per-connection, and go-mssqldb clears it on recycle.
func mssqlFeedConn(t *testing.T, db *sql.DB, tenant string) *sql.Conn {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("open connection: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(ctx,
		`EXEC sp_set_session_context @key = @p1, @value = @p2`, "tenant_id", tenant); err != nil {
		t.Fatalf("set tenant session key: %v", err)
	}
	return conn
}

// mssqlFeedEpoch reads the switch's current epoch as text, so it can be compared before and after
// an enable/disable. CONVERT rather than scanning a uniqueidentifier directly.
func mssqlFeedEpoch(t *testing.T, db *sql.DB) string {
	t.Helper()
	var epoch string
	if err := db.QueryRowContext(context.Background(),
		`SELECT CONVERT(nvarchar(36), epoch) FROM dbo.change_feed_meta WHERE id = 1`).Scan(&epoch); err != nil {
		t.Fatalf("read the switch epoch: %v", err)
	}
	// The read projects LOWER(CONVERT(nvarchar(36), epoch)) (the feed's own UUID is lower case on every dialect), so the expected value is lower case too.
	return strings.ToLower(epoch)
}

// mssqlFeedEnabled reads the switch state.
func mssqlFeedEnabled(t *testing.T, db *sql.DB) bool {
	t.Helper()
	var enabled bool
	if err := db.QueryRowContext(context.Background(),
		`SELECT enabled FROM dbo.change_feed_meta WHERE id = 1`).Scan(&enabled); err != nil {
		t.Fatalf("read the switch state: %v", err)
	}
	return enabled
}

// mssqlFeedEnable runs the switch's enable and returns the new epoch.
func mssqlFeedEnable(t *testing.T, db *sql.DB) string {
	t.Helper()
	mssqlFeedExec(t, db, `EXEC admin.change_feed_enable`)
	return mssqlFeedEpoch(t, db)
}

// mssqlFeedDisable runs the switch's disable and returns the new epoch.
func mssqlFeedDisable(t *testing.T, db *sql.DB) string {
	t.Helper()
	mssqlFeedExec(t, db, `EXEC admin.change_feed_disable`)
	return mssqlFeedEpoch(t, db)
}

// mssqlFeedExec runs a batch that returns a result set (the switch procedures return the epoch).
// Exec discards it; the epoch is read back separately so a uniqueidentifier is never scanned.
func mssqlFeedExec(t *testing.T, db *sql.DB, stmt string) {
	t.Helper()
	if _, err := db.ExecContext(context.Background(), stmt); err != nil {
		t.Fatalf("%s: %v", firstLine(stmt), err)
	}
}

// mssqlFeedRow is a workflow_changes row as the assertions read it.
type mssqlFeedRow struct {
	RunID     string
	ChangeSeq int64
	Kind      string
	Status    sql.NullString
	State     sql.NullString
	Pos       []byte
}

// mssqlFeedRows returns one run's rows in pos order. Reads through conn, so the caller's tenant
// context decides what is visible -- a row that is not returned may be another tenant's.
func mssqlFeedRows(t *testing.T, conn *sql.Conn, runID string) []mssqlFeedRow {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), `
		SELECT run_id, change_seq, kind, status, state, pos
		FROM dbo.workflow_changes WHERE run_id = @p1 ORDER BY pos`, runID)
	if err != nil {
		t.Fatalf("read feed rows for %s: %v", runID, err)
	}
	defer rows.Close()
	var out []mssqlFeedRow
	for rows.Next() {
		var r mssqlFeedRow
		if err := rows.Scan(&r.RunID, &r.ChangeSeq, &r.Kind, &r.Status, &r.State, &r.Pos); err != nil {
			t.Fatalf("scan feed row: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read feed rows for %s: %v", runID, err)
	}
	return out
}

// mssqlFeedCount counts a feed table through conn. The table name is one of the three literals
// below, never a request value.
func mssqlFeedCount(t *testing.T, conn *sql.Conn, table string) int {
	t.Helper()
	switch table {
	case "workflow_changes", "workflow_change_heads", "workflow_change_marks":
	default:
		t.Fatalf("mssqlFeedCount: %q is not a feed table", table)
	}
	var n int
	if err := conn.QueryRowContext(context.Background(),
		`SELECT count(*) FROM dbo.`+table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// mssqlFeedSeed inserts one row in each of the three feed tables for the tenant conn is pointed at.
func mssqlFeedSeed(t *testing.T, conn *sql.Conn, tenant, runID string) {
	t.Helper()
	ctx := context.Background()
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, kind)
		  VALUES (@p1, 'feed-def', @p2, 1, 'created')`, []any{tenant, runID}},
		{`INSERT INTO dbo.workflow_change_heads (tenant_id, run_id) VALUES (@p1, @p2)`, []any{tenant, runID}},
		{`INSERT INTO dbo.workflow_change_marks (tenant_id) VALUES (@p1)`, []any{tenant}},
	} {
		if _, err := conn.ExecContext(ctx, stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed a feed row for %s: %v\n%s", runID, err, firstLine(stmt.sql))
		}
	}
}
