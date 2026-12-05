package engine

// cleat#4741. Two sweeps of one tenant: with different cutoffs committing in either order (the mark's guard), and
// started together over many rounds (the deadlock claim). Every round asserts the invariant "no surviving row at or
// below the stored mark, and nothing above it over-deleted"; the deadlock count is reported, never asserted.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestTwoSweepsOfOneTenantWithDifferentCutoffsCommitInEitherOrderAndTheMarkEndsAtTheLargerPosition is the task's
// item 4: two sweeps with different cutoffs, the larger P committing last and then first. The mirror subtest is the
// only arrangement in this suite where a smaller P reaches the mark's upsert after a larger one committed, so it is
// the one that exercises the "never lower the mark" guard for two sweeps in flight.
func TestTwoSweepsOfOneTenantWithDifferentCutoffsCommitInEitherOrderAndTheMarkEndsAtTheLargerPosition(t *testing.T) {
	t.Run("larger_last", testTwoSweepsLargerLast)
	t.Run("larger_first", testTwoSweepsLargerFirst)
}

type twoSweepRows struct {
	a, b, c ChangeFeedPosition // 10, 9 and 8 days old: eligible at the 7-day cutoff (P_A = c)
	d       ChangeFeedPosition // 2 hours old: eligible only at the 1-hour cutoff (P_B = d, the larger)
}

func seedTwoSweepRows(t *testing.T, db *sql.DB, tenant string, bound uint64) twoSweepRows {
	t.Helper()
	return twoSweepRows{
		a: seedFeedRow(t, db, tenant, "two-a", bound-40, "10 days"),
		b: seedFeedRow(t, db, tenant, "two-b", bound-39, "9 days"),
		c: seedFeedRow(t, db, tenant, "two-c", bound-38, "8 days"),
		d: seedFeedRow(t, db, tenant, "two-d", bound-10, "2 hours"),
	}
}

// larger_last is the ordinary case: the sweep with the larger P commits last.
func testTwoSweepsLargerLast(t *testing.T) {
	timed(t)
	store, db, schema := newFeedStore(t, "cleat_feed_two_sweeps_larger_last", false)
	enableFeed(t, db, schema)
	// Set explicitly: never inherit migration 014's default from another test, and the mirror sets its own.
	setRetention(t, db, schema, "7 days")
	f := seedTwoSweepRows(t, db, store.tenantID, feedXmin(t, db))
	sA, _ := sweepPool(t, db, "cleat4741-a")
	sB, _ := sweepPool(t, db, "cleat4741-b2")

	A := holdSweepAtBeforeMark(t, sA, "sweep A")
	A.WaitReached(t, "sweep A")
	pidA := pidOfApp(t, db, "cleat4741-a") // after the sweep has connected, never before

	// The smaller cutoff makes B's P larger (it reaches the 2-hour-old row).
	setRetention(t, db, schema, "1 hour")

	B := holdSweepAtBeforeMark(t, sB, "sweep B")
	pidB := pidOfApp(t, db, "cleat4741-b2")

	backendBlockedBy(t, db, pidB, pidA, "sweep B on sweep A's row locks", B.returnedCheck("sweep B"))
	logUngrantedLocks(t, db, pidB, "sweep B")
	if B.Reached() {
		t.Fatalf("PRECONDITION: sweep B reached its beforeMark hook, so it did not block on sweep A's row locks; " +
			"the interleaving this subtest is about did not happen")
	}

	A.Release()
	ra := A.Wait(t, "sweep A")
	t.Logf("sweep A: %+v, err %v", ra.res, ra.err)
	if ra.err != nil {
		t.Fatalf("sweep A: %v", ra.err)
	}
	if !ra.res.Swept || !positionsEqual(ra.res.P, f.c) {
		t.Fatalf("PRECONDITION: sweep A = %+v, want Swept with P = %+v (the 7-day cutoff)", ra.res, f.c)
	}
	if ra.res.RowsDeleted != 3 {
		t.Fatalf("PRECONDITION: sweep A deleted %d row(s), want 3", ra.res.RowsDeleted)
	}

	B.WaitReached(t, "sweep B")

	// The deterministic read the task asks for: B is inside its own beforeMark, so its larger P is uncommitted and
	// must not be visible.
	if m := mustMark(t, db, store.tenantID); !positionsEqual(m, ra.res.P) {
		t.Errorf("the stored mark is %+v while sweep B is uncommitted; want sweep A's P %+v", m, ra.res.P)
	}

	B.Release()
	rb := B.Wait(t, "sweep B")
	t.Logf("sweep B: %+v, err %v", rb.res, rb.err)
	if rb.err != nil {
		t.Fatalf("sweep B: %v", rb.err)
	}
	if !rb.res.Swept || !positionsEqual(rb.res.P, f.d) {
		t.Fatalf("PRECONDITION: sweep B = %+v, want Swept with P = %+v (the 1-hour cutoff)", rb.res, f.d)
	}
	if rb.res.RowsDeleted != 1 {
		t.Fatalf("PRECONDITION: sweep B deleted %d row(s), want 1", rb.res.RowsDeleted)
	}
	if !positionsEqual(rb.res.LowWater, f.d) {
		t.Errorf("sweep B's LowWater = %+v, want the larger position %+v", rb.res.LowWater, f.d)
	}
	if final := mustMark(t, db, store.tenantID); !positionsEqual(final, f.d) {
		t.Errorf("the final mark is %+v, want %+v", final, f.d)
	}
	assertNoRowAtOrBelowTheMark(t, db, store.tenantID, "after both sweeps")
	if n := rowsAtOrBelowPosition(t, db, store.tenantID, f.d); n != 0 {
		t.Errorf("%d row(s) survive at or below the larger position %+v", n, f.d)
	}
	if n := countTenantRows(t, db, store.tenantID); n != 0 {
		t.Errorf("%d row(s) survive after both sweeps, want 0: every row was eligible at the 1-hour cutoff", n)
	}
}

// larger_first is the mirror: the larger P commits first, and the smaller one reaches the guard.
func testTwoSweepsLargerFirst(t *testing.T) {
	timed(t)
	store, db, schema := newFeedStore(t, "cleat_feed_two_sweeps_larger_first", false)
	enableFeed(t, db, schema)
	setRetention(t, db, schema, "1 hour")
	f := seedTwoSweepRows(t, db, store.tenantID, feedXmin(t, db))
	sA, _ := sweepPool(t, db, "cleat4741-a")
	sB, _ := sweepPool(t, db, "cleat4741-b2")

	B := holdSweepAtBeforeMark(t, sB, "sweep B")
	B.WaitReached(t, "sweep B")
	pidB := pidOfApp(t, db, "cleat4741-b2")

	setRetention(t, db, schema, "7 days")

	// A's P query runs NOW, while B's DELETE is uncommitted. A plain SELECT takes no row locks, so A reads the
	// pre-delete row versions and finds P_A = two-c; then A's DELETE blocks on B's rows. That is what makes this
	// subtest reach the mark's guard.
	A := holdSweepAtBeforeMark(t, sA, "sweep A")
	pidA := pidOfApp(t, db, "cleat4741-a")

	backendBlockedBy(t, db, pidA, pidB, "sweep A on sweep B's row locks", A.returnedCheck("sweep A"))
	logUngrantedLocks(t, db, pidA, "sweep A")
	if A.Reached() {
		t.Fatalf("PRECONDITION: sweep A reached its beforeMark hook, so it did not block on sweep B's row locks")
	}

	B.Release()
	rb := B.Wait(t, "sweep B")
	t.Logf("sweep B: %+v, err %v", rb.res, rb.err)
	if rb.err != nil {
		t.Fatalf("sweep B: %v", rb.err)
	}
	if !rb.res.Swept || !positionsEqual(rb.res.P, f.d) {
		t.Fatalf("PRECONDITION: sweep B = %+v, want Swept with P = %+v", rb.res, f.d)
	}
	if rb.res.RowsDeleted != 4 {
		t.Fatalf("PRECONDITION: sweep B deleted %d row(s), want 4", rb.res.RowsDeleted)
	}

	A.WaitReached(t, "sweep A")
	if m := mustMark(t, db, store.tenantID); !positionsEqual(m, f.d) {
		t.Errorf("the stored mark while sweep A is uncommitted is %+v, want sweep B's %+v", m, f.d)
	}

	A.Release()
	ra := A.Wait(t, "sweep A")
	t.Logf("sweep A: %+v, err %v", ra.res, ra.err)
	if ra.err != nil {
		t.Fatalf("sweep A: %v", ra.err)
	}
	if !ra.res.Swept || !positionsEqual(ra.res.P, f.c) {
		t.Fatalf("PRECONDITION: sweep A = %+v, want Swept with P = %+v", ra.res, f.c)
	}
	if ra.res.RowsDeleted != 0 {
		t.Fatalf("PRECONDITION: sweep A deleted %d row(s), want 0: B had already deleted them", ra.res.RowsDeleted)
	}

	// The guard: A's upsert of the SMALLER P_A must be refused, and the mark must stay at B's P_B.
	if final := mustMark(t, db, store.tenantID); !positionsEqual(final, f.d) {
		t.Errorf("the final mark is %+v, want %+v: a smaller P lowered it", final, f.d)
	}
	if !positionsEqual(ra.res.LowWater, f.d) {
		t.Errorf("sweep A's LowWater = %+v, want the stored mark %+v", ra.res.LowWater, f.d)
	}
	assertNoRowAtOrBelowTheMark(t, db, store.tenantID, "after both sweeps")
	if n := countTenantRows(t, db, store.tenantID); n != 0 {
		t.Errorf("%d row(s) survive after both sweeps, want 0", n)
	}
}

// sweepRaceRounds is the task's 100. A deadlock is rare per round, and 100 is enough to see one if it is common;
// 30 only if the time budget is cut, and then the PR says so. The rounds stop early at 110s, and the log block
// prints the number that actually ran, never 100 when 100 did not.
const sweepRaceRounds = 100

// TestTwoSweepsOfOneTenantAtOnceNeverLeaveARowAtOrBelowTheMark is the task's item 5: two sweeps of one tenant
// started together, many rounds. The test FAILS only on a violated precondition, a violated invariant, or an
// unclassified error -- never on the deadlock count. Zero deadlocks in N rounds does not prove absence.
func TestTwoSweepsOfOneTenantAtOnceNeverLeaveARowAtOrBelowTheMark(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_two_sweeps_at_once", false)
	enableFeed(t, db, schema)
	// Pinned explicitly: seedRaceRows' ten recent rows are exactly one hour old and the sweep's changed_at <
	// now() - retention is strict, so an inherited 1-hour retention would sit on the boundary.
	setRetention(t, db, schema, "1 day")

	var pgVersion string
	if err := db.QueryRow(`SELECT version()`).Scan(&pgVersion); err != nil {
		t.Fatalf("SELECT version(): %v", err)
	}
	// Never a literal: this block is copied into the PR body.
	t.Logf("PostgreSQL: %s; Go: %s", pgVersion, runtime.Version())

	sA, poolA := sweepPool(t, db, "cleat4741-round-a")
	sB, poolB := sweepPool(t, db, "cleat4741-round-b")
	// Warm both pools before the rounds: a lazily-opened pool would pay its connect inside round 1 and could
	// serialise the two sweeps, which is exactly the race the rounds must not lose.
	warmPool(t, poolA)
	warmPool(t, poolB)
	// Both backends exist now; resolving them here also proves the names the rounds use for lock dumps are real.
	_ = pidOfApp(t, db, "cleat4741-round-a")
	_ = pidOfApp(t, db, "cleat4741-round-b")

	// The control, once, before the rounds -- the known-positive for the invariant query. A query that has only
	// ever returned 0 is not a check.
	truncateFeed(t, db)
	control := seedFeedRow(t, db, store.tenantID, "control-row", feedXmin(t, db)-30, "10 days")
	if _, err := db.Exec(`INSERT INTO workflow_change_marks (tenant_id, low_water_xid, low_water_seq)
		VALUES ($1, $2::text::xid8, 0)`,
		store.tenantID, strconv.FormatUint(control.XID+10, 10)); err != nil {
		t.Fatalf("seed the control mark: %v", err)
	}
	if n := rowsAtOrBelowTheMark(t, db, store.tenantID); n != 1 {
		t.Fatalf("CONTROL: the invariant query sees %d row(s) below a mark set above one row, want 1: the query "+
			"cannot detect the violation it exists for", n)
	}
	t.Logf("CONTROL: the invariant query sees a row below the mark (1)")
	truncateFeed(t, db)

	stores := [2]*PostgresStore{sA, sB}
	names := [2]string{"cleat4741-round-a", "cleat4741-round-b"}
	const rowsPerRound = 200
	var deadlocks, serializations, overlaps, bothFoundP, roundsRun int
	stoppedEarly := false
	t0 := time.Now()

	for r := 1; r <= sweepRaceRounds; r++ {
		round := r
		roundDone := func() {
			rctx, rcancel := context.WithTimeout(ctx, 60*time.Second)
			defer rcancel()
			truncateFeed(t, db)
			bound := feedXmin(t, db)
			if bound < uint64(rowsPerRound)+11 {
				t.Fatalf("round %d: PRECONDITION: the visibility bound is %d, too low to seed %d rows strictly "+
					"below it (need at least %d)", round, bound, rowsPerRound, uint64(rowsPerRound)+11)
			}
			// The xids run from start+1 to start+rowsPerRound, all strictly below the bound; the last ten are
			// recent, so ten rows survive above P and the invariant has something to say.
			seedRaceRows(t, db, store.tenantID, fmt.Sprintf("r%d", round),
				bound-uint64(rowsPerRound)-10, rowsPerRound)

			p := startMarkPoller(db, store.tenantID)
			// A Fatalf anywhere below runs this defer, so the poller never outlives its round.
			defer p.stopAndJoin()

			type sweepCall struct {
				res        ChangeFeedSweep
				err        error
				start, end time.Time
			}
			var calls [2]sweepCall
			launch := make(chan struct{})
			var wg sync.WaitGroup
			for i := 0; i < 2; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-launch // one close releases both, so the race is between the sweeps and not the scheduler
					started := time.Now()
					res, err := stores[i].SweepChangeFeed(rctx)
					calls[i] = sweepCall{res: res, err: err, start: started, end: time.Now()}
				}(i)
			}
			close(launch)
			wg.Wait()

			perr, dropped, wentDown, last, prev := p.finish()
			if perr != nil {
				t.Fatalf("round %d: the mark poller failed: %v", round, perr)
			}
			if wentDown {
				t.Fatalf("round %d: the mark moved down between two reads: %+v then %+v", round, prev, last)
			}
			if dropped != 0 {
				t.Fatalf("round %d: %d mark sample(s) were dropped: the monotonicity check has a gap", round, dropped)
			}

			// Classify every error. A deadlock or a serialization failure is a finding to count; a timeout or
			// anything else is not one of the two things under study.
			//
			// foundP counts a sweep that FOUND a position whether or not it committed: a deadlock loser returns
			// its P beside the error, and a round where both sweeps deadlock measured two deadlocks, not nothing.
			// committedP is the larger P among the sweeps that committed, which is what the mark must be.
			foundP := 0
			var committedP ChangeFeedPosition
			haveCommittedP := false
			for i, c := range calls {
				if c.res.P.XID != 0 {
					foundP++
				}
				if c.err != nil {
					switch sqlState(c.err) {
					case "40P01":
						deadlocks++
					case "40001":
						serializations++
					default:
						if errors.Is(c.err, context.DeadlineExceeded) {
							t.Fatalf("round %d: sweep %s did not finish within its 60s round context: %v; its "+
								"ungranted locks: %s", round, names[i], c.err,
								ungrantedLockSummary(t, db, pidOfApp(t, db, names[i])))
						}
						t.Fatalf("round %d: sweep %s returned an unclassified error: %v (SQLSTATE %q)",
							round, names[i], c.err, sqlState(c.err))
					}
					continue
				}
				if c.res.Swept && c.res.P.XID != 0 {
					if !haveCommittedP || positionAfter(c.res.P, committedP) {
						committedP, haveCommittedP = c.res.P, true
					}
				}
			}

			// Preconditions. A round where neither sweep found a P measured nothing (an empty fixture, or the
			// feed switched off).
			if foundP == 0 {
				t.Fatalf("round %d: neither sweep found a P (bound %d, retention 1 day, %d rows seeded): the "+
					"round measured nothing", round, bound, rowsPerRound)
			}
			if foundP == 2 {
				bothFoundP++
			}

			// The invariants. "Exactly ten survive" is the over-deletion check, and it is only meaningful when a
			// sweep committed: a round whose every sweep rolled back deleted nothing. That case is a finding to
			// report (a deadlock the loop survives), never a red test.
			if haveCommittedP {
				if n := countTenantRows(t, db, store.tenantID); n != 10 {
					t.Fatalf("round %d: %d row(s) survive, want 10 (the recent ones): the sweep over-deleted", round, n)
				}
			} else if n := countTenantRows(t, db, store.tenantID); n != rowsPerRound {
				t.Fatalf("round %d: %d row(s) survive, want %d: every sweep that found a P rolled back, so the "+
					"round should have deleted nothing", round, n, rowsPerRound)
			} else {
				t.Logf("round %d: every sweep that found a P rolled back (classified above); no mark was written "+
					"and nothing was deleted this round", round)
			}
			if n := rowsAtOrBelowTheMark(t, db, store.tenantID); n != 0 {
				t.Fatalf("round %d: %d row(s) survive at or below the stored mark", round, n)
			}
			if haveCommittedP {
				if final := mustMark(t, db, store.tenantID); !positionsEqual(final, committedP) {
					t.Fatalf("round %d: the stored mark is %+v, want the larger committed P %+v", round, final, committedP)
				}
			}

			// The denominator: two intervals that overlap on the wall clock.
			if calls[0].start.Before(calls[1].end) && calls[1].start.Before(calls[0].end) {
				overlaps++
			}
		}
		roundDone()

		roundsRun = r
		if time.Since(t0) > 110*time.Second {
			stoppedEarly = true
			break
		}
	}

	if roundsRun == 0 {
		t.Fatalf("no round ran")
	}
	if stoppedEarly {
		t.Logf("the round loop stopped early at its 110s guard after %d of %d rounds", roundsRun, sweepRaceRounds)
	}
	// A run whose denominator is zero is a green that measured nothing.
	if overlaps == 0 {
		t.Fatalf("no round had both sweeps in flight at once (0 of %d): the rounds measured no race, and the "+
			"deadlock count is not a measurement of concurrent sweeps", roundsRun)
	}
	if bothFoundP == 0 {
		t.Fatalf("no round had BOTH sweeps return Swept with a non-zero P (0 of %d): the deadlock count measures "+
			"one sweep against a feed the other had already emptied, not two DELETEs in flight", roundsRun)
	}

	t.Logf(`MEASURED: %d of %d rounds, PostgreSQL %s, Go %s, one machine, one scratch database.
  deadlocks (40P01): %d    serialization failures (40001): %d
    (any other error fails its round, and a timeout fails its round too, so reaching this block means there
     were none -- this is not a count of zero, it is the absence of a Fatalf)
  rounds with both sweeps in flight at once: %d of %d
  rounds where BOTH sweeps ran a DELETE (found a P): %d of %d
  wall time: %s (the round loop is guarded at 110s; the package timeout is the caller's)`,
		roundsRun, sweepRaceRounds, pgVersion, runtime.Version(), deadlocks, serializations,
		overlaps, roundsRun, bothFoundP, roundsRun, time.Since(t0).Round(time.Millisecond))
}

// markPoller samples the tenant's stored mark while two sweeps run. A poll samples; it cannot prove the mark never
// dipped BETWEEN two samples -- it shows only that no two consecutive reads went down. The PR body carries that
// caveat beside the result.
type markPoller struct {
	observed chan ChangeFeedPosition
	stop     chan struct{}
	done     chan struct{}
	errs     chan error
	dropped  atomic.Int64
	once     sync.Once
}

func startMarkPoller(db *sql.DB, tenant string) *markPoller {
	p := &markPoller{
		observed: make(chan ChangeFeedPosition, 4096),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		errs:     make(chan error, 1),
	}
	go func() {
		defer close(p.done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-tick.C:
			}
			pos, ok, err := markPosition(db, tenant)
			if err != nil {
				select {
				case p.errs <- err:
				default:
				}
				return
			}
			if !ok {
				continue // absent (after the truncate) is not a position
			}
			select {
			case p.observed <- pos:
			default:
				p.dropped.Add(1)
			}
		}
	}()
	return p
}

// stopAndJoin stops the poller and waits (bounded) for it. It is idempotent and never fails, so it is safe in a
// defer on a Fatalf path.
func (p *markPoller) stopAndJoin() {
	p.once.Do(func() {
		close(p.stop)
		select {
		case <-p.done:
		case <-time.After(15 * time.Second):
		}
	})
}

// finish stops and joins the poller, drains the samples and checks them for any step down. Never call it twice.
func (p *markPoller) finish() (err error, dropped int64, wentDown bool, last, prev ChangeFeedPosition) {
	p.stopAndJoin()
	close(p.observed)
	haveLast := false
	var lastPos ChangeFeedPosition
	for pos := range p.observed {
		if haveLast && positionAfter(lastPos, pos) {
			return nil, p.dropped.Load(), true, pos, lastPos
		}
		lastPos = pos
		haveLast = true
	}
	select {
	case err = <-p.errs:
	default:
	}
	return err, p.dropped.Load(), false, lastPos, ChangeFeedPosition{}
}

// countTenantRows counts one tenant's surviving feed rows.
func countTenantRows(t *testing.T, db *sql.DB, tenant string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_changes WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
		t.Fatalf("counting the tenant's feed rows: %v", err)
	}
	return n
}
