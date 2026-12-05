package engine

// cleat#4553 (SQL Server, producers), part A: admin.change_feed_enable / _disable, from migration
// 026. PostgreSQL's twin is migrations/postgres/015 and
// engine/the_change_feed_switch_waits_for_writers_test.go; the waiting behaviour belongs to 027's
// trigger read and is not tested here.

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	mssql "github.com/microsoft/go-mssqldb"
)

// tenantConn is a tenant connection and the label a failure names it by.
type tenantConn struct {
	conn  *sql.Conn
	label string
}

// TestMSSQLTheSwitchTurnsTheFeedOnAndClearsTheTables turns the feed on and off and asserts the
// switch state, a new epoch each time, and that both tenants' seeded rows are gone afterwards.
// Two tenants rather than one, because a DELETE under row-level security would clear only the
// caller's tenant, which is the reason the procedure TRUNCATEs.
func TestMSSQLTheSwitchTurnsTheFeedOnAndClearsTheTables(t *testing.T) {
	db, _ := mssqlFeedDB(t, "switch_on_off")
	const (
		tenantA = "45530000-0000-4000-8000-0000000000a2"
		tenantB = "45530000-0000-4000-8000-0000000000b2"
	)
	connA := mssqlFeedConn(t, db, tenantA)
	connB := mssqlFeedConn(t, db, tenantB)

	mssqlFeedSeed(t, connA, tenantA, "feed-switch-run-a")
	mssqlFeedSeed(t, connB, tenantB, "feed-switch-run-b")
	for _, c := range []tenantConn{{connA, "A"}, {connB, "B"}} {
		for _, table := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
			if n := mssqlFeedCount(t, c.conn, table); n != 1 {
				t.Fatalf("PRECONDITION FAILED: tenant %s sees %d row(s) in %s, want 1", c.label, n, table)
			}
		}
	}

	epochBefore := mssqlFeedEpoch(t, db)
	epochOn := mssqlFeedEnable(t, db)
	if !mssqlFeedEnabled(t, db) {
		t.Error("the switch is off after admin.change_feed_enable")
	}
	if epochOn == epochBefore {
		t.Errorf("enabling did not generate a new epoch (%q), so a consumer could not tell it must resync", epochOn)
	}
	for _, c := range []tenantConn{{connA, "A"}, {connB, "B"}} {
		for _, table := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
			if n := mssqlFeedCount(t, c.conn, table); n != 0 {
				t.Errorf("after an enable, tenant %s still sees %d row(s) in %s, want 0 "+
					"(TRUNCATE must clear every tenant's rows, not just the caller's)", c.label, n, table)
			}
		}
	}

	epochOff := mssqlFeedDisable(t, db)
	if mssqlFeedEnabled(t, db) {
		t.Error("the switch is on after admin.change_feed_disable")
	}
	if epochOff == epochOn {
		t.Errorf("disabling did not generate a new epoch (still %q)", epochOff)
	}
}

// TestMSSQLTheSwitchRefusesAMissingMetaRow is 015's subject: a deployment with no meta row is not
// fully migrated, and the switch must refuse rather than truncate the three tables and leave the
// switch unset.
func TestMSSQLTheSwitchRefusesAMissingMetaRow(t *testing.T) {
	db, _ := mssqlFeedDB(t, "switch_missing_meta")
	ctx := context.Background()
	const tenantA = "45530000-0000-4000-8000-0000000000a3"
	connA := mssqlFeedConn(t, db, tenantA)
	mssqlFeedSeed(t, connA, tenantA, "feed-missing-meta-run")

	if n := mssqlFeedCount(t, connA, "workflow_changes"); n != 1 {
		t.Fatalf("PRECONDITION FAILED: seeded %d row(s), want 1", n)
	}

	if _, err := db.ExecContext(ctx, `DELETE FROM dbo.change_feed_meta`); err != nil {
		t.Fatalf("remove the meta row: %v", err)
	}

	_, err := db.ExecContext(ctx, `EXEC admin.change_feed_enable`)
	if err == nil {
		t.Fatal("admin.change_feed_enable succeeded on a deployment with no meta row")
	}
	var me mssql.Error
	if !errors.As(err, &me) || me.Number != 50050 {
		t.Errorf("enable failed with %v, want the procedure's own error 50050 -- an unrelated "+
			"failure would prove nothing about the missing-row guard", err)
	}

	// Nothing was truncated: the guard runs before the first TRUNCATE.
	if n := mssqlFeedCount(t, connA, "workflow_changes"); n != 1 {
		t.Errorf("after the refused enable, workflow_changes holds %d row(s), want 1 -- the "+
			"missing-row check must run before any TRUNCATE", n)
	}
	var meta int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM dbo.change_feed_meta`).Scan(&meta); err != nil {
		t.Fatal(err)
	}
	if meta != 0 {
		t.Errorf("the meta table holds %d row(s) after the refused enable, want 0 -- the rollback "+
			"did not happen", meta)
	}
}
