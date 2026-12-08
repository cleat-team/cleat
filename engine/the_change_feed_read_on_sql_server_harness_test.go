package engine

// cleat#4553 (SQL Server, read): helpers shared by the SQL Server change feed read tests.
//
// ORDER OF FIXTURES. admin.change_feed_enable TRUNCATEs the three feed tables (migration 026), so a run started BEFORE rig.enable() leaves no `created` row in the
// feed, and a run started after it leaves one. newReadFixtureMS starts its runs first and enables second, as the MySQL read's newReadFixture does, so a page holds exactly
// the rows a test emits with emitCommittedMS / emitOpenMS and "change_seq n then n+1" and the row counts line up.

import (
	"context"
	"database/sql"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// mssqlReadDeadlineMS bounds every read, so an unexpected lock wait fails and names what it waited for. mssqlWaitWindowMS is shorter, so a read that does not block
// and should have is reported by the wait assertion, not by the read's own deadline.
const (
	mssqlReadDeadlineMS = 10 * time.Second
	mssqlWaitWindowMS   = 5 * time.Second
)

var emitNonceMS atomic.Int64

// withoutRCSI turns READ_COMMITTED_SNAPSHOT OFF before any pool or store is opened, in the form setRCSI uses. The database is private to the rig, so nothing is restored.
func withoutRCSI() mssqlFeedRigOpt {
	return func(r *mssqlFeedRig, _ *rigConfig) {
		c, err := r.admin.Conn(r.ctx)
		if err != nil {
			r.t.Fatalf("open a connection for ALTER DATABASE: %v", err)
		}
		_, err = c.ExecContext(r.ctx, `ALTER DATABASE CURRENT SET READ_COMMITTED_SNAPSHOT OFF WITH ROLLBACK IMMEDIATE`)
		_ = c.Close()
		if err != nil {
			r.t.Fatalf("disable read committed snapshot: %v", err)
		}
		r.admin.SetMaxIdleConns(0)
		r.admin.SetMaxIdleConns(2)
	}
}

// rcsiIsOn reads the mode the rig's database actually has.
func rcsiIsOn(t *testing.T, rig *mssqlFeedRig) bool {
	t.Helper()
	var on bool
	if err := rig.admin.QueryRowContext(rig.ctx, `SELECT is_read_committed_snapshot_on FROM sys.databases WHERE name = DB_NAME()`).Scan(&on); err != nil {
		t.Fatalf("UNMEASURED: read the isolation setting: %v", err)
	}
	return on
}

// bothRCSIModes runs fn once with READ_COMMITTED_SNAPSHOT off and once with it on, each on its own rig, and proves the mode took before fn runs.
func bothRCSIModes(t *testing.T, suffix string, fn func(t *testing.T, rig *mssqlFeedRig, rcsi bool)) {
	t.Helper()
	for _, c := range []struct {
		name string
		on   bool
		opt  mssqlFeedRigOpt
	}{{"rcsi=off", false, withoutRCSI()}, {"rcsi=on", true, withRCSI()}} {
		t.Run(c.name, func(t *testing.T) {
			rig := mssqlFeedProducerRig(t, suffix+"_"+c.name[5:], c.opt)
			rig.t = t
			if got := rcsiIsOn(t, rig); got != c.on {
				t.Fatalf("PRECONDITION FAILED: is_read_committed_snapshot_on = %v, want %v", got, c.on)
			}
			t.Logf("precondition: is_read_committed_snapshot_on = %v", c.on)
			fn(t, rig, c.on)
		})
	}
}

// newReadFixtureMS deploys readDef for tenant A, starts one run per id, and then enables the feed (see the file header for the order).
func newReadFixtureMS(t *testing.T, rig *mssqlFeedRig, runIDs ...string) *MSSQLStore {
	t.Helper()
	rig.deployDef(rig.tenantA, readDef)
	for _, id := range runIDs {
		rig.startRun(rig.tenantA, id, readDef)
	}
	rig.enable()
	return rig.storeFor(rig.tenantA)
}

func readMS(t *testing.T, st *MSSQLStore, after *ChangeFeedCursor, limit int) (ChangeFeedPage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mssqlReadDeadlineMS)
	defer cancel()
	return st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: after, Limit: limit})
}

func latestMS(t *testing.T, st *MSSQLStore) ChangeFeedCursor {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mssqlReadDeadlineMS)
	defer cancel()
	p, err := st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, Latest: true})
	if err != nil {
		t.Fatalf("read latest: %v", err)
	}
	if len(p.Rows) != 0 {
		t.Fatalf("a latest read returned %d rows, want 0", len(p.Rows))
	}
	return p.Next
}

func mustReadMS(t *testing.T, st *MSSQLStore, after ChangeFeedCursor, limit int) ChangeFeedPage {
	t.Helper()
	p, err := readMS(t, st, &after, limit)
	if err != nil {
		t.Fatalf("read after %+v: %v", after.Pos, err)
	}
	return p
}

// emitStmtMS is the statement that emits one feed row for a run: query_state changes to a value distinct per call (an unchanged state emits nothing), and the run stays live.
const emitStmtMS = `UPDATE dbo.workflow_instances SET query_state = @p2 WHERE id = @p1`

func nextStateMS() string { return fmt.Sprintf(`{"n":"%d"}`, emitNonceMS.Add(1)) }

// emitCommittedMS emits one feed row for runID in its own committed transaction, as the app login, and returns its position.
func emitCommittedMS(t *testing.T, rig *mssqlFeedRig, tenant, runID string) uint64 {
	t.Helper()
	tx, _, pos := emitOpenMS(t, rig, tenant, runID)
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit the emitter of %s: %v", runID, err)
	}
	return pos
}

// emitOpenMS emits one feed row for runID in a raw transaction that STAYS OPEN, on a connection of its own as the app login pinned to the tenant. It returns the
// transaction, its session id and the new row's position (read inside the transaction), and rolls the transaction back in t.Cleanup (a no-op once ended). The run
// must have been started beforehand.
func emitOpenMS(t *testing.T, rig *mssqlFeedRig, tenant, runID string) (tx *sql.Tx, spid int, pos uint64) {
	t.Helper()
	conn := rig.appConn(tenant)
	ctx := context.Background()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin an emitter for %s: %v", runID, err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.ExecContext(ctx, emitStmtMS, runID, nextStateMS()); err != nil {
		t.Fatalf("setup: update run %s: %v", runID, err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT @@SPID`).Scan(&spid); err != nil {
		t.Fatalf("read the emitter's @@SPID: %v", err)
	}
	var p int64
	err = tx.QueryRowContext(ctx, `SELECT TOP (1) CONVERT(bigint, pos) FROM dbo.workflow_changes WHERE run_id = @p1 ORDER BY change_seq DESC`, runID).Scan(&p)
	if err != nil {
		t.Fatalf("setup: the UPDATE of run %s emitted no feed row the emitter can see (is the switch on? did the value change?): this is a failure of the test's setup, not a finding about the read: %v", runID, err)
	}
	return tx, spid, uint64(p)
}

// insertFeedRowMS commits one feed row for a run of readDef with a plain INSERT, as sa pinned to the tenant, and returns its position. It exists for the tests that need a SECOND
// position to commit while an emitter is open: with READ_COMMITTED_SNAPSHOT off a second emitting UPDATE waits on the first one's open transaction (observed: the first run of
// TestASQLServerFeedRowCommittedOutOfPositionOrderIsDelivered hung in the second emitter's UPDATE; which lock it waits on is UNMEASURED), so only a direct INSERT can commit
// a later position beside an open emitter in both modes. Its rowversion is assigned by the engine exactly as the trigger's is.
func insertFeedRowMS(t *testing.T, rig *mssqlFeedRig, tenant, runID string) uint64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mssqlReadDeadlineMS)
	defer cancel()
	obs := rig.observe(tenant)
	if _, err := obs.ExecContext(ctx, `INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, state) VALUES (@p1, @p2, @p3, 1, 1, N'running', N'changed', N'{"n":"ins"}')`,
		tenant, readDef, runID); err != nil {
		t.Fatalf("setup: insert a feed row for %s: %v", runID, err)
	}
	var p int64
	if err := obs.QueryRowContext(ctx, `SELECT CONVERT(bigint, pos) FROM dbo.workflow_changes WHERE run_id = @p1`, runID).Scan(&p); err != nil {
		t.Fatalf("setup: read the position of %s: %v", runID, err)
	}
	return uint64(p)
}
