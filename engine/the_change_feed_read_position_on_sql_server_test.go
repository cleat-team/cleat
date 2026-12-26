package engine

// cleat#4553 (SQL Server, read): the position rule. Every test here that has a concurrent transaction runs with READ_COMMITTED_SNAPSHOT off AND on (bothRCSIModes).
//
// WHAT A READ DOES BESIDE AN OPEN EMITTER, MEASURED (2026-12-08, SQL Server 2022 container, RCSI off, with the page statement's FORCESEEK hint): the page and `latest` reads RETURN
// while a transaction that has emitted a row is open, whether that emitter is of the same definition, of another definition of the tenant, or of another tenant; the plan is an Index Seek on
// ix_workflow_changes_poll plus key lookups on pk_workflow_changes. So no test here waits for a reader: every read has a deadline (mssqlReadDeadlineMS), and a lock wait fails it and names the read.

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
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

// dbtsStableRounds bounds how many times TestAnIdleSQLServerFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired re-takes its two reads when @@DBTS moves between them. It is chosen,
// not measured: under READ_ONLY no write can land, so one move is already anomalous, and three rounds absorb a single transient (a state transition that jumps @@DBTS) while a
// mover that persists still ends the test as UNMEASURED.
const dbtsStableRounds = 3

// mssqlDBTSMoveEvidence says, as one string, what could have moved @@DBTS in the rig's database: its updateability, @@DBTS, MIN_ACTIVE_ROWVERSION(), every transaction the database
// holds (sys.dm_tran_database_transactions, with the session that owns it when there is one: a transaction with no user session is listed too) and every other session that has
// an open transaction, with the first 120 characters of its last statement. It is diagnostic only, so it never calls Fatal: a query's error is folded into the string (as "query error:", "scan error:" or "rows error:"), so READ
// THE STRING, a clean-looking one with such a marker in it measured nothing. It reads through rig.admin only and prints no DSN or credential.
func mssqlDBTSMoveEvidence(ctx context.Context, rig *mssqlFeedRig) string {
	var b strings.Builder
	var upd sql.NullString
	var dbts, minact sql.NullInt64
	if err := rig.admin.QueryRowContext(ctx, `SELECT CONVERT(nvarchar(20), DATABASEPROPERTYEX(DB_NAME(), 'Updateability')), CONVERT(bigint, @@DBTS), CONVERT(bigint, MIN_ACTIVE_ROWVERSION())`).Scan(&upd, &dbts, &minact); err != nil {
		fmt.Fprintf(&b, "evidence: state query error: %v; ", err)
	} else {
		fmt.Fprintf(&b, "evidence: updateability=%s @@DBTS=%d MIN_ACTIVE_ROWVERSION=%d; ", upd.String, dbts.Int64, minact.Int64)
	}
	listing := func(label, query string, cols int) {
		rows, err := rig.admin.QueryContext(ctx, query)
		if err != nil {
			fmt.Fprintf(&b, "%s: query error: %v; ", label, err)
			return
		}
		defer rows.Close()
		n := 0
		for rows.Next() {
			f := make([]sql.NullString, cols)
			ptrs := make([]any, cols)
			for i := range f {
				ptrs[i] = &f[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				fmt.Fprintf(&b, "%s: scan error: %v; ", label, err)
				return
			}
			vals := make([]string, cols)
			for i := range f {
				vals[i] = f[i].String
			}
			fmt.Fprintf(&b, "%s[%d]: %s; ", label, n, strings.Join(vals, " | "))
			n++
		}
		if err := rows.Err(); err != nil {
			fmt.Fprintf(&b, "%s: rows error: %v; ", label, err)
			return
		}
		if n == 0 {
			fmt.Fprintf(&b, "%s: none; ", label)
		}
	}
	listing("database transactions (id | type | state | begun | session)", `
		SELECT CONVERT(nvarchar(30), dt.transaction_id), CONVERT(nvarchar(10), dt.database_transaction_type), CONVERT(nvarchar(10), dt.database_transaction_state),
		       CONVERT(nvarchar(30), dt.database_transaction_begin_time, 126), ISNULL(CONVERT(nvarchar(10), st.session_id), N'none')
		FROM sys.dm_tran_database_transactions dt
		LEFT JOIN sys.dm_tran_session_transactions st ON st.transaction_id = dt.transaction_id
		WHERE dt.database_id = DB_ID() ORDER BY dt.database_transaction_begin_time`, 5)
	listing("sessions with an open transaction (spid | program | login | open | last statement)", `
		SELECT CONVERT(nvarchar(10), s.session_id), ISNULL(s.program_name, N''), ISNULL(s.login_name, N''), CONVERT(nvarchar(10), s.open_transaction_count),
		       ISNULL(LEFT(REPLACE(REPLACE(x.text, CHAR(13), N' '), CHAR(10), N' '), 120), N'')
		FROM sys.dm_exec_sessions s
		LEFT JOIN sys.dm_exec_connections c ON c.session_id = s.session_id
		OUTER APPLY sys.dm_exec_sql_text(c.most_recent_sql_handle) x
		WHERE s.database_id = DB_ID() AND s.session_id <> @@SPID AND s.open_transaction_count > 0 ORDER BY s.session_id`, 5)
	return strings.TrimSuffix(b.String(), "; ")
}

func TestAnIdleSQLServerFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "rdp4", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		ctx, cancel := context.WithTimeout(context.Background(), 3*mssqlReadDeadlineMS)
		defer cancel()
		// The control for mssqlDBTSMoveEvidence, run BEFORE the database is made read-only: a helper that prints nothing for a real holder and nothing for no holder can never
		// disagree with anything. An emitter is held open, and the evidence must name its session. Rolled back at the end, so nothing is left for the reads below.
		t.Run("the move evidence names an open writer", func(t *testing.T) {
			// emitOpenMS opens its connection through rig.t, which here is the PARENT test: point it at this subtest so a failure to open or tag the connection fails
			// the subtest that is running, and the connection is closed when the subtest ends.
			parentT := rig.t
			rig.t = t
			defer func() { rig.t = parentT }()
			tx, spid, _ := emitOpenMS(t, rig, rig.tenantA, "r1")
			ev := mssqlDBTSMoveEvidence(ctx, rig)
			_ = tx.Rollback()
			t.Logf("%s", ev)
			// The two listings are proved SEPARATELY: the database-transactions one is the only one that can show a transaction with no session, and a wrong WHERE or a join
			// that drops rows would print "none" there while the sessions one still named the writer. Each is matched inside its own part of the string, and not at a fixed
			// index: server-internal sessions with an open transaction are listed too (seen 2026-12-26, program name empty, login sa), and may sort first.
			const sessionsLabel = "sessions with an open transaction"
			dbPart, sessPart, _ := strings.Cut(ev, sessionsLabel)
			if want := fmt.Sprintf(" | %d; ", spid); !strings.Contains(dbPart, want) {
				t.Fatalf("the database-transactions listing does not show the open emitter's transaction (session %d), so a \"none\" from it would prove nothing: %s", spid, ev)
			}
			if want := fmt.Sprintf("]: %d | ", spid); !strings.Contains(sessPart, want) {
				t.Fatalf("the sessions listing does not show the open emitter's session %d, so it could not name a writer: %s", spid, ev)
			}
			// The helper's own error markers, not the bare word: a listed statement may contain @@ERROR or RAISERROR.
			for _, marker := range []string{"query error:", "scan error:", "rows error:"} {
				if strings.Contains(ev, marker) {
					t.Fatalf("the evidence folded a query error (%q) into its string, so it measured nothing: %s", marker, ev)
				}
			}
		})
		// Stop writes to the scratch database after setup so @@DBTS stays fixed while the reads exercise both sides of the same high-water mark. cleat#5019 (2026-12-13/14, both
		// before this ALTER arrived on 2026-12-17) failed with "@@DBTS moved from 2009 to 2010 between the reads". MEASURED 2026-12-26 with a scratch probe that was not kept
		// (SQL Server 2022 container, no test code running, the fixture's database left read-write): in an IDLE private database @@DBTS sometimes rose, by a few, inside the
		// first second after the fixture, with no workflow_changes row carrying the new value, and at those instants sys.dm_tran_database_transactions listed transactions that
		// no session owned. INFERENCE, not shown: a server-internal writer (a rolled-back transaction of a disconnected session would also have no session row). It is not
		// named further, and no count is given because the probe cannot be re-run from the tree. READ_ONLY also makes @@DBTS jump ONCE, at the ALTER, by about 10000: re-derive
		// it from this test's own log (go test -v -run <this test> prints "precondition: round 1: hi (@@DBTS) = ...", e.g. 12000), so a hi that large is expected and is not a
		// defect. The rounds below are the bound on anything that still moves it.
		if _, err := rig.admin.ExecContext(ctx, `ALTER DATABASE CURRENT SET READ_ONLY WITH ROLLBACK IMMEDIATE`); err != nil {
			t.Fatalf("make the idle feed database read-only: %v", err)
		}
		// The ALTER ended every other session of the database, the admin pool's idle ones included: refresh them, as the harness does after its own ALTERs.
		rig.admin.SetMaxIdleConns(0)
		rig.admin.SetMaxIdleConns(2)
		var dbName, upd string
		if err := rig.admin.QueryRowContext(ctx, `SELECT DB_NAME(), CONVERT(nvarchar(20), DATABASEPROPERTYEX(DB_NAME(), 'Updateability'))`).Scan(&dbName, &upd); err != nil {
			t.Fatalf("UNMEASURED: read the database's updateability: %v", err)
		}
		if !strings.HasPrefix(dbName, "cleat_test_4553_feed_rdp4_") || upd != "READ_ONLY" {
			t.Fatalf("PRECONDITION FAILED: %s Updateability = %s, want READ_ONLY on a cleat_test_4553_feed_rdp4_ database", dbName, upd)
		}
		t.Logf("precondition: %s is READ_ONLY", dbName)

		// Each round takes the feed's own latest cursor, reads at it, and reads one above. A round whose @@DBTS moved between those reads is not a measurement and is retried, up to
		// dbtsStableRounds; a round that held still decides the test, and the proof is unchanged: a cursor AT hi is accepted with no rows, hi+1 is expired.
		var moves []string
		confirmed := false
		var latest ChangeFeedCursor
		var hi uint64
		for round := 1; round <= dbtsStableRounds && !confirmed; round++ {
			// On an idle database MIN_ACTIVE_ROWVERSION()-1 is sometimes BELOW @@DBTS by one or two (observed: latest 2008 or 2009 against hi 2010), and only a cursor AT hi
			// distinguishes `>` from `>=`. So take `latest` until the feed's own cursor is exactly at hi, and say UNMEASURED if it never is. Each round re-enters this loop from attempt 0; the 30-attempt cap is per round, and a round does not retry it.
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
			var atLatest pageProbe
			page, err := st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &latest, Limit: 100, afterPage: atLatest.hook()})
			if err != nil {
				t.Fatalf("the feed refused its own latest cursor (at @@DBTS %d) on an idle database: %v", latest.Pos.XID, err)
			}
			hi = atLatest.hi
			// The move check comes BEFORE the no-rows check: with hi moved, a row above latest is legitimate, and only with hi unmoved is a row a finding.
			if latest.Pos.XID != hi {
				moves = append(moves, fmt.Sprintf("round %d: %d -> %d before the cursor at latest was read back", round, latest.Pos.XID, hi))
				t.Logf("round %d of %d: @@DBTS moved from %d to %d between the reads; %s", round, dbtsStableRounds, latest.Pos.XID, hi, mssqlMoveEvidenceNow(rig))
				continue
			}
			if len(page.Rows) != 0 {
				t.Fatalf("an idle feed returned rows: %v", positions(page))
			}
			t.Logf("precondition: round %d: hi (@@DBTS) = %d, latest = %d", round, hi, latest.Pos.XID)
			above := latest
			above.Pos.XID = hi + 1
			var probe2 pageProbe
			_, err = st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &above, Limit: 100, afterPage: probe2.hook()})
			if probe2.calls.Load() == 0 { // the read failed before it reported a high-water mark: a finding about the read, not a moved mark
				t.Fatalf("the read at hi+1 (%d) failed before it reported a high-water mark: %v", hi+1, err)
			}
			if probe2.hi != hi {
				moves = append(moves, fmt.Sprintf("round %d: %d -> %d between the at-latest and hi+1 reads", round, hi, probe2.hi))
				t.Logf("round %d of %d: @@DBTS moved from %d to %d between the reads; %s", round, dbtsStableRounds, hi, probe2.hi, mssqlMoveEvidenceNow(rig))
				continue
			}
			if err != ErrChangeFeedCursorExpired {
				t.Fatalf("a cursor one above @@DBTS (%d): err = %v, want ErrChangeFeedCursorExpired", hi+1, err)
			}
			confirmed = true
		}
		if !confirmed {
			t.Fatalf("UNMEASURED: in %d rounds @@DBTS never held still across the reads, so a cursor above it proves nothing (%s); %s", dbtsStableRounds, strings.Join(moves, "; "), mssqlMoveEvidenceNow(rig))
		}
		huge := latest
		huge.Pos.XID = math.MaxUint64
		if _, err := st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &huge, Limit: 100}); err != ErrChangeFeedCursorExpired {
			t.Fatalf("a cursor above MaxInt64: err = %v, want ErrChangeFeedCursorExpired", err)
		}
	})
}

// mssqlMoveEvidenceNow is mssqlDBTSMoveEvidence on a context of its own, so the evidence is still taken after the test's 30 s budget has run out.
func mssqlMoveEvidenceNow(rig *mssqlFeedRig) string {
	ctx, cancel := context.WithTimeout(context.Background(), mssqlReadDeadlineMS)
	defer cancel()
	return mssqlDBTSMoveEvidence(ctx, rig)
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
