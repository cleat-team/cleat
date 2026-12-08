package main

// cleat#4553 (MySQL, sweeper and setter): `cleatctl change-feed` on MySQL.
//
// Every tenant database a test changes is PRIVATE to that test, apart from the default-tenant dispatch test, which changes only the retention it then restores.
// A private database is named engine.MySQLTenantDatabaseName(<fresh tenant UUID>), created the way main creates one and dropped in t.Cleanup. An empty
// CLEAT_TEST_MYSQL is a Fatalf, as in TestCheckDBCountsTheTenantsDatabaseOnMySQL (the one skip is testutil.TestDB's, for "MySQL was not asked for").

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

func cfMySQLDSN(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("CLEAT_TEST_MYSQL")
	if dsn == "" {
		t.Fatalf("CLEAT_TEST_MYSQL is unset while testutil.TestDB returned a MySQL database: set it to the same server")
	}
	return dsn
}

// newTenantDB creates a private tenant database the way main does (factory.OpenStore: CREATE DATABASE IF NOT EXISTS, no migration) and returns its tenant id
// and name; migrate applies the shipped chain to it. It is dropped in t.Cleanup.
func newTenantDB(t *testing.T, base *sql.DB, migrate bool) (tenant, name string, tdb *sql.DB) {
	t.Helper()
	ctx := context.Background()
	tenant = uuid.NewString()
	name = engine.MySQLTenantDatabaseName(tenant)
	t.Cleanup(func() {
		_, _ = base.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+quoteMySQLIdent(name))
	})
	factory, err := dialectMySQL.openStoreFactory(base, cfMySQLDSN(t), "public")
	if err != nil {
		t.Fatalf("open the store factory: %v", err)
	}
	_, closer, err := factory.OpenStore(ctx, tenant)
	if err != nil {
		t.Fatalf("create the tenant database: %v", err)
	}
	closer.Close()
	if !migrate {
		return tenant, name, nil
	}
	tdb, err = dialectMySQL.tenantScopedDB(ctx, base, cfMySQLDSN(t), tenant)
	if err != nil {
		t.Fatalf("tenantScopedDB: %v", err)
	}
	testutil.SetupMySQLFullSchema(t, tdb)
	return tenant, name, tdb
}

func cfRetention(t *testing.T, db *sql.DB) int {
	t.Helper()
	var d int
	if err := db.QueryRow(`SELECT retention_days FROM change_feed_switch WHERE id = 1`).Scan(&d); err != nil {
		t.Fatalf("read retention_days: %v", err)
	}
	return d
}

func cfEpoch(t *testing.T, db *sql.DB) string {
	t.Helper()
	var e string
	if err := db.QueryRow(`SELECT epoch FROM change_feed_switch WHERE id = 1`).Scan(&e); err != nil {
		t.Fatalf("read epoch: %v", err)
	}
	return e
}

// runMy runs runChangeFeedMySQL (tenant != "") or runChangeFeed (tenant == "") with the exit trapped, and returns stdout, stderr and the exit code (0 when osExit
// was never reached).
func runMy(t *testing.T, db *sql.DB, tenant, stdin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var a changeFeedArgs
	if tenant != "" {
		var err error
		if a, err = parseChangeFeedArgs(args); err != nil {
			t.Fatalf("parse %v: %v", args, err)
		}
	}
	run := func() {
		defer func() {
			if r := recover(); r != nil && r != "EXIT" {
				panic(r)
			}
		}()
		orig := osExit
		defer func() { osExit = orig }()
		osExit = func(c int) { code = c; panic("EXIT") }
		withStdin(t, stdin, func() {
			if tenant == "" {
				runChangeFeed(context.Background(), db, dialectMySQL, args)
				return
			}
			runChangeFeedMySQL(context.Background(), db, a, tenant)
		})
	}
	stdout, stderr = withExitPanicOutput(t, run)
	return stdout, stderr, code
}

// TestTheChangeFeedCommandOnMySQLActsOnTheTenantDatabaseNotTheBase: the base database (the one --db names) carries an inert copy of the feed tables, so a MySQL arm
// that skipped the USE would succeed against the wrong database. The two retention values are made DIFFERENT so the printed and stored figure discriminates.
func TestTheChangeFeedCommandOnMySQLActsOnTheTenantDatabaseNotTheBase(t *testing.T) {
	base := testutil.TestDB(t, testutil.DialectMySQL)
	cfMySQLDSN(t)
	tenant, name, tdb := newTenantDB(t, base, true)
	if _, err := base.Exec(`SELECT 1 FROM change_feed_switch LIMIT 1`); err != nil {
		t.Fatalf("setup: the base database has no change_feed_switch: %v", err)
	}
	baseRet := cfRetention(t, base)
	t.Cleanup(func() { _, _ = base.Exec(`UPDATE change_feed_switch SET retention_days = ? WHERE id = 1`, baseRet) })
	if _, err := base.Exec(`UPDATE change_feed_switch SET retention_days = 11 WHERE id = 1`); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, err := tdb.Exec(`UPDATE change_feed_switch SET retention_days = 7 WHERE id = 1`); err != nil {
		t.Fatalf("setup: %v", err)
	}

	out, _, code := runMy(t, base, tenant, "", "set-retention", "3d")
	if code != 0 || !strings.Contains(out, name) || !strings.Contains(out, "3 days") {
		t.Fatalf("set-retention 3d: code %d, stdout %q; want it to name %s and 3 days", code, out, name)
	}
	if got := cfRetention(t, tdb); got != 3 {
		t.Fatalf("the tenant database stores %d, want 3", got)
	}
	if got := cfRetention(t, base); got != 11 {
		t.Fatalf("the BASE database stores %d, want 11 untouched: the command acted on the database --db names", got)
	}

	baseEpoch, tenantEpoch := cfEpoch(t, base), cfEpoch(t, tdb)
	out, _, code = runMy(t, base, tenant, "", "reset-epoch", "--yes")
	if code != 0 || !strings.Contains(out, name) {
		t.Fatalf("reset-epoch --yes: code %d, stdout %q", code, out)
	}
	if cfEpoch(t, tdb) == tenantEpoch || cfEpoch(t, base) != baseEpoch {
		t.Fatalf("the reset must change the tenant database's epoch and leave the base database's")
	}
	if got := cfRetention(t, tdb); got != 3 {
		t.Fatalf("reset-epoch changed the tenant's retention to %d", got)
	}

	tenantEpoch = cfEpoch(t, tdb)
	out, _, code = runMy(t, base, tenant, "no\n", "reset-epoch")
	if code != 0 || !strings.Contains(out, "cancelled") || cfEpoch(t, tdb) != tenantEpoch {
		t.Fatalf("a confirmation mismatch: code %d, stdout %q, epoch changed %v; want exit 0, cancelled, nothing changed", code, out, cfEpoch(t, tdb) != tenantEpoch)
	}

	// 36h reaches runChangeFeedMySQL and is refused there before any SQL. 0d is refused earlier, by parseRetention, so it goes through runChangeFeed (a nil db:
	// no SQL is reached).
	if _, errOut, code := runMy(t, base, tenant, "", "set-retention", "36h"); code != 1 || !strings.Contains(errOut, "whole days") {
		t.Errorf("set-retention 36h: exit %d, stderr %q, want 1 and the whole-day message", code, errOut)
	}
	if got := cfRetention(t, tdb); got != 3 {
		t.Errorf("a refused 36h changed the retention to %d", got)
	}
	if _, errOut, code := runMy(t, nil, "", "", "set-retention", "0d"); code != 1 || !strings.Contains(errOut, "positive") {
		t.Errorf("set-retention 0d: exit %d, stderr %q, want 1 and parseRetention's refusal", code, errOut)
	}
}

// 36h is refused by the whole-day check, which runs in runChangeFeedMySQL before any SQL, so it is exercised through the dispatched entry with a nil db; 0d
// is refused earlier still, by parseRetention (changefeed.go), and the test above sends it through runChangeFeed. The procedure's own zero refusal is reached
// only by a direct CALL (TestTheMySQLRetentionSetterRefusesABadCall).
func TestChangeFeedRefusesAPartialDayRetentionOnMySQLBeforeAnySQL(t *testing.T) {
	var code int
	var recovered any
	_, stderr := withExitPanicOutput(t, func() {
		orig := osExit
		defer func() { osExit = orig }()
		osExit = func(c int) { code = c; panic("EXIT") }
		defer func() { recovered = recover(); panic("done") }()
		runChangeFeed(context.Background(), nil, dialectMySQL, []string{"set-retention", "36h"})
	})
	if recovered != "EXIT" || code != 1 || !strings.Contains(stderr, "whole days") {
		t.Fatalf("panic %v, exit %d, stderr %q: want the stubbed exit 1 with the whole-day message (a nil-pointer panic would mean SQL was reached)", recovered, code, stderr)
	}
}

// TestTheChangeFeedCommandOnMySQLDefaultsToTheDefaultTenantsDatabase goes through runChangeFeed, the dispatched entry. It touches the shared default tenant's
// database, so it sets only the retention and restores it, and runs no reset-epoch.
func TestTheChangeFeedCommandOnMySQLDefaultsToTheDefaultTenantsDatabase(t *testing.T) {
	base := testutil.TestDB(t, testutil.DialectMySQL)
	dsn := cfMySQLDSN(t)
	ctx := context.Background()
	tdb, err := dialectMySQL.tenantScopedDB(ctx, base, dsn, defaultTenantID)
	if err != nil {
		t.Fatalf("tenantScopedDB: %v", err)
	}
	testutil.SetupMySQLFullSchema(t, tdb)
	saved := cfRetention(t, tdb)
	t.Cleanup(func() { _, _ = tdb.Exec(`UPDATE change_feed_switch SET retention_days = ? WHERE id = 1`, saved) })
	want := saved + 2
	out, _, code := runMy(t, base, "", "", "set-retention", itoaDays(want))
	if code != 0 || !strings.Contains(out, engine.MySQLTenantDatabaseName(defaultTenantID)) {
		t.Fatalf("code %d, stdout %q; want it to name %s", code, out, engine.MySQLTenantDatabaseName(defaultTenantID))
	}
	if got := cfRetention(t, tdb); got != want {
		t.Fatalf("the default tenant's database stores %d, want %d", got, want)
	}
}

func itoaDays(n int) string { return strconv.Itoa(n) + "d" }

func TestTheChangeFeedCommandOnMySQLWithSchemaActsOnThatDatabase(t *testing.T) {
	base := testutil.TestDB(t, testutil.DialectMySQL)
	cfMySQLDSN(t)
	_, nameA, dbA := newTenantDB(t, base, true)
	tenantB, _, dbB := newTenantDB(t, base, true)
	out, _, code := runMy(t, base, tenantB, "", "set-retention", "4d", "--schema="+nameA)
	if code != 0 || !strings.Contains(out, nameA) {
		t.Fatalf("code %d, stdout %q", code, out)
	}
	if cfRetention(t, dbA) != 4 || cfRetention(t, dbB) == 4 {
		t.Fatalf("--schema must act on %s (got %d) and not on the default for that call (got %d)", nameA, cfRetention(t, dbA), cfRetention(t, dbB))
	}
}

// TestTheChangeFeedCommandOnMySQLRefusesAnUnmigratedDatabase: the state main leaves when no worker has ever started. The refusal is asserted on its TEXT: without
// the migration check the CALL fails too (1305), with exit status 1 as well, so the status alone would not tell the check from its absence.
func TestTheChangeFeedCommandOnMySQLRefusesAnUnmigratedDatabase(t *testing.T) {
	base := testutil.TestDB(t, testutil.DialectMySQL)
	cfMySQLDSN(t)
	tenant, name, _ := newTenantDB(t, base, false)
	for _, args := range [][]string{{"set-retention", "3d"}, {"reset-epoch", "--yes"}} {
		_, errOut, code := runMy(t, base, tenant, "", args...)
		if code != 1 || !strings.Contains(errOut, "not migrated") || !strings.Contains(errOut, name) {
			t.Errorf("%v: exit %d, stderr %q; want exit 1 naming %s and \"not migrated\"", args, code, errOut, name)
		}
	}
	var n int
	if err := base.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = ?`, name).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the unmigrated database now has %d tables (%v), want 0", n, err)
	}
}
