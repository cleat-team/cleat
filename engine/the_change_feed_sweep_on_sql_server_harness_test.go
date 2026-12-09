package engine

// cleat#4553 (SQL Server, sweeper and setter): helpers shared by the SQL Server change feed sweep, setter and reset-epoch tests.
//
// THE RULE FOR AGED ROWS. pos is a rowversion (026), and any UPDATE of a feed row gives it a new, highest position. So no helper ages a row by UPDATE: every aged
// row is INSERTed with an explicit changed_at, and position order is insertion order. Heads carry no rowversion, so a head may be aged by UPDATE.
//
// EVERY COUNT of a feed table goes through countTenantMS (a connection pinned to one tenant, with an explicit tenant_id predicate), never through rig.admin: the
// TenantFilter_* policies have no sa bypass (003_procedures.sql:321-326, READ), so an unpinned count reads 0 whatever the table holds. Every test that asserts
// emptiness or survival first asserts a non-zero precondition.

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

const mssqlSweepDeadlineMS = 15 * time.Second

// insertAgedFeedRowMS commits one feed row of readDef with an explicit changed_at, on the tenant-pinned observer, and returns its position.
func insertAgedFeedRowMS(t *testing.T, rig *mssqlFeedRig, tenant, runID string, seq int64, changedAt time.Time) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mssqlReadDeadlineMS)
	defer cancel()
	obs := rig.observe(tenant)
	if _, err := obs.ExecContext(ctx, `INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, changed_at, state)
		VALUES (@p1, @p2, @p3, @p4, 1, N'running', N'changed', @p5, N'{"n":"aged"}')`, tenant, readDef, runID, seq, changedAt); err != nil {
		t.Fatalf("setup: insert an aged feed row for %s: %v", runID, err)
	}
	var p int64
	if err := obs.QueryRowContext(ctx, `SELECT CONVERT(bigint, pos) FROM dbo.workflow_changes WHERE tenant_id = @p1 AND run_id = @p2 AND change_seq = @p3`, tenant, runID, seq).Scan(&p); err != nil {
		t.Fatalf("setup: read the position of %s: %v", runID, err)
	}
	return uint64(p)
}

// openAgedFeedRowMS inserts an aged feed row inside a transaction that STAYS OPEN, on a connection of its own as the app login pinned to the tenant. The transaction is
// rolled back in t.Cleanup (a no-op once ended).
func openAgedFeedRowMS(t *testing.T, rig *mssqlFeedRig, tenant, runID string, changedAt time.Time) (tx *sql.Tx, spid int, pos uint64) {
	t.Helper()
	ctx := context.Background()
	conn := rig.appConn(tenant)
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin an open writer for %s: %v", runID, err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.ExecContext(ctx, `INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, changed_at, state)
		VALUES (@p1, @p2, @p3, 1, 1, N'running', N'changed', @p4, N'{"n":"open"}')`, tenant, readDef, runID, changedAt); err != nil {
		t.Fatalf("setup: insert the open row of %s: %v", runID, err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT @@SPID`).Scan(&spid); err != nil {
		t.Fatalf("read the open writer's @@SPID: %v", err)
	}
	var p int64
	if err := tx.QueryRowContext(ctx, `SELECT CONVERT(bigint, pos) FROM dbo.workflow_changes WHERE tenant_id = @p1 AND run_id = @p2`, tenant, runID).Scan(&p); err != nil {
		t.Fatalf("setup: read the open row's position: %v", err)
	}
	return tx, spid, uint64(p)
}

// ageHeadMS makes a head of the given run with changed_at = changedAt: an UPSERT, so it is right whether or not the trigger already made one.
func ageHeadMS(t *testing.T, rig *mssqlFeedRig, tenant, runID string, changedAt time.Time) {
	t.Helper()
	ctx := context.Background()
	obs := rig.observe(tenant)
	res, err := obs.ExecContext(ctx, `UPDATE dbo.workflow_change_heads SET changed_at = @p3 WHERE tenant_id = @p1 AND run_id = @p2`, tenant, runID, changedAt)
	if err != nil {
		t.Fatalf("setup: age the head of %s: %v", runID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := obs.ExecContext(ctx, `INSERT INTO dbo.workflow_change_heads (tenant_id, run_id, change_seq, changed_at) VALUES (@p1, @p2, 1, @p3)`, tenant, runID, changedAt); err != nil {
			t.Fatalf("setup: insert the head of %s: %v", runID, err)
		}
	}
}

func seedMarkMS(t *testing.T, rig *mssqlFeedRig, tenant string, pos uint64) {
	t.Helper()
	if _, err := rig.observe(tenant).ExecContext(context.Background(),
		`INSERT INTO dbo.workflow_change_marks (tenant_id, low_water_pos, updated_at) VALUES (@p1, @p2, DATEADD(DAY, -1, SYSDATETIMEOFFSET()))`, tenant, int64(pos)); err != nil {
		t.Fatalf("setup: seed the mark of %s: %v", tenant, err)
	}
}

func markMS(t *testing.T, rig *mssqlFeedRig, tenant string) (pos uint64, updatedAt time.Time) {
	t.Helper()
	var p int64
	if err := rig.observe(tenant).QueryRowContext(context.Background(),
		`SELECT low_water_pos, updated_at FROM dbo.workflow_change_marks WHERE tenant_id = @p1`, tenant).Scan(&p, &updatedAt); err != nil {
		t.Fatalf("read the mark of %s: %v", tenant, err)
	}
	return uint64(p), updatedAt
}

// countTenantMS counts a feed table for one tenant. The table is one of the three feed tables, never a request value.
func countTenantMS(t *testing.T, rig *mssqlFeedRig, tenant, table string) int {
	t.Helper()
	switch table {
	case "workflow_changes", "workflow_change_heads", "workflow_change_marks":
	default:
		t.Fatalf("countTenantMS: %q is not a feed table", table)
	}
	var n int
	if err := rig.observe(tenant).QueryRowContext(context.Background(), `SELECT count(*) FROM dbo.`+table+` WHERE tenant_id = @p1`, tenant).Scan(&n); err != nil {
		t.Fatalf("count %s for %s: %v", table, tenant, err)
	}
	return n
}

// partitionRowsMS is the RLS-blind total of a feed table.
func partitionRowsMS(t *testing.T, rig *mssqlFeedRig, table string) int64 {
	t.Helper()
	var n sql.NullInt64
	if err := rig.admin.QueryRowContext(context.Background(),
		`SELECT SUM(row_count) FROM sys.dm_db_partition_stats WHERE object_id = OBJECT_ID(N'dbo.' + @p1) AND index_id IN (0, 1)`, table).Scan(&n); err != nil {
		t.Fatalf("count the partitions of %s: %v", table, err)
	}
	return n.Int64
}

// sweepMS runs sweepChangeFeed in a goroutine and waits for it at most `timeout`. On expiry it reads the blocking chain WHILE the request is still blocked (a cancelled
// request no longer shows as blocked), then cancels and fails with that chain in the message.
func sweepMS(t *testing.T, rig *mssqlFeedRig, st *MSSQLStore, h mssqlChangeFeedSweepHooks, timeout time.Duration) (ChangeFeedSweep, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		out ChangeFeedSweep
		err error
	}
	ch := make(chan result, 1)
	go func() {
		o, e := st.sweepChangeFeed(ctx, h)
		ch <- result{o, e}
	}()
	select {
	case r := <-ch:
		return r.out, r.err
	case <-time.After(timeout):
		chain := ""
		rows, err := rig.admin.QueryContext(context.Background(), `SELECT session_id, blocking_session_id, wait_type, ISNULL(wait_resource, N'') FROM sys.dm_exec_requests WHERE blocking_session_id <> 0`)
		if err == nil {
			for rows.Next() {
				var s, b int
				var w, r string
				_ = rows.Scan(&s, &b, &w, &r)
				chain += fmt.Sprintf(" [session %d blocked by %d on %s %s]", s, b, w, r)
			}
			rows.Close()
		}
		cancel()
		select {
		case <-ch:
		case <-time.After(10 * time.Second):
		}
		t.Fatalf("the sweep did not return within %v; blocking chain:%s", timeout, chain)
		return ChangeFeedSweep{}, nil
	}
}
