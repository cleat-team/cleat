package engine

// cleat#4553 (SQL Server, producers), part A: the three feed tables carry a TenantFilter_* policy
// from migration 026, the same shape dbo.workflow_instances gets from 003_procedures.sql.

import (
	"context"
	"testing"
)

// TestTheChangeFeedTablesAreTenantIsolatedOnSQLServer writes one row in each feed table for tenant
// A, and reads it through A and through B. B must see nothing; A must still see its own row (the
// known positive, without which a policy that hides everything from everyone would pass). A
// connection with no session context must both read nothing and be refused a write with SQL
// Server's block-predicate error.
func TestTheChangeFeedTablesAreTenantIsolatedOnSQLServer(t *testing.T) {
	db, _ := mssqlFeedDB(t, "isolation")
	ctx := context.Background()
	const (
		tenantA = "45530000-0000-4000-8000-0000000000a1"
		tenantB = "45530000-0000-4000-8000-0000000000b1"
		runA    = "feed-isolation-run-a"
	)

	connA := mssqlFeedConn(t, db, tenantA)
	connB := mssqlFeedConn(t, db, tenantB)

	mssqlFeedSeed(t, connA, tenantA, runA)

	// A sees its own three rows. This is also the seed's precondition: a zero here would make every
	// "B sees zero" below vacuous.
	for _, table := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		if n := mssqlFeedCount(t, connA, table); n != 1 {
			t.Fatalf("PRECONDITION FAILED: tenant A sees %d row(s) in %s, want 1", n, table)
		}
		if n := mssqlFeedCount(t, connB, table); n != 0 {
			t.Errorf("tenant B sees %d of tenant A's row(s) in %s, want 0", n, table)
		}
	}

	rows := mssqlFeedRows(t, connA, runA)
	if len(rows) != 1 {
		t.Fatalf("tenant A reads %d row(s) for its run, want 1", len(rows))
	}
	if rows[0].Kind != "created" {
		t.Errorf("the seeded row's kind is %q, want created", rows[0].Kind)
	}

	// The known positive, stated on its own: after B has read, A's row is still there. A policy
	// that hid the row from A too would make every assertion above pass for the wrong reason.
	if n := mssqlFeedCount(t, connA, "workflow_changes"); n != 1 {
		t.Errorf("after tenant B's read, tenant A sees %d row(s) in workflow_changes, want 1 "+
			"(the isolation check must not be satisfied by hiding the row from everyone)", n)
	}

	// A connection with no session context: the shape an operator gets from sqlcmd. It must read
	// nothing and its write must be refused, not silently dropped.
	bare, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("open bare connection: %v", err)
	}
	t.Cleanup(func() { _ = bare.Close() })
	if n := mssqlFeedCount(t, bare, "workflow_changes"); n != 0 {
		t.Errorf("a connection with no session context reads %d row(s) in workflow_changes, want 0", n)
	}
	_, err = bare.ExecContext(ctx,
		`INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, kind)
		 VALUES (@p1, 'feed-def', 'feed-bare-run', 1, 'created')`, tenantA)
	if err == nil {
		t.Error("a connection with no session context inserted into workflow_changes; the block predicate did not refuse it")
	} else if !isMSSQLBlockPredicateError(err) {
		t.Errorf("the no-context INSERT failed for a reason other than the block predicate, so this "+
			"proves nothing about the policy: %v", err)
	}
}
