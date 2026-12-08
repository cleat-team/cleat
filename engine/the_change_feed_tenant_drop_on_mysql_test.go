package engine

// cleat#4553 (MySQL). A tenant database with feed rows present drops successfully.
//
// This is the WHOLE of the tenant-drop requirement on MySQL, and it is one statement: MySQLStoreFactory.DropTenantDatabase issues `DROP DATABASE IF EXISTS
// `cleat_<tenant>``, and the feed's tables live in that same database, so dropping the database drops them. There is no per-table delete to add, and no
// ordering to get wrong (the opposite of PostgreSQL, where drop_tenant must delete rows in dependency order).
//
// MySQL is single-tenant per database and has no row-level security, so there is no cross-tenant test to write here; inventing one would test a mechanism
// this dialect does not have.
//
// Mutant: none. The only mutation available removes the DROP DATABASE statement itself, which is also what this test's own cleanup uses, so a red would not
// be attributable to this guard. Recorded as a finding in the PR body, per CLAUDE.md rule 6.

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/cleat-team/cleat/migration"
)

func TestTheChangeFeedTenantDropOnMySQL(t *testing.T) {
	base := mysqlChangeFeedSkipIfUnset(t)
	ctx := context.Background()

	admin, err := sql.Open("mysql", base)
	if err != nil {
		t.Fatalf("open the MySQL admin connection: %v", err)
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		t.Fatalf("CLEAT_TEST_MYSQL is set but its server is unreachable: %v", err)
	}

	const tenantID = "11111111-1111-1111-1111-111111111111"
	dbName := MySQLTenantDatabaseName(tenantID)
	if dbName != "cleat_11111111_1111_1111_1111_111111111111" {
		t.Fatalf("MySQLTenantDatabaseName(%q) = %q; this test's cleanup and the factory must agree on the name", tenantID, dbName)
	}
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + dbName + "`"); err != nil {
		t.Fatalf("drop a leftover %s: %v", dbName, err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + dbName + "`"); err != nil {
		t.Fatalf("create %s: %v", dbName, err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS `" + dbName + "`") })

	cfg, err := mysql.ParseDSN(base)
	if err != nil {
		t.Fatalf("parse CLEAT_TEST_MYSQL: %v", err)
	}
	cfg.DBName = dbName
	tdb, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatalf("open %s: %v", dbName, err)
	}
	defer tdb.Close()
	if err := migration.NewRunner(tdb, migration.DialectMySQL, filepath.Join("..", "migrations")).Run(ctx); err != nil {
		t.Fatalf("apply the chain to the tenant database: %v", err)
	}

	// Feed rows present, with the feed on: an enable, then one emitting write per run, plus a tombstone-shaped row nothing reads yet.
	var epoch string
	if err := tdb.QueryRowContext(ctx, "CALL change_feed_enable()").Scan(&epoch); err != nil {
		t.Fatalf("enable the feed in the tenant database: %v", err)
	}
	store := NewMySQLStore(tdb).WithTenant(tenantID)
	if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: "drop-def", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1}); err != nil {
		t.Fatalf("deploy a definition: %v", err)
	}
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("drop-run-%d", i)
		if _, _, err := store.StartNewRun(ctx, id, "drop-def", 1, []byte(`{}`), "", tenantID, 0); err != nil {
			t.Fatalf("start %s: %v", id, err)
		}
	}
	var feedRows int
	if err := tdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflow_changes`).Scan(&feedRows); err != nil {
		t.Fatalf("count the feed rows: %v", err)
	}
	if feedRows == 0 {
		t.Fatal("PRECONDITION FAILED: the tenant database holds no feed row, so this test would drop an empty feed and prove nothing")
	}

	masterDB, err := sql.Open("mysql", base)
	if err != nil {
		t.Fatalf("open the factory's master connection: %v", err)
	}
	defer masterDB.Close()
	factory := NewMySQLStoreFactory(masterDB, base)

	if err := factory.DropTenantDatabase(tenantID); err != nil {
		t.Fatalf("DropTenantDatabase with %d feed row(s) present: %v", feedRows, err)
	}
	var n int
	if err := admin.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.SCHEMATA WHERE SCHEMA_NAME = ?`, dbName).Scan(&n); err != nil {
		t.Fatalf("look the database up after the drop: %v", err)
	}
	if n != 0 {
		t.Fatalf("%s still exists after DropTenantDatabase", dbName)
	}
}
