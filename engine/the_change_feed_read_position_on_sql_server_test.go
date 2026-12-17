package engine

// cleat#4553 (SQL Server, read): the position rule. Every test here that has a concurrent transaction runs with READ_COMMITTED_SNAPSHOT off AND on (bothRCSIModes).
//
// WHAT A READ DOES BESIDE AN OPEN EMITTER, MEASURED (2026-12-08, SQL Server 2022 container, RCSI off, with the page statement's FORCESEEK hint): the page and `latest` reads RETURN
// while a transaction that has emitted a row is open, whether that emitter is of the same definition, of another definition of the tenant, or of another tenant; the plan is an Index Seek on
// ix_workflow_changes_poll plus key lookups on pk_workflow_changes. So no test here waits for a reader: every read has a deadline (mssqlReadDeadlineMS), and a lock wait fails it and names the read.

import (
	"context"
	"math"
	"sync/atomic"
	"testing"
)

// pageProbe records what a read reported through afterPage.
type pageProbe struct {
	bound, hi uint64
	opened    int
	calls     atomic.Int32
}

func (p *pageProbe) hook() func(bound, hi uint64, opened int) {
	return func(bound, hi uint64, opened int) { p.bound, p.hi, p.opened = bound, hi, opened; p.calls.Add(1) }
}

func positions(p ChangeFeedPage) []uint64 { return rowPositions(p) }

func has(p ChangeFeedPage, pos uint64) bool {
	for _, r := range p.Rows {
		if r.Pos.XID == pos {
			return true
		}
	}
	return false
}

func TestASQLServerFeedRowCommittedOutOfPositionOrderIsDelivered(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "rdp1a", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		start := latestMS(t, st)
		tx1, _, p1 := emitOpenMS(t, rig, rig.tenantA, "r1")
		p2 := insertFeedRowMS(t, rig, rig.tenantA, "ins2") // the HIGHER position commits first
		if p2 <= p1 {
			t.Fatalf("PRECONDITION FAILED: p2 %d is not above p1 %d", p2, p1)
		}
		mid := mustReadMS(t, st, start, 100)
		if has(mid, p1) || has(mid, p2) {
			t.Fatalf("a page read with T1 open holds p1 or p2: %v (p1=%d p2=%d)", positions(mid), p1, p2)
		}
		if mid.Next.Pos.XID >= p1 {
			t.Fatalf("next %d is not below the open transaction's position %d: a consumer holding it would skip p1 for ever", mid.Next.Pos.XID, p1)
		}
		if err := tx1.Commit(); err != nil {
			t.Fatalf("commit T1: %v", err)
		}
		got := mustReadMS(t, st, mid.Next, 100)
		if g := positions(got); len(g) != 2 || g[0] != p1 || g[1] != p2 {
			t.Fatalf("after both committed, the next read returned %v, want [%d %d] (p1 then p2; nothing skipped)", g, p1, p2)
		}
	})
}

func TestASQLServerLatestCursorTakenBesideAnOpenEmitterDeliversItsRow(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "rdp1b", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		tx, _, pos := emitOpenMS(t, rig, rig.tenantA, "r1")
		latest := latestMS(t, st)
		if latest.Pos.XID >= pos {
			t.Fatalf("latest %d is not below the open emitter's position %d", latest.Pos.XID, pos)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit: %v", err)
		}
		got := mustReadMS(t, st, latest, 100)
		if !has(got, pos) {
			t.Fatalf("the read from the latest cursor taken beside the open emitter returned %v, want position %d: the row was skipped", positions(got), pos)
		}
	})
}

func TestAnOpenSQLServerEmitterHoldsThePageBack(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "rdp2", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		start := latestMS(t, st)
		tx1, _, p1 := emitOpenMS(t, rig, rig.tenantA, "r1")
		p2 := insertFeedRowMS(t, rig, rig.tenantA, "ins2")
		p3 := insertFeedRowMS(t, rig, rig.tenantA, "ins3")
		held := mustReadMS(t, st, start, 100)
		if len(held.Rows) != 0 {
			t.Fatalf("with T1 open (p1=%d) the page returned %v (p2=%d p3=%d), want nothing", p1, positions(held), p2, p3)
		}
		if held.Next.Pos.XID >= p1 {
			t.Fatalf("next %d is not below p1 %d", held.Next.Pos.XID, p1)
		}
		if err := tx1.Commit(); err != nil {
			t.Fatalf("commit T1: %v", err)
		}
		got := mustReadMS(t, st, held.Next, 100)
		if g := positions(got); len(g) != 3 || g[0] != p1 || g[1] != p2 || g[2] != p3 {
			t.Fatalf("after T1 ended the page is %v, want [%d %d %d]", g, p1, p2, p3)
		}
	})
}

func TestTheSQLServerFeedReadsItsBoundBeforeItsPage(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "rdp2o", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		start := latestMS(t, st)
		tx, _, pos := emitOpenMS(t, rig, rig.tenantA, "r1")
		var calls atomic.Int32
		var seen atomic.Uint64
		var commitErr atomic.Value
		ctx, cancel := context.WithTimeout(context.Background(), mssqlReadDeadlineMS)
		defer cancel()
		page, err := st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &start, Limit: 100, mssqlAfterBound: func(b uint64) {
			seen.Store(b)
			calls.Add(1)
			if err := tx.Commit(); err != nil { // the emitter commits BETWEEN the bound and the page
				commitErr.Store(err)
			}
		}})
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if e := commitErr.Load(); e != nil {
			t.Fatalf("commit between the statements: %v", e)
		}
		if calls.Load() != 1 {
			t.Fatalf("the between-statements hook ran %d times, want exactly once", calls.Load())
		}
		if seen.Load() > pos {
			t.Fatalf("PRECONDITION FAILED: the bound %d is above the open emitter's position %d", seen.Load(), pos)
		}
		if has(page, pos) || page.Next.Pos.XID >= pos {
			t.Fatalf("the page %v / next %d reflects the emitter committed after the bound was read (pos %d): the bound was not read first", positions(page), page.Next.Pos.XID, pos)
		}
		got := mustReadMS(t, st, page.Next, 100)
		if !has(got, pos) {
			t.Fatalf("the next read returned %v, want position %d", positions(got), pos)
		}
	})
}

func TestOneRunsChangesArriveInPositionOrderOnSQLServer(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "rdp3", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		start := latestMS(t, st)
		var want []uint64
		for i := 0; i < 3; i++ {
			want = append(want, emitCommittedMS(t, rig, rig.tenantA, "r1"))
		}
		got := mustReadMS(t, st, start, 100)
		if len(got.Rows) != 3 {
			t.Fatalf("got %d rows, want 3: %v", len(got.Rows), positions(got))
		}
		for i, r := range got.Rows {
			if r.ChangeSeq != int64(i+1) || r.Pos.XID != want[i] {
				t.Fatalf("row %d is change_seq %d pos %d, want change_seq %d pos %d (change n, then n+1: not PostgreSQL's inversion)", i, r.ChangeSeq, r.Pos.XID, i+1, want[i])
			}
		}
	})
}

func TestAnIdleSQLServerFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "rdp4", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		ctx, cancel := context.WithTimeout(context.Background(), 3*mssqlReadDeadlineMS)
		defer cancel()
		// Stop writes to the scratch database after setup so @@DBTS stays fixed
		// while the reads exercise both sides of the same high-water mark.
		if _, err := rig.admin.ExecContext(ctx, `ALTER DATABASE CURRENT SET READ_ONLY WITH ROLLBACK IMMEDIATE`); err != nil {
			t.Fatalf("make the idle feed database read-only: %v", err)
		}
		// On an idle database MIN_ACTIVE_ROWVERSION()-1 is sometimes BELOW @@DBTS by one or two (observed: latest 2008 or 2009 against hi 2010), and only a cursor AT hi
		// distinguishes `>` from `>=`. So take `latest` until the feed's own cursor is exactly at hi, and say UNMEASURED if it never is.
		var latest ChangeFeedCursor
		var probe pageProbe
		for attempt := 0; ; attempt++ {
			if attempt == 30 {
				t.Fatalf("UNMEASURED: in 30 reads the feed's own latest cursor was never exactly at @@DBTS, so a strict-versus-inclusive high-water check was not exercised")
			}
			probe = pageProbe{}
			p, err := st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, Latest: true, afterPage: probe.hook()})
			if err != nil {
				t.Fatalf("read latest: %v", err)
			}
			if probe.bound-1 == probe.hi {
				latest = p.Next
				break
			}
		}
		page, err := st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &latest, Limit: 100, afterPage: probe.hook()})
		if err != nil {
			t.Fatalf("the feed refused its own latest cursor (at @@DBTS %d) on an idle database: %v", latest.Pos.XID, err)
		}
		if len(page.Rows) != 0 {
			t.Fatalf("an idle feed returned rows: %v", positions(page))
		}
		hi := probe.hi
		if latest.Pos.XID != hi {
			t.Fatalf("UNMEASURED: the feed's latest cursor %d was not at @@DBTS %d when read back", latest.Pos.XID, hi)
		}
		t.Logf("precondition: hi (@@DBTS) = %d, latest = %d", hi, latest.Pos.XID)
		above := latest
		above.Pos.XID = hi + 1
		var probe2 pageProbe
		_, err = st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &above, Limit: 100, afterPage: probe2.hook()})
		if probe2.hi != hi {
			t.Fatalf("UNMEASURED: @@DBTS moved from %d to %d between the reads, so the cursor above it proves nothing", hi, probe2.hi)
		}
		if err != ErrChangeFeedCursorExpired {
			t.Fatalf("a cursor one above @@DBTS (%d): err = %v, want ErrChangeFeedCursorExpired", hi+1, err)
		}
		huge := latest
		huge.Pos.XID = math.MaxUint64
		if _, err := st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &huge, Limit: 100}); err != ErrChangeFeedCursorExpired {
			t.Fatalf("a cursor above MaxInt64: err = %v, want ErrChangeFeedCursorExpired", err)
		}
	})
}

func TestADisabledSQLServerFeedRefusesEveryRead(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "rdp9", withoutRCSI())
	rig.t = t
	st := rig.storeFor(rig.tenantA)
	refuses := func(label string) {
		t.Helper()
		ctx := context.Background()
		cur := ChangeFeedCursor{Epoch: "e"}
		huge := ChangeFeedCursor{Epoch: "e", Pos: ChangeFeedPosition{XID: math.MaxUint64}}
		for name, req := range map[string]ChangeFeedRead{
			"latest":      {DefName: readDef, Latest: true},
			"cursor":      {DefName: readDef, After: &cur, Limit: 10},
			"huge cursor": {DefName: readDef, After: &huge, Limit: 10},
		} {
			if _, err := st.ReadChanges(ctx, req); err != ErrChangeFeedDisabled {
				t.Fatalf("%s, %s: err = %v, want ErrChangeFeedDisabled", label, name, err)
			}
		}
	}
	if mssqlFeedEnabled(t, rig.admin) {
		t.Fatalf("PRECONDITION FAILED: the switch is on as shipped")
	}
	refuses("as shipped")
	rig.enable()
	rig.disable()
	refuses("after enable then disable")
}
