package engine

// cleat#4741. The change feed's sweeper racing its switch: a sweep held open while admin.change_feed_disable or
// _enable runs, the switch held open first, and the switch waiting for a writer while a whole sweep completes.
// Every blocking assertion is by evidence from pg_locks or pg_blocking_pids, with a bounded timeout; nothing
// sleeps to let anything settle.

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestASweepInProgressMakesTheChangeFeedSwitchWaitAndTheSwitchHoldsTheAdvisoryLock is the task's item 1: with a
// sweep held between its DELETE and its mark, the switch's TRUNCATE must wait for the sweep's row locks, and it
// must hold the feed's exclusive advisory lock while it waits (so a real emitting write waits behind it too).
func TestASweepInProgressMakesTheChangeFeedSwitchWaitAndTheSwitchHoldsTheAdvisoryLock(t *testing.T) {
	for _, tc := range []struct {
		fn      string
		enabled bool
	}{
		{"disable", false},
		{"enable", true},
	} {
		tc := tc
		t.Run(tc.fn, func(t *testing.T) {
			testASweepInProgressAgainstTheSwitch(t, tc.fn, tc.enabled)
		})
	}
}

func testASweepInProgressAgainstTheSwitch(t *testing.T, fn string, wantEnabled bool) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_race_switch_"+fn, false)
	epoch0 := enableFeed(t, db, schema)
	bound := feedXmin(t, db)
	// The cursor a consumer holds before the switch commits. It is taken here, before anything is held.
	before := feedLatest(t, store)

	// Two eligible rows, and a dead run's head so the sweep's head delete is not vacuous.
	seedFeedRow(t, db, store.tenantID, "sweep-r1", bound-30, "10 days")
	seedFeedRow(t, db, store.tenantID, "sweep-r2", bound-29, "10 days")
	if _, err := db.Exec(`INSERT INTO workflow_change_heads (tenant_id, run_id, changed_at)
		VALUES ($1, 'sweep-dead-head', now() - interval '10 days')`, store.tenantID); err != nil {
		t.Fatalf("seed a dead run's head: %v", err)
	}
	// No mark: the sweep writes one, and that mark surviving the switch is what mutant M1 exposes.
	if m, ok := markRow(t, db, store.tenantID); ok {
		t.Fatalf("PRECONDITION: a mark %+v exists before the sweep", m)
	}

	// The run the emitting write touches is created BEFORE anything waits, or the fixture itself queues behind
	// the switch.
	runID := newIntentWorkflow(t, ctx, store, "switch-race")

	hs := holdSweepAtBeforeMark(t, store, "the sweep")
	hs.WaitReached(t, "the sweep")

	connS := mustConn(t, db)
	pidS := backendPID(t, connS)
	switchDone := runSwitch(ctx, connS, fn, schema)
	switchReturned := returnedSwitch(switchDone)

	// Evidence A: the switch's TRUNCATE waits for the sweep's row locks on workflow_changes.
	waitForUngrantedRelationLock(t, db, pidS, "workflow_changes", "AccessExclusiveLock",
		"the switch's TRUNCATE behind the sweep", switchReturned)

	// Evidence B: the switch holds the feed's exclusive advisory lock while its TRUNCATE waits.
	waitForAdvisoryLock(t, db, pidS, "ExclusiveLock", true,
		"the switch, while its TRUNCATE waits", switchReturned)

	// Evidence C: a real emitting write waits behind the switch's exclusive advisory lock. This probe's answer
	// either way is a MEASUREMENT -- the sweeper header's "every write that emits a feed row waits behind that
	// TRUNCATE" -- so it is deliberately non-fatal: a writer that does not wait DISPROVES the sentence rather
	// than failing this test, and the PR body carries the result.
	connC := mustConn(t, db)
	pidC := backendPID(t, connC)
	writerDone := make(chan error, 1)
	go func() {
		_, err := connC.ExecContext(ctx,
			`UPDATE workflow_payloads SET query_state = '{"w":"4741"}'::jsonb WHERE id = $1`, runID)
		writerDone <- err
	}()
	if waited, locks := advisoryLockWithin(t, db, pidC, "ShareLock", false, 15*time.Second); waited {
		t.Logf("MEASURED (Evidence C): the emitting write waited on the switch's exclusive advisory lock; the " +
			"writer queues on the advisory lock the switch takes before its TRUNCATE (migration 015), which is " +
			"the effect the sweeper's header claims and not the lock it names")
	} else {
		t.Logf("DISPROVED (Evidence C): the emitting write did NOT wait on the switch's advisory lock within "+
			"15s (its ungranted locks: %s); the header's claim that every emitting write waits would be false", locks)
	}

	// Cancel the writer and drain it BEFORE releasing the sweep: the enable subtest's "the three feed tables are
	// empty" depends on the cancelled write having rolled back before the switch commits (a writer granted the
	// shared lock after an enable would emit into the new epoch).
	cancelBackend(t, db, pidC)
	select {
	case err := <-writerDone:
		t.Logf("the cancelled emitting write returned err %v (SQLSTATE %q; expect 57014)", err, sqlState(err))
	case <-time.After(15 * time.Second):
		t.Fatalf("the cancelled emitting write did not return within 15s of pg_cancel_backend")
	}

	// The switch has not returned and has changed nothing yet.
	select {
	case r := <-switchDone:
		t.Fatalf("the switch returned (epoch %q, err %v) while the sweep was still held", r.epoch, r.err)
	default:
	}
	if got := readSwitch(t, db); !got.enabled || got.epoch != epoch0 {
		t.Fatalf("the switch changed the feed before it returned: enabled=%v epoch=%s (want enabled, epoch %s)",
			got.enabled, got.epoch, epoch0)
	}

	hs.Release()
	out := hs.Wait(t, "the sweep")
	t.Logf("MEASURED: the held sweep returned %+v, err %v", out.res, out.err)
	if out.err != nil {
		t.Fatalf("the held sweep returned err %v", out.err)
	}
	// PRECONDITIONS: a sweep that deleted nothing measured nothing.
	if !out.res.Swept {
		t.Fatalf("PRECONDITION: the held sweep found no P: %+v", out.res)
	}
	if out.res.RowsDeleted != 2 {
		t.Fatalf("PRECONDITION: the sweep deleted %d row(s), want 2: it measured nothing", out.res.RowsDeleted)
	}
	if out.res.HeadsDeleted != 1 {
		t.Fatalf("PRECONDITION: the sweep deleted %d head(s), want 1: it measured nothing", out.res.HeadsDeleted)
	}

	// The switch completes once the sweep is gone.
	var sw switchResult
	select {
	case sw = <-switchDone:
	case <-time.After(30 * time.Second):
		t.Fatalf("the switch did not return within 30s of the sweep's release")
	}
	if sw.err != nil {
		t.Fatalf("admin.change_feed_%s: %v", fn, sw.err)
	}
	stored := readSwitch(t, db)
	if stored.enabled != wantEnabled {
		t.Errorf("enabled = %v after %s, want %v", stored.enabled, fn, wantEnabled)
	}
	if stored.epoch == epoch0 {
		t.Errorf("the epoch did not change across the switch")
	}
	if sw.epoch != stored.epoch {
		t.Errorf("the switch returned epoch %q but the stored epoch is %q", sw.epoch, stored.epoch)
	}

	// End state. The three tables are empty, no mark survived, and nothing survives at or below the position the
	// sweep claimed. The invariant is checked with the sweep's own P as well as with the stored mark, because a
	// surviving row at or below the position the sweep claimed is the only way this item can violate it.
	for _, tbl := range changeFeedTables {
		if n := countRows(t, db, tbl); n != 0 {
			t.Errorf("%s holds %d row(s) after the switch, want 0", tbl, n)
		}
	}
	if m, ok := markRow(t, db, store.tenantID); ok {
		t.Errorf("the stored mark %+v survived the switch, want it truncated with the rest", m)
	}
	assertNoRowAtOrBelowTheMark(t, db, store.tenantID, "after the switch")
	if n := rowsAtOrBelowPosition(t, db, store.tenantID, out.res.P); n != 0 {
		t.Errorf("%d row(s) survive at or below the position the sweep claimed %+v", n, out.res.P)
	}

	// The reads. They differ by subtest because the reader refuses every read while the feed is off, before it
	// judges the cursor (store_change_feed.go's disabled branch precedes the epoch branch).
	if wantEnabled {
		if err := readChangesErr(t, store, ChangeFeedRead{DefName: feedDefName, After: &before, Limit: 10}); !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Errorf("after the enable, a cursor taken before the switch answered %v, want ErrChangeFeedCursorExpired", err)
		}
		fresh := feedLatest(t, store)
		if fresh.Epoch == before.Epoch {
			t.Errorf("the epoch did not change across the switch: still %s", fresh.Epoch)
		}
	} else {
		assertFeedOffEndState(t, store, db, before)
		// The expiry claim the task words for the disable half is measured the way the sibling measures it.
		assertPreSwitchCursorExpiresAfterReEnable(t, store, db, schema, before)
	}
}

// TestASweepStartedWhileTheChangeFeedSwitchIsOpenNeverLeavesARowAtOrBelowTheMark is the task's item 2: the switch
// runs first in an uncommitted transaction, then a sweep starts. The sweep's P query blocks on the switch's
// ACCESS EXCLUSIVE lock; after the switch commits, the test asserts only what holds in both snapshot orders and
// reports which order the run showed.
func TestASweepStartedWhileTheChangeFeedSwitchIsOpenNeverLeavesARowAtOrBelowTheMark(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_switch_first", false)
	enableFeed(t, db, schema)
	bound := feedXmin(t, db)
	before := feedLatest(t, store) // the cursor a consumer holds when the switch starts
	seedFeedRow(t, db, store.tenantID, "sweep-sf1", bound-30, "10 days")
	seedFeedRow(t, db, store.tenantID, "sweep-sf2", bound-29, "10 days")

	connS := mustConn(t, db)
	txS, err := connS.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin the switch transaction: %v", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = txS.Rollback()
		}
	}()
	var epochS string
	if err := txS.QueryRowContext(ctx, `SELECT admin.change_feed_disable($1)::text`, schema).Scan(&epochS); err != nil {
		t.Fatalf("admin.change_feed_disable in an open transaction: %v", err)
	}

	store2, _ := sweepPool(t, db, "cleat4741-item2")
	rs := startSweep(t, store2, "the sweep")
	pidW := pidOfApp(t, db, "cleat4741-item2")

	// Evidence: the sweep's P query waits for a shared relation lock on workflow_changes. AccessShareLock, not
	// RowExclusiveLock: the first statement that touches the table is the SELECT ... LIMIT 1, so a RowExclusiveLock
	// probe could never fire, and a never-firing probe reads as a pass.
	waitForUngrantedRelationLock(t, db, pidW, "workflow_changes", "AccessShareLock",
		"the sweep's P query behind the switch's TRUNCATE", rs.returnedCheck())

	if err := txS.Commit(); err != nil {
		t.Fatalf("commit the switch: %v", err)
	}
	committed = true
	out := rs.Wait(t, "the sweep")
	t.Logf("MEASURED: the sweep started under an open switch returned %+v, err %v", out.res, out.err)
	if out.err != nil {
		t.Fatalf("the sweep returned err %v", out.err)
	}

	// Assert only what both shapes share. Whether the blocked P query's snapshot was taken before or after it
	// queued for the relation lock decides the rest, and this test does not derive which.
	if !out.res.Enabled {
		t.Errorf("Enabled = false in the sweep's result after the switch disabled the feed; the sweep's read of " +
			"change_feed_meta completed before the switch committed, so it began under a switch that had not yet " +
			"disabled the feed")
	}
	if out.res.RowsDeleted != 0 {
		t.Errorf("RowsDeleted = %d, want 0: the switch truncated the rows, so the sweep's DELETE matches nothing "+
			"in either shape", out.res.RowsDeleted)
	}
	if out.res.Swept {
		t.Logf("SHAPE: the P query's snapshot was taken BEFORE it queued for the relation lock -- it saw the "+
			"pre-truncate rows, found P = %+v, and wrote a mark there (its DELETE then matched nothing, because "+
			"the switch's TRUNCATE committed first)", out.res.P)
	} else {
		t.Logf("SHAPE: the P query's snapshot was taken AFTER it queued for the relation lock -- it saw the " +
			"truncated table, found no P, and wrote no mark")
	}

	// End state: the switch committed, so the feed is off with a new epoch and the feed tables are empty. The
	// mark's presence is shape-dependent, so it is reported rather than asserted away.
	stored := readSwitch(t, db)
	if stored.enabled {
		t.Errorf("enabled = true after the disable committed")
	}
	if stored.epoch != epochS {
		t.Errorf("the stored epoch %q is not the one the switch returned %q", stored.epoch, epochS)
	}
	for _, tbl := range []string{"workflow_changes", "workflow_change_heads"} {
		if n := countRows(t, db, tbl); n != 0 {
			t.Errorf("%s holds %d row(s) after the switch, want 0", tbl, n)
		}
	}
	if m, ok := markRow(t, db, store.tenantID); ok {
		t.Logf("REPORT: the sweep wrote the mark %+v after the switch's TRUNCATE committed (the pre-truncate "+
			"shape); a mark written after the truncate is one of the task's named candidate defects", m)
		assertNoRowAtOrBelowTheMark(t, db, store.tenantID, "after the switch")
		if out.res.Swept && !positionsEqual(m, out.res.P) {
			t.Errorf("the stored mark %+v is not the P the sweep reported %+v", m, out.res.P)
		}
		if !out.res.Swept {
			t.Logf("FINDING: a mark %+v exists although the sweep reported Swept=false; reported, not failed, "+
				"under the task's finding protocol", m)
		}
	} else {
		if n := countRows(t, db, "workflow_change_marks"); n != 0 {
			t.Errorf("workflow_change_marks holds %d row(s) although this tenant has no mark", n)
		}
		assertNoRowAtOrBelowTheMark(t, db, store.tenantID, "after the switch")
	}

	// The feed ends off, so both reads are refused as disabled. The expiry measurement is item 1's and is not
	// repeated here. Only the reads are asserted here: a mark written after the switch's TRUNCATE is the
	// shape-dependent (and reported) part above, and a whole-end-state assertion would fail on its presence.
	assertFeedOffRefusesReads(t, store, before)
}

// TestASweepRunsToCompletionWhileTheChangeFeedSwitchWaitsForAWriter is the task's item 3: a writer holds the feed's
// shared advisory lock, the switch waits for it, and a whole sweep runs to completion meanwhile. That is the
// MEASURED answer to "the sweeper takes no advisory lock".
func TestASweepRunsToCompletionWhileTheChangeFeedSwitchWaitsForAWriter(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_switch_waits", false)
	epoch0 := enableFeed(t, db, schema)
	bound := feedXmin(t, db)
	before := feedLatest(t, store)
	seedFeedRow(t, db, store.tenantID, "sweep-w1", bound-30, "10 days")
	seedFeedRow(t, db, store.tenantID, "sweep-w2", bound-29, "10 days")
	if _, err := db.Exec(`INSERT INTO workflow_change_heads (tenant_id, run_id, changed_at)
		VALUES ($1, 'sweep-dead-head', now() - interval '10 days')`, store.tenantID); err != nil {
		t.Fatalf("seed a dead run's head: %v", err)
	}

	// The writer: a tenant role holding the feed's shared advisory lock, as the sibling does.
	connW := mustConn(t, db)
	txW, err := connW.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin the writer transaction: %v", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = txW.Rollback()
		}
	}()
	if _, err := txW.Exec(`SET LOCAL ROLE ` + defaultTenantRole); err != nil {
		t.Fatalf("SET LOCAL ROLE %s: %v", defaultTenantRole, err)
	}
	if _, err := txW.Exec(`SELECT pg_catalog.pg_advisory_xact_lock_shared($1, pg_catalog.hashtext($2))`,
		changeFeedLockNamespace, schema); err != nil {
		t.Fatalf("the writer's shared advisory lock: %v", err)
	}

	connS := mustConn(t, db)
	pidS := backendPID(t, connS)
	switchDone := runSwitch(ctx, connS, "disable", schema)
	waitForAdvisoryLock(t, db, pidS, "ExclusiveLock", false,
		"the switch behind the writer", returnedSwitch(switchDone))

	// A whole sweep, while the switch waits. The sweeper takes no advisory lock, so this must finish; the 15s
	// bound is a liveness bound, not an assertion on elapsed time, and its failure names the lock the sweep holds.
	store3, _ := sweepPool(t, db, "cleat4741-item3")
	rs := startSweep(t, store3, "the sweep")
	started := time.Now()
	out, ok := rs.WaitWithin(t, 15*time.Second, "the sweep")
	if !ok {
		pidSweep := pidOfApp(t, db, "cleat4741-item3")
		t.Fatalf("the sweep did not complete within 15s while the switch waited for a writer: it is waiting on "+
			"%s; the switch's own state: %s",
			ungrantedLockSummary(t, db, pidSweep), ungrantedLockSummary(t, db, pidS))
	}
	t.Logf("MEASURED: the sweep completed (%+v) in %v while the switch waited", out.res, time.Since(started))
	if out.err != nil {
		t.Fatalf("the sweep returned err %v", out.err)
	}
	// PRECONDITIONS: a sweep that measured nothing proves nothing.
	if !out.res.Swept {
		t.Fatalf("PRECONDITION: the sweep found no P: %+v", out.res)
	}
	if out.res.Bound <= bound-29 {
		t.Fatalf("PRECONDITION: the sweep's bound %d does not pass the highest seeded xid %d", out.res.Bound, bound-29)
	}
	if out.res.RowsDeleted != 2 {
		t.Fatalf("PRECONDITION: the sweep deleted %d row(s), want 2", out.res.RowsDeleted)
	}
	if out.res.HeadsDeleted != 1 {
		t.Fatalf("PRECONDITION: the sweep deleted %d head(s), want 1", out.res.HeadsDeleted)
	}
	select {
	case r := <-switchDone:
		t.Fatalf("the switch returned (epoch %q, err %v) while the writer still held its lock", r.epoch, r.err)
	default:
	}

	// Release the writer; the switch proceeds and truncates.
	if err := txW.Commit(); err != nil {
		t.Fatalf("commit the writer: %v", err)
	}
	committed = true
	var sw switchResult
	select {
	case sw = <-switchDone:
	case <-time.After(30 * time.Second):
		t.Fatalf("the switch did not return within 30s of the writer's commit")
	}
	if sw.err != nil {
		t.Fatalf("admin.change_feed_disable: %v", sw.err)
	}
	stored := readSwitch(t, db)
	if stored.enabled {
		t.Errorf("enabled = true after the disable")
	}
	if stored.epoch == epoch0 {
		t.Errorf("the epoch did not change across the switch")
	}
	assertFeedOffEndState(t, store, db, before)
	assertPreSwitchCursorExpiresAfterReEnable(t, store, db, schema, before)
}
