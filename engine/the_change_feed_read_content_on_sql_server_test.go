package engine

// cleat#4553 (SQL Server, read): what a page holds, who may read it, and where a cursor stops being valid. None of these has a concurrent transaction, so each runs once with
// READ_COMMITTED_SNAPSHOT off: RCSI changes only what a reader sees of an uncommitted version. Nothing is sealed on SQL Server, so there is no digest and no sealed round trip.

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

func readReqMS(t *testing.T, st *MSSQLStore, req ChangeFeedRead) (ChangeFeedPage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), mssqlReadDeadlineMS)
	defer cancel()
	return st.ReadChanges(ctx, req)
}

// emitStateMS updates a run's query_state to a given value in its own committed transaction as the app login.
func emitStateMS(t *testing.T, rig *mssqlFeedRig, tenant, runID, state string) {
	t.Helper()
	if _, err := rig.appConn(tenant).ExecContext(context.Background(), emitStmtMS, runID, state); err != nil {
		t.Fatalf("setup: update run %s: %v", runID, err)
	}
}

func contentRig(t *testing.T, suffix string) *mssqlFeedRig {
	t.Helper()
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, suffix, withoutRCSI())
	rig.t = t
	return rig
}

func TestASQLServerFeedPageIsCutAtTheStateBudget(t *testing.T) {
	mssqlFeedRequire(t)
	rig := contentRig(t, "rdc1")
	st := newReadFixtureMS(t, rig, "r1", "r2", "r3")
	start := latestMS(t, st)
	big := strings.Repeat("x", 100)
	for _, id := range []string{"r1", "r2", "r3"} {
		emitStateMS(t, rig, rig.tenantA, id, `{"k":"`+big+`"}`)
	}
	p, err := readReqMS(t, st, ChangeFeedRead{DefName: readDef, After: &start, Limit: 100, MaxStateBytes: 150})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(p.Rows) != 1 {
		t.Fatalf("a 150-byte budget over three 101-byte rows delivered %d rows, want 1 (the first is always delivered, the second does not fit)", len(p.Rows))
	}
	if p.Next.Pos != p.Rows[0].Pos {
		t.Fatalf("next %+v is not the last delivered row %+v", p.Next.Pos, p.Rows[0].Pos)
	}
	rest := mustReadMS(t, st, p.Next, 100)
	if len(rest.Rows) != 2 {
		t.Fatalf("the resume delivered %d rows, want the remaining 2", len(rest.Rows))
	}
}

func TestASQLServerFeedPageCutByLimitResumesAtItsLastRow(t *testing.T) {
	mssqlFeedRequire(t)
	rig := contentRig(t, "rdc2")
	st := newReadFixtureMS(t, rig, "r1")
	start := latestMS(t, st)
	for i := 0; i < 3; i++ {
		emitCommittedMS(t, rig, rig.tenantA, "r1")
	}
	p := mustReadMS(t, st, start, 2)
	if len(p.Rows) != 2 {
		t.Fatalf("limit 2 over 3 rows delivered %d", len(p.Rows))
	}
	if p.Next.Pos != p.Rows[1].Pos {
		t.Fatalf("next %+v is not the last delivered row %+v: a full page must resume at its last row, not at the bound", p.Next.Pos, p.Rows[1].Pos)
	}
	rest := mustReadMS(t, st, p.Next, 2)
	if len(rest.Rows) != 1 || rest.Rows[0].ChangeSeq != 3 {
		t.Fatalf("the resume returned %d rows (first change_seq %v), want exactly change 3", len(rest.Rows), rest.Rows)
	}
}

func TestASQLServerFeedRowThatWillNotOpenIsDeliveredMarked(t *testing.T) {
	mssqlFeedRequire(t)
	rig := contentRig(t, "rdc3")
	st := newReadFixtureMS(t, rig, "r1")
	start := latestMS(t, st)
	if _, err := rig.observe(rig.tenantA).ExecContext(context.Background(),
		`INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, state) VALUES (@p1, @p2, N'bad', 1, 1, N'running', N'changed', N'not-json')`,
		rig.tenantA, readDef); err != nil {
		t.Fatalf("setup: insert an unreadable row: %v", err)
	}
	good := emitCommittedMS(t, rig, rig.tenantA, "r1")
	p := mustReadMS(t, st, start, 100)
	if len(p.Rows) != 2 || p.Rows[0].RunID != "bad" || !p.Rows[0].Unreadable || p.Rows[0].State != nil {
		t.Fatalf("page %+v, want the unreadable row delivered first, marked, with no state", p.Rows)
	}
	if p.Rows[1].Pos.XID != good || p.Rows[1].Unreadable {
		t.Fatalf("the row after the unreadable one is %+v, want the readable position %d", p.Rows[1], good)
	}
}

func TestAnUnknownDefinitionIsAnEmptySQLServerFeedPage(t *testing.T) {
	mssqlFeedRequire(t)
	rig := contentRig(t, "rdc4")
	st := newReadFixtureMS(t, rig, "r1")
	start := latestMS(t, st)
	emitCommittedMS(t, rig, rig.tenantA, "r1")
	var probe pageProbe
	p, err := readReqMS(t, st, ChangeFeedRead{DefName: "no-such-definition", After: &start, Limit: 10, afterPage: probe.hook()})
	if err != nil {
		t.Fatalf("an unknown definition: err = %v, want an empty page", err)
	}
	if len(p.Rows) != 0 || probe.bound == 0 || p.Next.Pos.XID != probe.bound-1 {
		t.Fatalf("page %+v bound %d: want no rows and next = bound-1", p, probe.bound)
	}
}

func TestASQLServerTenantReadsOnlyItsOwnFeed(t *testing.T) {
	mssqlFeedRequire(t)
	rig := contentRig(t, "rdt7")
	A, B := rig.tenantA, rig.tenantB
	rig.deployDef(A, readDef)
	rig.deployDef(B, readDef)
	rig.startRun(A, "ra1", readDef)
	rig.startRun(B, "rb1", readDef)
	rig.enable()
	stA, stB := rig.storeFor(A), rig.storeFor(B)
	startA, startB := latestMS(t, stA), latestMS(t, stB)
	emitCommittedMS(t, rig, A, "ra1")
	emitCommittedMS(t, rig, B, "rb1")
	pa, pb := mustReadMS(t, stA, startA, 100), mustReadMS(t, stB, startB, 100)
	if len(pa.Rows) != 1 || pa.Rows[0].RunID != "ra1" {
		t.Fatalf("tenant A (the known-positive) reads %+v, want exactly its run ra1: the fixture is broken if A cannot see its own row", pa.Rows)
	}
	if len(pb.Rows) != 1 || pb.Rows[0].RunID != "rb1" {
		t.Fatalf("tenant B reads %+v, want exactly its run rb1 and none of A's", pb.Rows)
	}
	// B reading with A's cursor positions sees nothing of A's either.
	if p := mustReadMS(t, stB, ChangeFeedCursor{Epoch: startA.Epoch}, 100); len(p.Rows) != 1 || p.Rows[0].RunID != "rb1" {
		t.Fatalf("tenant B from position 0 reads %+v, want only rb1", p.Rows)
	}
	// A store on a PLAIN pool (no connector applying the tenant's session context to each connection) reads A's row only because ReadChanges sets the context itself: this is
	// what makes the per-transaction setSessionContext load-bearing, since a store from the factory would pass without it.
	plain, err := sql.Open("sqlserver", rig.appDSN)
	if err != nil {
		t.Fatalf("open a plain pool: %v", err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	if p := mustReadMS(t, NewMSSQLStore(plain).WithTenant(A), startA, 100); len(p.Rows) != 1 || p.Rows[0].RunID != "ra1" {
		t.Fatalf("a store on a plain pool reads %+v, want exactly ra1 (the read must set the tenant context itself)", p.Rows)
	}
	// The policy itself, below the store: B's own connection counts only B's rows.
	var n int
	if err := rig.appConn(B).QueryRowContext(context.Background(), `SELECT count(*) FROM dbo.workflow_changes WHERE run_id = N'ra1'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("B's connection sees %d of A's feed rows (err %v), want 0", n, err)
	}
}

func TestASQLServerCursorBelowTheLowWaterMarkIsExpiredAndAtItIsNot(t *testing.T) {
	mssqlFeedRequire(t)
	rig := contentRig(t, "rdl8")
	st := newReadFixtureMS(t, rig, "r1")
	start := latestMS(t, st)
	for i := 0; i < 3; i++ {
		emitCommittedMS(t, rig, rig.tenantA, "r1")
	}
	page := mustReadMS(t, st, start, 100)
	if len(page.Rows) != 3 {
		t.Fatalf("setup: %d rows, want 3", len(page.Rows))
	}
	L := page.Rows[1].Pos.XID
	// The sweeper writes the mark later; this change reads it, so the test writes it by SQL.
	obs := rig.observe(rig.tenantA)
	res, err := obs.ExecContext(context.Background(), `UPDATE dbo.workflow_change_marks SET low_water_pos = @p2 WHERE tenant_id = @p1`, rig.tenantA, int64(L))
	if err != nil {
		t.Fatalf("setup: set the mark: %v", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		if _, err := obs.ExecContext(context.Background(), `INSERT INTO dbo.workflow_change_marks (tenant_id, low_water_pos) VALUES (@p1, @p2)`, rig.tenantA, int64(L)); err != nil {
			t.Fatalf("setup: insert the mark: %v", err)
		}
	}
	below := start
	below.Pos.XID = L - 1
	var probe pageProbe
	_, err = readReqMS(t, st, ChangeFeedRead{DefName: readDef, After: &below, Limit: 100, afterPage: probe.hook()})
	t.Logf("L = %d, hi = %d", L, probe.hi)
	if probe.hi < L {
		t.Fatalf("PRECONDITION FAILED: hi %d is below L %d, so the strict high-water check, not the mark, would refuse the cursor", probe.hi, L)
	}
	if err != ErrChangeFeedCursorExpired {
		t.Fatalf("a cursor at L-1 (%d), below the mark %d: err = %v, want ErrChangeFeedCursorExpired", L-1, L, err)
	}
	at := start
	at.Pos.XID = L
	p, err := readReqMS(t, st, ChangeFeedRead{DefName: readDef, After: &at, Limit: 100})
	if err != nil {
		t.Fatalf("a cursor AT the mark: err = %v, want a page", err)
	}
	if len(p.Rows) != 1 || p.Rows[0].Pos.XID != page.Rows[2].Pos.XID {
		t.Fatalf("a cursor at the mark returned %v, want only the row above it", positions(p))
	}
}
