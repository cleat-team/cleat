package engine

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"
)

// cleat#4553, slice 3a. The sweeper deletes a prefix of the feed in cursor order and sets the tenant's low-water mark to that prefix's last position, in one transaction (design section 6).

func sweepOnce(t *testing.T, s *PostgresStore) ChangeFeedSweep {
	t.Helper()
	r, err := s.SweepChangeFeed(context.Background())
	if err != nil {
		t.Fatalf("SweepChangeFeed: %v", err)
	}
	return r
}

// TestASweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired is design section 6's known-positive. Row A has a LATER time and a LOWER position, row B an EARLIER time and a HIGHER one, and a
// consumer's cursor sits at A. A sweep with a cutoff between the two times must not delete B and keep A under a mark at A: the consumer would skip B for ever with no 410.
func TestASweepDeletesAPrefixInCursorOrderSoACursorBetweenTwoInterleavedRowsIsExpired(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_prefix", false)
	enableFeed(t, db, schema)
	bound := feedXmin(t, db)
	a := seedFeedRow(t, db, store.tenantID, "sweep-a", bound-30, "1 day")   // newer by time, lower position
	b := seedFeedRow(t, db, store.tenantID, "sweep-b", bound-20, "10 days") // older by time, higher position
	cursor := ChangeFeedCursor{Epoch: feedLatest(t, store).Epoch, Pos: a}

	// Known-positive: before the sweep, a read from A returns B.
	if p := readFeed(t, store, ChangeFeedRead{DefName: feedDefName, After: &cursor, Limit: 10}); !pageHas(p, "sweep-b") {
		t.Fatalf("PRECONDITION: before the sweep a read from A returned %v, want sweep-b (the fixture is broken)", pageRunIDs(p))
	}

	r := sweepOnce(t, store)
	if !(a.XID < r.Bound && b.XID < r.Bound) {
		t.Fatalf("PRECONDITION: the bound %d does not pass both rows (A %d, B %d)", r.Bound, a.XID, b.XID)
	}
	if !r.Swept || r.P != b {
		t.Fatalf("sweep = %+v, want Swept with P = B %+v", r, b)
	}
	if feedRowPresent(t, db, "sweep-a") || feedRowPresent(t, db, "sweep-b") {
		t.Errorf("A present=%v, B present=%v after the sweep: every row at or below P must go, newer by time or not", feedRowPresent(t, db, "sweep-a"), feedRowPresent(t, db, "sweep-b"))
	}
	if m, ok := markRow(t, db, store.tenantID); !ok || m != b {
		t.Errorf("mark = %+v (present %v), want B's position %+v", m, ok, b)
	}
	if r.LowWater != b {
		t.Errorf("LowWater = %+v, want %+v", r.LowWater, b)
	}

	if _, err := store.ReadChanges(context.Background(), ChangeFeedRead{DefName: feedDefName, After: &cursor, Limit: 10}); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Errorf("a read from a cursor at A, below the mark, returned err = %v, want ErrChangeFeedCursorExpired (a nil error here is a silent skip of B)", err)
	}
	at := ChangeFeedCursor{Epoch: cursor.Epoch, Pos: b}
	if _, err := store.ReadChanges(context.Background(), ChangeFeedRead{DefName: feedDefName, After: &at, Limit: 10}); err != nil {
		t.Errorf("a read from a cursor AT the mark returned %v, want no error: it has consumed P", err)
	}
}

// TestASweepNeverPassesARowOfAnOpenTransaction: a row written by a transaction that is still open is never deleted, the mark never passes it, and after that transaction commits a consumer still receives it.
func TestASweepNeverPassesARowOfAnOpenTransaction(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_open_tx", false)
	enableFeed(t, db, schema)
	before := feedLatest(t, store)
	h := holdXid(t, db)
	if _, err := h.tx.Exec(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind, changed_at)
		VALUES ($1, $2, 'sweep-open', 1, 'created', now() - interval '10 days')`, store.tenantID, feedDefName); err != nil {
		t.Fatalf("insert in the open transaction: %v", err)
	}
	// D commits after h started, so its xid is above h's; C is seeded below h's.
	if _, err := db.Exec(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind, changed_at)
		VALUES ($1, $2, 'sweep-d', 1, 'created', now() - interval '10 days')`, store.tenantID, feedDefName); err != nil {
		t.Fatalf("insert D: %v", err)
	}
	c := seedFeedRow(t, db, store.tenantID, "sweep-c", feedXmin(t, db)-30, "10 days")

	r := sweepOnce(t, store)
	if !(c.XID < r.Bound) {
		t.Fatalf("PRECONDITION: C.xid %d is not below the bound %d, so another transaction holds the bound back", c.XID, r.Bound)
	}
	if r.Bound > h.xid {
		t.Errorf("bound %d is above the open transaction's xid %d: the open transaction is not holding it back", r.Bound, h.xid)
	}
	if feedRowPresent(t, db, "sweep-c") {
		t.Errorf("C (below the bound, old) was not deleted")
	}
	if !feedRowPresent(t, db, "sweep-d") {
		t.Errorf("D (above the open transaction's xid) was deleted")
	}
	if r.LowWater.XID >= h.xid {
		t.Errorf("the mark %+v passed the open transaction's xid %d", r.LowWater, h.xid)
	}

	if err := h.tx.Commit(); err != nil {
		t.Fatalf("commit the open transaction: %v", err)
	}
	from := ChangeFeedCursor{Epoch: before.Epoch, Pos: r.LowWater}
	page, _, _ := readWhen(t, store, from, 100, func(bound, _ uint64) bool { return bound > h.xid }, "the bound passing the committed transaction")
	if !pageHas(page, "sweep-open") {
		t.Errorf("after the open transaction committed, a consumer read %v: want sweep-open (the sweep skipped it)", pageRunIDs(page))
	}
}

// TestASweepThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone: the delete and the mark are one transaction.
func TestASweepThatFailsBetweenTheDeleteAndTheMarkLeavesNeitherDone(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_atomic", false)
	enableFeed(t, db, schema)
	seedFeedRow(t, db, store.tenantID, "sweep-atomic", feedXmin(t, db)-30, "10 days")
	errInjected := errors.New("injected between the delete and the mark")

	_, err := store.sweepChangeFeed(context.Background(), changeFeedSweepHooks{beforeMark: func(tx *sql.Tx) error { return errInjected }})
	if !errors.Is(err, errInjected) {
		t.Fatalf("sweep with an injected failure returned %v, want the injected error", err)
	}
	if !feedRowPresent(t, db, "sweep-atomic") {
		t.Errorf("the row was deleted although the sweep failed before its mark: row deleted without a mark")
	}
	if m, ok := markRow(t, db, store.tenantID); ok {
		t.Errorf("a mark %+v exists after a failed sweep", m)
	}
	// The control: with no failure the same sweep deletes the row and writes the mark.
	r := sweepOnce(t, store)
	if !r.Swept || feedRowPresent(t, db, "sweep-atomic") {
		t.Errorf("control sweep = %+v, row present = %v: want the row deleted", r, feedRowPresent(t, db, "sweep-atomic"))
	}
	if _, ok := markRow(t, db, store.tenantID); !ok {
		t.Errorf("control sweep wrote no mark")
	}
}

// TestASweepNeverLowersTheLowWaterMark: a slower sweep with a smaller P committing after a faster one must not lower the mark below rows that are already deleted.
func TestASweepNeverLowersTheLowWaterMark(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_never_lowers", false)
	enableFeed(t, db, schema)
	bound := feedXmin(t, db)
	seedFeedRow(t, db, store.tenantID, "sweep-low", bound-30, "10 days")
	high := ChangeFeedPosition{XID: bound + 1000, Seq: 1}
	if _, err := db.Exec(`INSERT INTO workflow_change_marks (tenant_id, low_water_xid, low_water_seq) VALUES ($1, $2::text::xid8, $3)`, store.tenantID, strconv.FormatUint(high.XID, 10), high.Seq); err != nil {
		t.Fatalf("seed the mark: %v", err)
	}

	r := sweepOnce(t, store)
	if !r.Swept || !(r.P.XID < high.XID) {
		t.Fatalf("PRECONDITION: sweep = %+v, want Swept with a P below the seeded mark %+v", r, high)
	}
	if feedRowPresent(t, db, "sweep-low") {
		t.Errorf("the old row was not deleted")
	}
	if m, _ := markRow(t, db, store.tenantID); m != high {
		t.Errorf("the stored mark is %+v, want it unchanged at %+v: the mark went down to P", m, high)
	}
	if r.LowWater != high {
		t.Errorf("LowWater = %+v, want the stored mark %+v", r.LowWater, high)
	}
}

// TestASweepThatFindsNoPositionStillReportsTheStoredMark: LowWater is the tenant's actual mark whether or not this sweep found a P.
func TestASweepThatFindsNoPositionStillReportsTheStoredMark(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_lowwater_nop", false)
	enableFeed(t, db, schema)
	bound := feedXmin(t, db)
	seedFeedRow(t, db, store.tenantID, "sweep-nop", bound-30, "10 days")
	first := sweepOnce(t, store)
	if !first.Swept {
		t.Fatalf("PRECONDITION: the first sweep found no P: %+v", first)
	}
	second := sweepOnce(t, store)
	if second.Swept || second.LowWater != first.P {
		t.Errorf("second sweep = %+v, want not Swept and LowWater = %+v (the stored mark)", second, first.P)
	}
}
