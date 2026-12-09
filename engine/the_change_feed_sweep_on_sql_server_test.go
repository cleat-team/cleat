package engine

// cleat#4553 (SQL Server, sweeper): the sweep's rule, its bound, its atomicity and its tenant scope. See mssql_change_feed_sweep.go for the rule, and the harness file for
// how rows are aged and counted. Every test takes the tenant-A store from newReadFixtureMS, which starts the runs and then enables the feed (enable truncates).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

func daysAgo(d float64) time.Time {
	return time.Now().UTC().Add(-time.Duration(d * 24 * float64(time.Hour)))
}

func countRunMS(t *testing.T, rig *mssqlFeedRig, tenant, runID string) int {
	t.Helper()
	var n int
	if err := rig.observe(tenant).QueryRowContext(context.Background(),
		`SELECT count(*) FROM dbo.workflow_changes WHERE tenant_id = @p1 AND run_id = @p2`, tenant, runID).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", runID, err)
	}
	return n
}

func countHeadMS(t *testing.T, rig *mssqlFeedRig, tenant, runID string) int {
	t.Helper()
	var n int
	if err := rig.observe(tenant).QueryRowContext(context.Background(),
		`SELECT count(*) FROM dbo.workflow_change_heads WHERE tenant_id = @p1 AND run_id = @p2`, tenant, runID).Scan(&n); err != nil {
		t.Fatalf("count the head of %s: %v", runID, err)
	}
	return n
}

func expiredAt(t *testing.T, st *MSSQLStore, epoch string, pos uint64) error {
	t.Helper()
	_, err := readMS(t, st, &ChangeFeedCursor{Epoch: epoch, Pos: ChangeFeedPosition{XID: pos}}, 10)
	return err
}

func TestASQLServerSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw1", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		epoch := latestMS(t, st).Epoch
		// A is inserted first (a LATER time, a LOWER position); B second (an EARLIER time, a HIGHER position).
		posA := insertAgedFeedRowMS(t, rig, rig.tenantA, "ra", 1, time.Now().UTC())
		posB := insertAgedFeedRowMS(t, rig, rig.tenantA, "rb", 1, daysAgo(10))
		if posA >= posB {
			t.Fatalf("PRECONDITION FAILED: posA %d is not below posB %d", posA, posB)
		}
		if err := expiredAt(t, st, epoch, posA); err != nil {
			t.Fatalf("PRECONDITION FAILED: a cursor at posA is not accepted before the sweep: %v", err)
		}
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if !out.Swept || out.P.XID != posB {
			t.Fatalf("P = %+v swept=%v, want P=%d", out.P, out.Swept, posB)
		}
		if n := countRunMS(t, rig, rig.tenantA, "ra"); n != 0 {
			t.Fatalf("row A (newer by time, lower in position) survived the sweep: the delete is by time, not by cursor order")
		}
		if err := expiredAt(t, st, epoch, posA); !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Fatalf("a cursor at posA read after the sweep: err = %v, want ErrChangeFeedCursorExpired", err)
		}
		if err := expiredAt(t, st, epoch, posB); err != nil {
			t.Fatalf("a cursor AT the mark must be accepted (it has consumed that row): %v", err)
		}
	})
}

func TestASQLServerSweepNeverLowersTheLowWaterMark(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw2", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		pos := insertAgedFeedRowMS(t, rig, rig.tenantA, "ra", 1, daysAgo(10))
		seed := pos + 1000
		seedMarkMS(t, rig, rig.tenantA, seed)
		_, before := markMS(t, rig, rig.tenantA)
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if !out.Swept || out.P.XID != pos {
			t.Fatalf("PRECONDITION FAILED: P = %+v, want %d", out.P, pos)
		}
		got, after := markMS(t, rig, rig.tenantA)
		if got != seed || out.LowWater.XID != seed {
			t.Fatalf("mark = %d, LowWater = %d, want the seeded %d (a sweep never lowers it)", got, out.LowWater.XID, seed)
		}
		if !after.Equal(before) {
			t.Fatalf("updated_at moved from %v to %v although the mark did not", before, after)
		}
	})
}

func TestASQLServerSweepNeverPassesARowOfAnOpenTransaction(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw3", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		posE := insertAgedFeedRowMS(t, rig, rig.tenantA, "re", 1, daysAgo(10))
		tx, _, posO := openAgedFeedRowMS(t, rig, rig.tenantA, "ro", daysAgo(10))
		posL := insertAgedFeedRowMS(t, rig, rig.tenantA, "rl", 1, daysAgo(10))
		if !(posE < posO && posO < posL) {
			t.Fatalf("PRECONDITION FAILED: positions E=%d O=%d L=%d are not in order", posE, posO, posL)
		}
		// The sweep returns while O is still open (READPAST), and never passes it.
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if out.Bound > posO {
			t.Fatalf("bound %d is above the open row's position %d", out.Bound, posO)
		}
		if !out.Swept || out.P.XID != posE {
			t.Fatalf("P = %+v, want %d (E, the highest committed row below the open one)", out.P, posE)
		}
		if n := countRunMS(t, rig, rig.tenantA, "re"); n != 0 {
			t.Fatalf("E survived")
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit the open writer: %v", err)
		}
		for _, r := range []string{"ro", "rl"} {
			if n := countRunMS(t, rig, rig.tenantA, r); n != 1 {
				t.Fatalf("row %s: count = %d after the open writer committed, want 1 (the sweep passed it)", r, n)
			}
		}
	})
}

func TestTheSQLServerSweepReadsItsBoundBeforeItsP(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw3b", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		posE := insertAgedFeedRowMS(t, rig, rig.tenantA, "re", 1, daysAgo(10))
		var posW uint64
		h := mssqlChangeFeedSweepHooks{afterBound: func(_ *sql.Tx, bound uint64) error {
			posW = insertAgedFeedRowMS(t, rig, rig.tenantA, "rw", 1, daysAgo(10))
			if posW < bound {
				return fmt.Errorf("PRECONDITION FAILED: the writer's position %d is below the bound %d", posW, bound)
			}
			return nil
		}}
		out, err := sweepMS(t, rig, st, h, mssqlSweepDeadlineMS)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if posW == 0 {
			t.Fatalf("the hook did not run")
		}
		if out.P.XID != posE {
			t.Fatalf("P = %d, want %d: a row committed after the bound was read was passed", out.P.XID, posE)
		}
		if n := countRunMS(t, rig, rig.tenantA, "rw"); n != 1 {
			t.Fatalf("W (committed after the bound) was deleted")
		}
	})
}

func TestASQLServerSweepThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw4", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		insertAgedFeedRowMS(t, rig, rig.tenantA, "ra", 1, daysAgo(10))
		insertAgedFeedRowMS(t, rig, rig.tenantA, "rb", 1, daysAgo(10))
		if n := countTenantMS(t, rig, rig.tenantA, "workflow_changes"); n != 2 {
			t.Fatalf("PRECONDITION FAILED: %d rows, want 2", n)
		}
		boom := errors.New("injected failure between the delete and the mark")
		_, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{beforeMark: func(*sql.Tx) error { return boom }}, mssqlSweepDeadlineMS)
		if !errors.Is(err, boom) {
			t.Fatalf("sweep err = %v, want the injected one", err)
		}
		if n := countTenantMS(t, rig, rig.tenantA, "workflow_changes"); n != 2 {
			t.Fatalf("rows = %d after a failed sweep, want 2: the delete was committed without the mark", n)
		}
		if n := countTenantMS(t, rig, rig.tenantA, "workflow_change_marks"); n != 0 {
			t.Fatalf("a mark exists after a failed sweep")
		}
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil || out.RowsDeleted != 2 {
			t.Fatalf("the next sweep: %+v err %v, want 2 rows deleted", out, err)
		}
	})
}

func TestASQLServerSweepThatFindsNoPositionStillReportsTheStoredMark(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw5", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		insertAgedFeedRowMS(t, rig, rig.tenantA, "ra", 1, time.Now().UTC()) // not old enough
		seedMarkMS(t, rig, rig.tenantA, 12345)
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if !out.Enabled || out.Swept || out.LowWater.XID != 12345 {
			t.Fatalf("out = %+v, want enabled, not swept, LowWater 12345", out)
		}
		// The cutoff is reported in UTC and is about seven days ago (T9).
		if out.Cutoff.Location() != time.UTC {
			t.Fatalf("cutoff location = %v, want UTC", out.Cutoff.Location())
		}
		if d := out.Cutoff.Sub(daysAgo(7)); d > 30*time.Second || d < -30*time.Second {
			t.Fatalf("cutoff %v is %v from now - 7 days", out.Cutoff, d)
		}
	})
}

func TestASQLServerSweepOfADisabledFeedDoesNothing(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw6", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		rig.disable() // truncates; the aged rows go in AFTER, by direct INSERT
		insertAgedFeedRowMS(t, rig, rig.tenantA, "ra", 1, daysAgo(10))
		if n := countTenantMS(t, rig, rig.tenantA, "workflow_changes"); n != 1 {
			t.Fatalf("PRECONDITION FAILED: %d rows", n)
		}
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if out.Enabled || out.RowsDeleted != 0 {
			t.Fatalf("out = %+v, want not enabled and nothing deleted", out)
		}
		if n := countTenantMS(t, rig, rig.tenantA, "workflow_changes"); n != 1 {
			t.Fatalf("a disabled feed was swept: %d rows", n)
		}
	})
}

func TestASQLServerSweepForOneTenantTouchesNoOtherTenantsRowsMarksOrHeads(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw7", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		// B's rows are inserted BEFORE A's, so posB < P_A.
		insertAgedFeedRowMS(t, rig, rig.tenantB, "rb", 1, daysAgo(10))
		posA := insertAgedFeedRowMS(t, rig, rig.tenantA, "ra", 1, daysAgo(10))
		for _, tn := range []string{rig.tenantA, rig.tenantB} {
			ageHeadMS(t, rig, tn, "dead-"+tn[:4], daysAgo(10))
		}
		seedMarkMS(t, rig, rig.tenantB, 7)
		for _, tn := range []string{rig.tenantA, rig.tenantB} {
			if countTenantMS(t, rig, tn, "workflow_changes") != 1 || countHeadMS(t, rig, tn, "dead-"+tn[:4]) != 1 {
				t.Fatalf("PRECONDITION FAILED: tenant %s has no row or head", tn)
			}
		}
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil || out.P.XID != posA || out.HeadsDeleted != 1 {
			t.Fatalf("sweep of A: %+v err %v", out, err)
		}
		if countTenantMS(t, rig, rig.tenantA, "workflow_changes") != 0 || countHeadMS(t, rig, rig.tenantA, "dead-"+rig.tenantA[:4]) != 0 {
			t.Fatalf("A's own aged row or head survived")
		}
		if n := countTenantMS(t, rig, rig.tenantB, "workflow_changes"); n != 1 {
			t.Fatalf("tenant B's rows = %d after A's sweep, want 1", n)
		}
		if n := countHeadMS(t, rig, rig.tenantB, "dead-"+rig.tenantB[:4]); n != 1 {
			t.Fatalf("tenant B's head = %d after A's sweep, want 1", n)
		}
		if m, _ := markMS(t, rig, rig.tenantB); m != 7 {
			t.Fatalf("tenant B's mark = %d, want 7", m)
		}
	})
}

func TestASQLServerSweepDeletesADeadHeadOlderThanTheCutoffAndKeepsTheRest(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw8", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "live-1")
		ageHeadMS(t, rig, rig.tenantA, "live-1", daysAgo(30)) // a LIVE run's head, past the cutoff: kept
		ageHeadMS(t, rig, rig.tenantA, "dead-new", time.Now().UTC())
		ageHeadMS(t, rig, rig.tenantA, "dead-old", daysAgo(30))
		var n int
		if err := rig.observe(rig.tenantA).QueryRowContext(context.Background(), `SELECT count(*) FROM dbo.workflow_instances WHERE tenant_id = @p1 AND id IN (N'dead-new', N'dead-old')`, rig.tenantA).Scan(&n); err != nil || n != 0 {
			t.Fatalf("PRECONDITION FAILED: the dead runs have %d instance rows (err %v)", n, err)
		}
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil || out.HeadsDeleted != 1 {
			t.Fatalf("sweep: %+v err %v, want exactly one head deleted", out, err)
		}
		for run, want := range map[string]int{"live-1": 1, "dead-new": 1, "dead-old": 0} {
			if got := countHeadMS(t, rig, rig.tenantA, run); got != want {
				t.Fatalf("head of %s: count %d, want %d", run, got, want)
			}
		}
	})
}

func TestTheSQLServerSweepComparesTheCutoffAsAnInstantNotAWallClock(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw9b", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		insert := func(run, offset string, at time.Time) {
			if _, err := rig.observe(rig.tenantA).ExecContext(context.Background(),
				`INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, kind, changed_at)
				 VALUES (@p1, @p2, @p3, 1, 1, N'changed', SWITCHOFFSET(@p4, '`+offset+`'))`, rig.tenantA, readDef, run, at); err != nil {
				t.Fatalf("setup: insert %s: %v", run, err)
			}
		}
		cutoff := daysAgo(7)
		// Y first (older instant, written at +08:00: its wall clock reads LATER than the cutoff's UTC wall clock), X second (newer instant, at -08:00: reads EARLIER).
		insert("ry", "+08:00", cutoff.Add(-time.Hour))
		insert("rx", "-08:00", cutoff.Add(time.Hour))
		if _, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS); err != nil {
			t.Fatalf("sweep: %v", err)
		}
		if n := countRunMS(t, rig, rig.tenantA, "ry"); n != 0 {
			t.Fatalf("Y (an hour older than the cutoff, written at +08:00) survived")
		}
		if n := countRunMS(t, rig, rig.tenantA, "rx"); n != 1 {
			t.Fatalf("X (an hour newer than the cutoff, written at -08:00) was deleted")
		}
	})
}

// seedBulkMS inserts n aged feed rows for runs "<prefix>-<k>" of one tenant, and n dead aged heads "<prefix>h-<k>", in one statement each.
func seedBulkMS(t *testing.T, rig *mssqlFeedRig, tenant, prefix string, n int) {
	t.Helper()
	obs := rig.observe(tenant)
	if _, err := obs.ExecContext(context.Background(),
		`INSERT INTO dbo.workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, kind, changed_at)
		 SELECT @p1, @p2, @p3 + N'-' + CONVERT(nvarchar(10), k), 1, 1, N'changed', DATEADD(DAY, -10, SYSDATETIMEOFFSET())
		   FROM (SELECT TOP (@p4) ROW_NUMBER() OVER (ORDER BY (SELECT NULL)) AS k FROM sys.all_objects a CROSS JOIN sys.all_objects b) x`,
		tenant, readDef, prefix, n); err != nil {
		t.Fatalf("setup: bulk rows: %v", err)
	}
	if _, err := obs.ExecContext(context.Background(),
		`INSERT INTO dbo.workflow_change_heads (tenant_id, run_id, change_seq, changed_at)
		 SELECT @p1, @p2 + N'h-' + CONVERT(nvarchar(10), k), 1, DATEADD(DAY, -10, SYSDATETIMEOFFSET())
		   FROM (SELECT TOP (@p3) ROW_NUMBER() OVER (ORDER BY (SELECT NULL)) AS k FROM sys.all_objects a CROSS JOIN sys.all_objects b) x`,
		tenant, prefix, n); err != nil {
		t.Fatalf("setup: bulk heads: %v", err)
	}
}

func lockPromotionsMS(t *testing.T, rig *mssqlFeedRig, table string) int64 {
	t.Helper()
	var n int64
	if err := rig.admin.QueryRowContext(context.Background(),
		`SELECT ISNULL(SUM(index_lock_promotion_count), 0) FROM sys.dm_db_index_operational_stats(DB_ID(), OBJECT_ID(@p1), NULL, NULL)`, "dbo."+table).Scan(&n); err != nil {
		t.Fatalf("read the lock promotion count of %s: %v", table, err)
	}
	return n
}

func TestASQLServerSweepOfMoreRowsThanTheEscalationThresholdTakesNoTableLock(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw12", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "r1")
		const n = 6000
		seedBulkMS(t, rig, rig.tenantA, "bulk", n)
		if c := countTenantMS(t, rig, rig.tenantA, "workflow_changes"); c != n {
			t.Fatalf("PRECONDITION FAILED: %d rows, want %d", c, n)
		}
		before := map[string]int64{}
		for _, tb := range []string{"workflow_changes", "workflow_change_heads"} {
			before[tb] = lockPromotionsMS(t, rig, tb)
		}
		start := time.Now()
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, 2*time.Minute)
		if err != nil {
			t.Fatalf("sweep: %v", err)
		}
		t.Logf("MEASURED: the sweep of %d rows and %d heads took %v (rcsi=%v)", n, n, time.Since(start), rcsi)
		if out.RowsDeleted != n || out.HeadsDeleted != n {
			t.Fatalf("deleted %d rows and %d heads, want %d of each", out.RowsDeleted, out.HeadsDeleted, n)
		}
		for _, tb := range []string{"workflow_changes", "workflow_change_heads"} {
			after := lockPromotionsMS(t, rig, tb)
			t.Logf("MEASURED: index_lock_promotion_count of %s: %d before, %d after (rcsi=%v)", tb, before[tb], after, rcsi)
			if after != before[tb] {
				t.Fatalf("%s: lock promotion count moved from %d to %d: a statement of the sweep escalated to a table lock", tb, before[tb], after)
			}
		}
	})
}

func TestTheSQLServerSweepLoopsOverAChunkAndSumsWhatItDeleted(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "sw12s")
	st := newReadFixtureMS(t, rig, "r1")
	seedBulkMS(t, rig, rig.tenantA, "small", 20)
	out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{chunk: 7}, mssqlSweepDeadlineMS)
	if err != nil || out.RowsDeleted != 20 || out.HeadsDeleted != 20 {
		t.Fatalf("sweep with chunk 7: %+v err %v, want 20 rows and 20 heads", out, err)
	}
	if c := countTenantMS(t, rig, rig.tenantA, "workflow_changes"); c != 0 {
		t.Fatalf("%d rows left", c)
	}
}

// NOTE: this measures go-mssqldb's session reset on return to the pool AS WELL AS the sweep's own deferred SET DEADLOCK_PRIORITY NORMAL. A mutant that removes only the
// explicit reset stays green (measured, cleat#4553): the driver already restores the priority, so the explicit reset is belt-and-braces and is NOT proven by this test.
func TestASQLServerSweepLeavesItsPooledConnectionAtNormalDeadlockPriority(t *testing.T) {
	mssqlFeedRequire(t)
	rig := mssqlFeedProducerRig(t, "sw13")
	st := newReadFixtureMS(t, rig, "r1")
	st.db.SetMaxOpenConns(1)
	t.Cleanup(func() { st.db.SetMaxOpenConns(0) })
	prio := func(q interface {
		QueryRowContext(context.Context, string, ...any) *sql.Row
	}) int {
		var p int
		if err := q.QueryRowContext(context.Background(), `SELECT deadlock_priority FROM sys.dm_exec_sessions WHERE session_id = @@SPID`).Scan(&p); err != nil {
			t.Fatalf("read the deadlock priority: %v", err)
		}
		return p
	}
	insertAgedFeedRowMS(t, rig, rig.tenantA, "ra", 1, daysAgo(10))
	var during int
	h := mssqlChangeFeedSweepHooks{afterSwitch: func(tx *sql.Tx) error {
		return tx.QueryRowContext(context.Background(), `SELECT deadlock_priority FROM sys.dm_exec_sessions WHERE session_id = @@SPID`).Scan(&during)
	}}
	if _, err := sweepMS(t, rig, st, h, mssqlSweepDeadlineMS); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if during != -5 {
		t.Fatalf("priority during the sweep = %d, want -5 (LOW)", during)
	}
	if p := prio(st.db); p != 0 {
		t.Fatalf("priority of the pooled connection after the sweep = %d, want 0 (NORMAL)", p)
	}
	// The error path.
	_, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{afterSwitch: func(*sql.Tx) error { return errors.New("injected") }}, mssqlSweepDeadlineMS)
	if err == nil {
		t.Fatalf("the injected failure was not returned")
	}
	if p := prio(st.db); p != 0 {
		t.Fatalf("priority of the pooled connection after a FAILED sweep = %d, want 0", p)
	}
}

// holdRowXMS opens a transaction on a connection of its own (the app login pinned to the tenant) that takes an exclusive lock on one row of `table` with a real UPDATE (rolled back on release)
// whose SET list (setExpr) must NOT name status or query_state: migration 031's trigger returns early unless UPDATE(status) or UPDATE(query_state), so no feed row is
// emitted and the head's changed_at does not move. It keeps it open until release is called (also in t.Cleanup). It returns the holder's session id.
func holdRowXMS(t *testing.T, rig *mssqlFeedRig, tenant, table, idCol, setExpr, id string) (spid int, release func()) {
	t.Helper()
	ctx := context.Background()
	conn := rig.appConn(tenant)
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin the row holder: %v", err)
	}
	var once bool
	release = func() {
		if !once {
			once = true
			_ = tx.Rollback()
		}
	}
	t.Cleanup(release)
	// A real UPDATE (setExpr) of a column that a narrower index also carries: a lock on the base row alone, or a key-to-itself update, would not stop a reader that probes through
	// that index (measured: it blocked nothing).
	res, err := tx.ExecContext(ctx, `UPDATE dbo.`+table+` SET `+setExpr+` WHERE tenant_id = @p1 AND `+idCol+` = @p2`, tenant, id)
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: the holder could not lock %s of %s: %v", id, table, err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("PRECONDITION FAILED: the holder locked %d rows of %s for %s", n, table, id)
	}
	if err := tx.QueryRowContext(ctx, `SELECT @@SPID`).Scan(&spid); err != nil {
		t.Fatalf("read the holder's @@SPID: %v", err)
	}
	return spid, release
}

// sweepBlockedBy reports whether any request of the database is blocked by `spid` now.
func sweepBlockedBy(t *testing.T, rig *mssqlFeedRig, spid int) bool {
	t.Helper()
	var n int
	if err := rig.admin.QueryRowContext(context.Background(), `SELECT count(*) FROM sys.dm_exec_requests WHERE blocking_session_id = @p1`, spid).Scan(&n); err != nil {
		t.Fatalf("read blocking sessions: %v", err)
	}
	return n > 0
}

// cleat#4742. The heads DELETE's probe of workflow_instances must be a LOCKING read (no READPAST): a live run whose instance row is locked has to be WAITED for, not read
// as absent, or its head is deleted and its change_seq restarts. With READ_COMMITTED_SNAPSHOT off the probe blocks on the holder's X lock; with it on, a versioned read sees
// the committed row. Either way the live run's (aged) head survives, and with RCSI off the sweep is observed WAITING first.
//
// Mutant (working tree only): add WITH (READPAST) to `dbo.workflow_instances i` in the heads DELETE -> with RCSI off the sweep is never blocked, completes. MEASURED: the test fails on its `blocked` check; in that run HeadsDeleted was 0, so the live head's deletion was NOT reproduced by this mutant (INFERRED hazard, plan-dependent).
func TestASQLServerSweepWaitsOnALiveRunRowAndNeverSweepsItsHead(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw14", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "live-1")
		ageHeadMS(t, rig, rig.tenantA, "live-1", daysAgo(30))
		if got := countHeadMS(t, rig, rig.tenantA, "live-1"); got != 1 {
			t.Fatalf("PRECONDITION FAILED: the live run has %d heads", got)
		}
		spid, release := holdRowXMS(t, rig, rig.tenantA, "workflow_instances", "id", "created_at = DATEADD(SECOND, 1, created_at)", "live-1")
		type result struct {
			out ChangeFeedSweep
			err error
		}
		done := make(chan result, 1)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		go func() {
			o, e := st.sweepChangeFeed(ctx, mssqlChangeFeedSweepHooks{})
			done <- result{o, e}
		}()
		var early *result
		blocked := false
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) && !blocked && early == nil {
			select {
			case r := <-done:
				early = &r
			case <-time.After(50 * time.Millisecond):
				blocked = sweepBlockedBy(t, rig, spid)
			}
		}
		if !rcsi && !blocked {
			t.Fatalf("with RCSI off the sweep was not blocked by the holder of the live run's instance row (finished early: %+v). The probe is not a locking read: a live run's head can be deleted", early)
		}
		release()
		var r result
		if early != nil {
			r = *early
		} else {
			select {
			case r = <-done:
			case <-time.After(30 * time.Second):
				t.Fatalf("the sweep did not finish after the holder released")
			}
		}
		if r.err != nil {
			t.Fatalf("sweep: %v", r.err)
		}
		if got := countHeadMS(t, rig, rig.tenantA, "live-1"); got != 1 || r.out.HeadsDeleted != 0 {
			t.Fatalf("the head of the LIVE run: count %d, HeadsDeleted %d; want 1 and 0 (blocked=%v)", got, r.out.HeadsDeleted, blocked)
		}
		t.Logf("MEASURED rcsi=%v: sweep observed blocked by the instance-row holder = %v", rcsi, blocked)
	})
}

// The heads DELETE's OWN READPAST: a dead head that an emitter holds locked is skipped, not waited for. With RCSI off, dropping it blocks the sweep behind the holder
// (the sweep then ends only when the holder does).
//
// Mutant (working tree only): drop `WITH (READPAST)` from `DELETE TOP (@p3) FROM dbo.workflow_change_heads` -> the sweep is blocked on LCK_M_U and the 15 s deadline fails it.
func TestASQLServerSweepSkipsALockedDeadHeadAndDeletesTheRest(t *testing.T) {
	mssqlFeedRequire(t)
	bothRCSIModes(t, "sw3c", func(t *testing.T, rig *mssqlFeedRig, rcsi bool) {
		st := newReadFixtureMS(t, rig, "live-1")
		ageHeadMS(t, rig, rig.tenantA, "dead-locked", daysAgo(30))
		ageHeadMS(t, rig, rig.tenantA, "dead-free", daysAgo(30))
		_, release := holdRowXMS(t, rig, rig.tenantA, "workflow_change_heads", "run_id", "changed_at = changed_at", "dead-locked")
		out, err := sweepMS(t, rig, st, mssqlChangeFeedSweepHooks{}, mssqlSweepDeadlineMS)
		if err != nil || out.HeadsDeleted != 1 {
			t.Fatalf("sweep while a dead head is locked: %+v err %v, want exactly one head (the free one) deleted without waiting", out, err)
		}
		release()
		if got := countHeadMS(t, rig, rig.tenantA, "dead-free"); got != 0 {
			t.Fatalf("the unlocked dead head survived: %d", got)
		}
		if got := countHeadMS(t, rig, rig.tenantA, "dead-locked"); got != 1 {
			t.Fatalf("the locked dead head was deleted or lost: %d", got)
		}
	})
}
