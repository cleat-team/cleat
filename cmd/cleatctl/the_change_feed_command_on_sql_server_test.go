package main

// cleat#4553 (SQL Server, sweeper and setter): `cleatctl change-feed` on SQL Server. The migrated tests run on the SHARED database named in CLEAT_TEST_MSSQL (testutil.TestDB returns it, with the
// shipped chain applied by testutil.SetupMSSQLFullSchema), and are safe there because each leaves the switch disabled and the retention at 7 days; the unmigrated test uses a scratch database of its own.
// Every feed count goes through a connection pinned to one tenant (the TenantFilter_* policies have no sa bypass), with a non-zero precondition.

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

const cfMSTenant = "aaaaaaaa-0000-4000-8000-0000000000c1"

func cfMSDB(t *testing.T, migrate bool) *sql.DB {
	t.Helper()
	db := testutil.TestDB(t, testutil.DialectMSSQL)
	if migrate {
		testutil.SetupMSSQLFullSchema(t, db)
	}
	// The database is the SHARED one: put the switch and the retention back to their shipped values (disable also empties the three tables).
	t.Cleanup(func() {
		_, _ = db.Exec(`EXEC admin.change_feed_disable`)
		_, _ = db.Exec(`EXEC admin.change_feed_set_retention 7`)
	})
	return db
}

// cfMSPinned is a connection of db pinned to the test tenant, for counting and seeding feed rows.
func cfMSPinned(t *testing.T, db *sql.DB) *sql.Conn {
	t.Helper()
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err := c.ExecContext(context.Background(), `EXEC sp_set_session_context @key = N'tenant_id', @value = @p1`, cfMSTenant); err != nil {
		t.Fatalf("pin the tenant: %v", err)
	}
	return c
}

func cfMSMeta(t *testing.T, db *sql.DB) (enabled bool, days int, epoch string) {
	t.Helper()
	if err := db.QueryRow(`SELECT enabled, retention_days, LOWER(CONVERT(nvarchar(36), epoch)) FROM dbo.change_feed_meta WHERE id = 1`).Scan(&enabled, &days, &epoch); err != nil {
		t.Fatalf("read change_feed_meta: %v", err)
	}
	return
}

func cfMSRun(t *testing.T, db *sql.DB, stdin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	run := func() {
		defer func() {
			if r := recover(); r != nil && r != "EXIT" {
				panic(r)
			}
		}()
		orig := osExit
		defer func() { osExit = orig }()
		osExit = func(c int) { code = c; panic("EXIT") }
		withStdin(t, stdin, func() { runChangeFeed(context.Background(), db, dialectMSSQL, args) })
	}
	stdout, stderr = withExitPanicOutput(t, run)
	return stdout, stderr, code
}

func TestTheChangeFeedCommandOnSQLServerSetsTheRetention(t *testing.T) {
	db := cfMSDB(t, true)
	_, _, e0 := cfMSMeta(t, db)
	for _, c := range []struct {
		arg  string
		days int
	}{{"3d", 3}, {"168h", 7}, {"48h", 2}} {
		out, errOut, code := cfMSRun(t, db, "", "set-retention", c.arg)
		if code != 0 {
			t.Fatalf("%s: exit %d, stderr %q", c.arg, code, errOut)
		}
		_, got, _ := cfMSMeta(t, db)
		if got != c.days || !strings.Contains(out, " is now "+itoaCF(c.days)+" days") {
			t.Fatalf("%s: stored %d, output %q, want %d days stored and printed", c.arg, got, out, c.days)
		}
	}
	if _, _, e1 := cfMSMeta(t, db); e1 != e0 {
		t.Fatalf("set-retention changed the epoch")
	}
	// a value that is not whole days is refused before any SQL
	if _, errOut, code := cfMSRun(t, nil, "", "set-retention", "36h"); code != 1 || !strings.Contains(errOut, "whole days") {
		t.Fatalf("36h: exit %d stderr %q, want 1 and the whole-days refusal", code, errOut)
	}
}

func itoaCF(n int) string { return strconv.Itoa(n) }

func TestTheChangeFeedCommandOnSQLServerRefusesSchema(t *testing.T) {
	db := cfMSDB(t, true)
	_, d0, _ := cfMSMeta(t, db)
	_, errOut, code := cfMSRun(t, db, "", "set-retention", "3d", "--schema=other")
	if code != 1 || !strings.Contains(errOut, "--schema has no meaning on SQL Server") || !strings.Contains(errOut, "database=") {
		t.Fatalf("exit %d stderr %q, want 1 and the --schema refusal naming database=", code, errOut)
	}
	if _, d1, _ := cfMSMeta(t, db); d1 != d0 {
		t.Fatalf("a refused call changed the retention")
	}
}

func TestTheChangeFeedCommandOnSQLServerRefusesAnUnmigratedDatabase(t *testing.T) {
	// testutil.TestDB hands out the SHARED, migrated `cleat` database, which a test must not damage: make an EMPTY database of this test's own on the same server.
	base := cfMSDB(t, true)
	name := fmt.Sprintf("cleat_cf_unmig_%d", time.Now().UnixNano()%1000000000)
	if _, err := base.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatalf("setup: create %s: %v", name, err)
	}
	t.Cleanup(func() {
		_, _ = base.Exec("ALTER DATABASE " + name + " SET SINGLE_USER WITH ROLLBACK IMMEDIATE; DROP DATABASE " + name)
	})
	db, err := sql.Open("sqlserver", swapDSNDatabase(t, os.Getenv("CLEAT_TEST_MSSQL"), name))
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { db.Close() })
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sys.tables WHERE name = 'change_feed_meta'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("PRECONDITION FAILED: the scratch database has change_feed_meta (n=%d err=%v)", n, err)
	}
	out, errOut, code := cfMSRun(t, db, "reset-epoch\n", "reset-epoch")
	if code != 1 || !strings.Contains(errOut, "not migrated") || strings.Contains(out, "Type reset-epoch") {
		t.Fatalf("exit %d stdout %q stderr %q, want 1, 'not migrated' and no confirmation prompt", code, out, errOut)
	}
}

func cfMSSeed(t *testing.T, db *sql.DB) (c *sql.Conn) {
	t.Helper()
	c = cfMSPinned(t, db)
	if _, err := db.Exec(`EXEC admin.change_feed_enable`); err != nil {
		t.Fatalf("enable: %v", err)
	}
	for _, s := range []string{
		`INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, kind) VALUES (@p1, N'd', N'r', 1, N'changed')`,
		`INSERT INTO dbo.workflow_change_heads (tenant_id, run_id) VALUES (@p1, N'r')`,
		`INSERT INTO dbo.workflow_change_marks (tenant_id) VALUES (@p1)`,
	} {
		if _, err := c.ExecContext(context.Background(), s, cfMSTenant); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	return c
}

func cfMSCount(t *testing.T, c *sql.Conn) int {
	t.Helper()
	var n int
	if err := c.QueryRowContext(context.Background(), `SELECT (SELECT count(*) FROM dbo.workflow_changes WHERE tenant_id = @p1) + (SELECT count(*) FROM dbo.workflow_change_heads WHERE tenant_id = @p1) + (SELECT count(*) FROM dbo.workflow_change_marks WHERE tenant_id = @p1)`, cfMSTenant).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestTheChangeFeedCommandOnSQLServerResetEpochWithYesEmptiesTheFeedAndKeepsTheSwitch(t *testing.T) {
	db := cfMSDB(t, true)
	c := cfMSSeed(t, db)
	if n := cfMSCount(t, c); n != 3 {
		t.Fatalf("PRECONDITION FAILED: %d feed rows, want 3", n)
	}
	en0, d0, e0 := cfMSMeta(t, db)
	out, errOut, code := cfMSRun(t, db, "", "reset-epoch", "--yes")
	if code != 0 {
		t.Fatalf("exit %d stderr %q", code, errOut)
	}
	en1, d1, e1 := cfMSMeta(t, db)
	if e1 == e0 || en1 != en0 || d1 != d0 || !en1 {
		t.Fatalf("epoch %s -> %s, enabled %v -> %v, retention %d -> %d: want a new epoch and the switch unchanged (and on)", e0, e1, en0, en1, d0, d1)
	}
	if n := cfMSCount(t, c); n != 0 {
		t.Fatalf("%d feed rows left after reset-epoch", n)
	}
	if !strings.Contains(out, e1) || !strings.Contains(out, "Emptied:") {
		t.Fatalf("output %q does not report the new epoch %s and what was emptied", out, e1)
	}
}

func TestTheChangeFeedCommandOnSQLServerResetEpochConfirmationMismatchCancels(t *testing.T) {
	db := cfMSDB(t, true)
	c := cfMSSeed(t, db)
	_, _, e0 := cfMSMeta(t, db)
	out, _, code := cfMSRun(t, db, "no\n", "reset-epoch")
	if code != 0 || !strings.Contains(out, "cancelled") {
		t.Fatalf("exit %d output %q, want 0 and 'cancelled'", code, out)
	}
	if _, _, e1 := cfMSMeta(t, db); e1 != e0 {
		t.Fatalf("a cancelled reset changed the epoch")
	}
	if n := cfMSCount(t, c); n != 3 {
		t.Fatalf("%d feed rows after a cancelled reset, want 3", n)
	}
}
