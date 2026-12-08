package engine

// cleat#4553 (MySQL, sweeper): the sweeper's tests. Every test builds a private database (mysqlChangeFeedDB, the one skip site) and enables the feed FIRST, then
// seeds (see the harness header). Statuses of what each asserts are in the PR body; a mutant for each is named there.

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

const otherTenant = "11111111-1111-1111-1111-111111111111"

func ownTenant(h *feedHarness) string { return h.store.tenantID }

func cursorAt(h *feedHarness, pos uint64) ChangeFeedCursor {
	return ChangeFeedCursor{Epoch: latestMy(h.t, h.store).Epoch, Pos: ChangeFeedPosition{XID: pos}}
}

// TestAMySQLSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired is the interleaving known-positive: A has a LATER time and a LOWER
// position, B an EARLIER time and a HIGHER position.
func TestAMySQLSweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired(t *testing.T) {
	h := newSweepFixture(t)
	tn := ownTenant(h)
	h.seedMyFeedRow(tn, "a", 1, "1 DAY")
	h.seedMyFeedRow(tn, "b", 2, "10 DAY")

	// Precondition: before the sweep, a cursor at A reads B.
	if got := rowPositions(mustRead(t, h.store, cursorAt(h, 1), 10)); len(got) != 1 || got[0] != 2 {
		t.Fatalf("setup: a read from A returned %v, want [2]", got)
	}
	out := sweepMy(t, h.store)
	if !out.Swept || out.P.XID != 2 || out.LowWater.XID != 2 || out.RowsDeleted != 2 {
		t.Fatalf("sweep = %+v, want Swept, P=2, LowWater=2, RowsDeleted=2 (A is newer by time and must go too)", out)
	}
	if n := h.count(); n != 0 {
		t.Fatalf("%d feed rows remain; want 0", n)
	}
	if m, ok := h.storedMark(tn); !ok || m != 2 {
		t.Fatalf("stored mark = %d (present %v), want 2", m, ok)
	}
	if _, err := readMy(t, h.store, ptr(cursorAt(h, 1)), 10); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Fatalf("a cursor at A after the sweep: err = %v, want ErrChangeFeedCursorExpired", err)
	}
	if _, err := readMy(t, h.store, ptr(cursorAt(h, 2)), 10); err != nil {
		t.Fatalf("a cursor at the mark must still read: %v", err)
	}
}

func ptr[T any](v T) *T { return &v }

func TestAMySQLSweepNeverLowersTheLowWaterMark(t *testing.T) {
	h := newSweepFixture(t)
	tn := ownTenant(h)
	h.markMy(tn, 100)
	for i := int64(1); i <= 3; i++ {
		h.seedMyFeedRow(tn, "r"+string(rune('0'+i)), i, "10 DAY")
	}
	out := sweepMy(t, h.store)
	if !out.Swept || out.LowWater.XID != 100 {
		t.Fatalf("sweep = %+v, want Swept with LowWater 100", out)
	}
	if m, _ := h.storedMark(tn); m != 100 {
		t.Fatalf("stored mark = %d, want 100: the sweep lowered it", m)
	}
}

// openWriterAtNext opens a transaction that bumps the counter and inserts an aged row at the next position, as an emitting writer does, and holds it open.
func openWriterAtNext(t *testing.T, h *feedHarness, runID string) (tx *sql.Tx, pos int64) {
	t.Helper()
	ctx := context.Background()
	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if _, err := tx.ExecContext(ctx, `UPDATE change_feed_counter SET pos = pos + 1 WHERE id = 1`); err != nil {
		t.Fatalf("setup: bump the counter: %v", err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT pos FROM change_feed_counter WHERE id = 1`).Scan(&pos); err != nil {
		t.Fatalf("setup: read the counter: %v", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, changed_at, state, pos)
		 VALUES (?, ?, ?, 1, 0, 'running', 'changed', NOW(6) - INTERVAL 10 DAY, JSON_OBJECT('n', 1), ?)`, ownTenant(h), readDef, runID, pos); err != nil {
		t.Fatalf("setup: insert the open writer's row: %v", err)
	}
	return tx, pos
}

// sweepInGoroutine runs the sweep with a 30s context and reports its result.
func sweepInGoroutine(h *feedHarness) <-chan struct {
	out ChangeFeedSweep
	err error
} {
	ch := make(chan struct {
		out ChangeFeedSweep
		err error
	}, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		out, err := h.store.SweepChangeFeed(ctx)
		ch <- struct {
			out ChangeFeedSweep
			err error
		}{out, err}
	}()
	return ch
}

// TestAMySQLSweepNeverPassesARowOfAnOpenTransaction is the invariant. What holds the line on MySQL: the counter's exclusive lock (the writer's position commits
// in position order) plus READ COMMITTED (MAX(pos) sees only committed rows). T is committed once the sweep is seen waiting on T's row (or after it
// returns), and the assertions are made against T's COMMITTED row: an uncommitted row is invisible to another connection.
func TestAMySQLSweepNeverPassesARowOfAnOpenTransaction(t *testing.T) {
	h := newSweepFixture(t)
	tn := ownTenant(h)
	h.seedMyFeedRow(tn, "c", 1, "10 DAY")
	c := int64(1)
	tx, pos := openWriterAtNext(t, h, "t")
	if pos != c+1 {
		t.Fatalf("setup: T's position = %d, want %d", pos, c+1)
	}
	res := sweepInGoroutine(h)
	var r struct {
		out ChangeFeedSweep
		err error
	}
	tid := innodbTrxIDOn(context.Background(), t, tx, "workflow_changes")
	received := false
	waitDone := make(chan struct{})
	go func() {
		defer close(waitDone)
		waitForMySQLLockWaitOn(context.Background(), h.db, tid, 10*time.Second)
	}()
	// Commit T as soon as the sweep is seen waiting on T's row, or the sweep returns first; either way T commits AFTER the sweep has had its chance to pass it.
	select {
	case r = <-res:
		received = true
	case <-waitDone:
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit T: %v", err)
	}
	if !received {
		r = <-res
	}
	if r.err != nil {
		t.Fatalf("sweep: %v", r.err)
	}
	if m, ok := h.storedMark(tn); !ok || m != c {
		t.Fatalf("stored mark = %d (present %v), want %d: the sweep passed an open transaction's row", m, ok, c)
	}
	if n := h.countWhere("workflow_changes", "pos = ?", c); n != 0 {
		t.Fatalf("C (pos %d) survived the sweep", c)
	}
	if n := h.countWhere("workflow_changes", "pos = ?", c+1); n != 1 {
		t.Fatalf("T's committed row (pos %d) was deleted: count = %d", c+1, n)
	}
	got := rowPositions(mustRead(t, h.store, cursorAt(h, uint64(c)), 10))
	if len(got) != 1 || got[0] != uint64(c+1) {
		t.Fatalf("a read from the mark returned %v, want [%d]", got, c+1)
	}
}

// TestAMySQLSweepWaitsForAnOpenTransactionsRowAtTheNextPositionAndFinishesWhenItCommits characterises a FINDING. The plan expected the READ COMMITTED range
// delete on PRIMARY KEY (pos) to return at once while T's row at the next position was open, and the first run of that test (MEASURED, MySQL 8.4) showed it did
// NOT return within 10s: the sweep waits on T's row (InnoDB's end-of-range handling reads the first row past the range under a lock; the mechanism is INFERRED, the
// wait is MEASURED here). It is not a correctness problem: the sweep never passes T's row (the test above), and the wait ends when T commits, so it lasts as long
// as one emitting writer's transaction. The test asserts the wait through performance_schema, not the clock, and that the sweep finishes once T commits.
func TestAMySQLSweepWaitsForAnOpenTransactionsRowAtTheNextPositionAndFinishesWhenItCommits(t *testing.T) {
	h := newSweepFixture(t)
	h.seedMyFeedRow(ownTenant(h), "c", 1, "10 DAY")
	tx, _ := openWriterAtNext(t, h, "t")
	tid := innodbTrxIDOn(context.Background(), t, tx, "workflow_changes")
	res := sweepInGoroutine(h)
	if _, ok := waitForMySQLLockWaitOn(context.Background(), h.db, tid, 10*time.Second); !ok {
		t.Fatalf("no transaction waited on T (InnoDB id %d) within 10s: the sweep did not wait on T's row, which differs from the measurement this test records", tid)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit T: %v", err)
	}
	select {
	case r := <-res:
		if r.err != nil || !r.out.Swept || r.out.P.XID != 1 {
			t.Fatalf("sweep = %+v, err %v; want Swept at P=1", r.out, r.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("the sweep did not finish within 15s of T committing")
	}
}

func TestAMySQLSweepThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone(t *testing.T) {
	h := newSweepFixture(t)
	tn := ownTenant(h)
	h.seedMyFeedRow(tn, "a", 1, "10 DAY")
	h.seedMyFeedRow(tn, "b", 2, "10 DAY")
	boom := errors.New("injected failure between the delete and the mark")
	var calls atomic.Int32
	_, err := h.store.sweepChangeFeed(context.Background(), mysqlChangeFeedSweepHooks{beforeMark: func(tx *sql.Tx) error {
		if calls.Add(1) > 1 {
			t.Errorf("the hook ran twice: the sweep was retried")
		}
		return boom
	}})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the injected error", err)
	}
	if n := h.count(); n != 2 {
		t.Fatalf("%d rows remain, want 2: the delete was not rolled back", n)
	}
	if _, ok := h.storedMark(tn); ok {
		t.Fatalf("a mark row exists after a failed sweep")
	}
}

func TestAMySQLSweepThatFindsNoPositionStillReportsTheStoredMark(t *testing.T) {
	h := newSweepFixture(t)
	tn := ownTenant(h)
	h.markMy(tn, 42)
	h.seedMyFeedRow(tn, "fresh", 50, "1 DAY")
	out := sweepMy(t, h.store)
	if out.Swept || out.LowWater.XID != 42 || !out.Enabled {
		t.Fatalf("sweep = %+v, want Enabled, not Swept, LowWater 42", out)
	}
}

func TestAMySQLSweepOfADisabledFeedDoesNothing(t *testing.T) {
	h := newSweepFixture(t)
	h.disable()
	out := sweepMy(t, h.store)
	if out.Enabled || out.Swept || out.RowsDeleted != 0 {
		t.Fatalf("sweep of a disabled feed = %+v", out)
	}
}

// TestAMySQLSweepInProgressDoesNotBlockAnEmittingWriter: the sweep is held after its DELETE and a real emitting write commits meanwhile.
func TestAMySQLSweepInProgressDoesNotBlockAnEmittingWriter(t *testing.T) {
	h := newSweepFixture(t, "run1")
	tn := ownTenant(h)
	h.seedMyFeedRow(tn, "old", 1, "10 DAY")
	held, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	done := make(chan error, 1)
	go func() {
		_, err := h.store.sweepChangeFeed(context.Background(), mysqlChangeFeedSweepHooks{beforeMark: func(tx *sql.Tx) error {
			if calls.Add(1) > 1 {
				t.Errorf("hook ran twice: the sweep was retried (1213/1205) while held")
				return errors.New("hook ran twice")
			}
			close(held)
			select {
			case <-release:
				return nil
			case <-time.After(30 * time.Second):
				return errors.New("never released")
			}
		}})
		done <- err
	}()
	select {
	case <-held:
	case <-time.After(10 * time.Second):
		t.Fatalf("the sweep never reached beforeMark")
	}
	released := false
	rel := func() {
		if !released {
			released = true
			close(release)
		}
	}
	defer rel()
	wrote := make(chan struct{})
	// The writer reports its error over a channel: Fatalf must run on the test goroutine.
	wroteErr := make(chan error, 1)
	go func() {
		defer close(wrote)
		_, err := h.db.ExecContext(context.Background(), `UPDATE workflow_instances SET query_state = JSON_OBJECT('n', ?) WHERE id = ?`, readNonce.Add(1), "run1")
		wroteErr <- err
	}()
	select {
	case <-wrote:
		if err := <-wroteErr; err != nil {
			t.Fatalf("the emitting write failed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("an emitting write did not commit within 10s while a sweep was held after its DELETE: the sweep blocks writers")
	}
	rel()
	if err := <-done; err != nil {
		t.Fatalf("sweep: %v", err)
	}
}

// TestAMySQLSweepInProgressMakesTheSwitchWait: held at afterSwitch, the sweep's ONLY lock is S on the switch row, so a disable that waits is waiting for it.
func TestAMySQLSweepInProgressMakesTheSwitchWait(t *testing.T) {
	h := newSweepFixture(t)
	h.seedMyFeedRow(ownTenant(h), "old", 1, "10 DAY")
	reached, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	done := make(chan error, 1)
	go func() {
		_, err := h.store.sweepChangeFeed(context.Background(), mysqlChangeFeedSweepHooks{afterSwitch: func(tx *sql.Tx) error {
			if calls.Add(1) > 1 {
				t.Errorf("hook ran twice: the sweep was retried while held")
				return errors.New("hook ran twice")
			}
			close(reached)
			select {
			case <-release:
				return nil
			case <-time.After(30 * time.Second):
				return errors.New("never released")
			}
		}})
		done <- err
	}()
	select {
	case <-reached:
	case err := <-done:
		t.Fatalf("the sweep ended before holding: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatalf("the sweep never reached afterSwitch")
	}
	released := false
	rel := func() {
		if !released {
			released = true
			close(release)
		}
	}
	defer rel()
	disabled := make(chan error, 1)
	go func() {
		var e string
		disabled <- h.db.QueryRow("CALL change_feed_disable()").Scan(&e)
	}()
	// Observed from a second connection, with no need for the sweep's own transaction id: some transaction is WAITING for a lock on change_feed_switch.
	// With the sweep's FOR SHARE dropped it holds no lock, the disable does not wait, and this is the assertion that goes red.
	waited := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		var n int
		if err := h.db.QueryRow(`SELECT COUNT(*) FROM performance_schema.data_lock_waits w
		   JOIN performance_schema.data_locks l ON l.ENGINE_LOCK_ID = w.REQUESTING_ENGINE_LOCK_ID
		  WHERE l.OBJECT_NAME = 'change_feed_switch'`).Scan(&n); err == nil && n > 0 {
			waited = true
			break
		}
	}
	if !waited {
		t.Errorf("a change_feed_disable did not wait on change_feed_switch while a sweep was in progress")
	}
	rel()
	if err := <-done; err != nil {
		t.Fatalf("sweep: %v", err)
	}
	select {
	case err := <-disabled:
		if err != nil {
			t.Fatalf("disable: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the disable did not finish after the sweep committed")
	}
	if h.enabled() || h.count() != 0 {
		t.Fatalf("after the disable: enabled=%v rows=%d", h.enabled(), h.count())
	}
}

func TestAMySQLSweepForOneTenantTouchesNoOtherTenantsRowsMarksOrHeads(t *testing.T) {
	h := newSweepFixture(t)
	own := ownTenant(h)
	// MySQL is single-tenant per database (tiers.yaml multi-tenancy-mysql; docs/explanation/security-model.md), and the tenant_id column exists (018).
	h.seedMyFeedRow(otherTenant, "o1", 1, "10 DAY")
	h.seedMyFeedRow(own, "m1", 2, "10 DAY")
	h.seedMyFeedRow(otherTenant, "o2", 3, "10 DAY")
	h.seedMyFeedRow(otherTenant, "o3", 4, "1 DAY")
	h.seedMyFeedRow(own, "m2", 5, "10 DAY")
	h.markMy(otherTenant, 2)
	h.headMy(otherTenant, "ghost", "30 DAY")
	out := sweepMy(t, h.store)
	if !out.Swept || out.P.XID != 5 || out.RowsDeleted != 2 {
		t.Fatalf("sweep = %+v, want P=5 and 2 rows deleted (every other-tenant position is at or below P)", out)
	}
	if n := h.countWhere("workflow_changes", "tenant_id = ?", otherTenant); n != 3 {
		t.Fatalf("the other tenant has %d rows, want 3", n)
	}
	if n := h.countWhere("workflow_changes", "tenant_id = ?", own); n != 0 {
		t.Fatalf("the own tenant has %d rows, want 0", n)
	}
	if m, _ := h.storedMark(otherTenant); m != 2 {
		t.Fatalf("the other tenant's mark = %d, want 2", m)
	}
	if n := h.countWhere("workflow_change_heads", "tenant_id = ?", otherTenant); n != 1 {
		t.Fatalf("the other tenant's head was swept")
	}
}

func TestAMySQLSweepDeletesADeadHeadOlderThanTheCutoffAndKeepsTheRest(t *testing.T) {
	h := newSweepFixture(t, "live")
	tn := ownTenant(h)
	h.headMy(tn, "live", "30 DAY")
	h.headMy(tn, "gone", "30 DAY")
	h.headMy(tn, "gone-fresh", "1 DAY")
	out := sweepMy(t, h.store)
	if out.HeadsDeleted != 1 {
		t.Fatalf("HeadsDeleted = %d, want 1", out.HeadsDeleted)
	}
	if h.countWhere("workflow_change_heads", "run_id = 'live'") != 1 || h.countWhere("workflow_change_heads", "run_id = 'gone-fresh'") != 1 {
		t.Fatalf("a live run's head or a fresh dead head was swept")
	}
	if h.countWhere("workflow_change_heads", "run_id = 'gone'") != 0 {
		t.Fatalf("a dead head past the cutoff survived")
	}
}

// TestTheMySQLSweepCutoffIsReportedInUTC pins the reporting-only Cutoff: about retention days before now.
func TestTheMySQLSweepCutoffIsReportedInUTC(t *testing.T) {
	h := newSweepFixture(t)
	out := sweepMy(t, h.store)
	want := time.Now().UTC().Add(-7 * 24 * time.Hour)
	if d := out.Cutoff.Sub(want); d < -time.Minute || d > time.Minute {
		t.Fatalf("Cutoff = %s, want about %s", out.Cutoff, want)
	}
}
