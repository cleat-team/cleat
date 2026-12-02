package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// cleat#4553, slice 2. The read's POSITION rules (design section 4): a page holds only rows older than every open transaction, `next` never passes the bound, and the bound is read in the same
// statement as the rows. Every test here is PostgreSQL only and runs in a scratch database; each logs its wall time, which the PR reports.

func timed(t *testing.T) {
	t.Helper()
	start := time.Now()
	t.Cleanup(func() { t.Logf("wall time %s", time.Since(start).Round(time.Millisecond)) })
}

func TestAFeedReadIsHeldBackByAnOpenTransactionThatHoldsAnXid(t *testing.T) {
	for _, tc := range []struct {
		name  string
		other bool // the holder is in a second scratch database on the same server
	}{{"same database", false}, {"another database on the server", true}} {
		t.Run(tc.name, func(t *testing.T) {
			timed(t)
			ctx := context.Background()
			store, db, schema := newFeedStore(t, "cleat_feed_read_held", false)
			enableFeed(t, db, schema)
			holderDB := db
			if tc.other {
				holderDB = bootstrapScratchDB(t, "cleat_feed_read_held_other")
			}
			newClaimedRun(t, ctx, store, "seed")
			cur := feedLatest(t, store)

			a := holdXid(t, holderDB)
			r := newClaimedRun(t, ctx, store, "b") // B's created row commits with an xid above A's
			xids := rowXids(t, db, r.ID)
			if len(xids) == 0 || xids[0] <= a.xid {
				t.Fatalf("PRECONDITION: B's row xid %v is not above A's xid %d", xids, a.xid)
			}

			page, bound, _ := readWhen(t, store, cur, 100, func(uint64, uint64) bool { return true }, "any read")
			if pageHas(page, r.ID) {
				t.Errorf("a row whose transaction committed after an older open transaction was returned while that transaction was open (bound=%d, A=%d)", bound, a.xid)
			}
			if bound > a.xid {
				t.Errorf("the bound %d passed the open transaction's xid %d", bound, a.xid)
			}
			if err := a.tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			page, bound, _ = readWhen(t, store, cur, 100, func(b, _ uint64) bool { return b > xids[0] }, "the bound passing B's xid after A ended")
			if !pageHas(page, r.ID) {
				t.Errorf("B's row was not delivered after A ended (bound=%d, B xid=%d): %v", bound, xids[0], pageRunIDs(page))
			}
		})
	}
}

func TestARowWhosePositionIsLowerAndCommitsLastIsStillDelivered(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_lowercommitslast", false)
	enableFeed(t, db, schema)
	x := newClaimedRun(t, ctx, store, "x")
	y := newClaimedRun(t, ctx, store, "y")
	cur := feedLatest(t, store)

	t1, err := db.BeginTx(ctx, nil) // T1 writes X first (the lower xid) and stays open
	if err != nil {
		t.Fatal(err)
	}
	defer t1.Rollback()
	publishRaw(t, t1, x.ID, "from-t1")
	if err := store.PublishQueryState(ctx, y.ID, "w-feed", y.Gen, map[string]string{"v": "from-t2"}); err != nil { // T2 writes Y later and commits
		t.Fatal(err)
	}
	var xidT1 uint64
	if err := t1.QueryRow(`SELECT pg_current_xact_id()::text::bigint`).Scan(&xidT1); err != nil {
		t.Fatal(err)
	}
	yx := rowXids(t, db, y.ID)
	if len(yx) < 2 || yx[len(yx)-1] <= xidT1 {
		t.Fatalf("PRECONDITION: Y's row xid %v is not above T1's %d", yx, xidT1)
	}

	page, bound, _ := readWhen(t, store, cur, 100, func(uint64, uint64) bool { return true }, "any read")
	if pageHas(page, x.ID) || pageHas(page, y.ID) {
		t.Errorf("a row was returned while T1 was open: %v", pageRunIDs(page))
	}
	if bound > xidT1 {
		t.Errorf("bound %d passed T1's xid %d", bound, xidT1)
	}
	if page.Next.Pos != (ChangeFeedPosition{XID: bound, Seq: 0}) {
		t.Errorf("next = %+v, want (bound, 0) = (%d, 0)", page.Next.Pos, bound)
	}
	if err := t1.Commit(); err != nil {
		t.Fatal(err)
	}
	// VERDICT: from `next`, both rows arrive, X (the lower position) first.
	got, _, _ := readWhen(t, store, page.Next, 100, func(b, _ uint64) bool { return b > yx[len(yx)-1] }, "the bound passing Y's xid")
	var order []string
	for _, r := range got.Rows {
		if r.RunID == x.ID || r.RunID == y.ID {
			order = append(order, r.RunID)
		}
	}
	if len(order) != 2 || order[0] != x.ID || order[1] != y.ID {
		t.Errorf("rows of X and Y from next = %v, want [X Y]", order)
	}
}

func TestALatestCursorTakenWhileAWriterIsOpenDeliversThatWritersRow(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_latestopenwriter", false)
	enableFeed(t, db, schema)
	x := newClaimedRun(t, ctx, store, "x")

	w, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	publishRaw(t, w, x.ID, "w")
	var xidW uint64
	if err := w.QueryRow(`SELECT pg_current_xact_id()::text::bigint`).Scan(&xidW); err != nil {
		t.Fatal(err)
	}
	cur := feedLatest(t, store)
	if cur.Pos != (ChangeFeedPosition{XID: xidW, Seq: 0}) {
		t.Fatalf("PRECONDITION: latest = %+v, want (%d, 0): another transaction is older than the writer", cur.Pos, xidW)
	}
	if err := w.Commit(); err != nil {
		t.Fatal(err)
	}
	page, _, _ := readWhen(t, store, cur, 100, func(b, _ uint64) bool { return b > xidW }, "the bound passing the writer's xid")
	if !pageHas(page, x.ID) {
		t.Errorf("the writer's row at (%d, seq) is missing after a cursor of (%d, 0): %v", xidW, xidW, pageRunIDs(page))
	}
}

func TestACommitBetweenThePageAndTheBoundIsNotSkipped(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_commitbetween", false)
	enableFeed(t, db, schema)
	x := newClaimedRun(t, ctx, store, "x")
	cur := feedLatest(t, store)

	w, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Rollback()
	publishRaw(t, w, x.ID, "w")
	var xidW uint64
	if err := w.QueryRow(`SELECT pg_current_xact_id()::text::bigint`).Scan(&xidW); err != nil {
		t.Fatal(err)
	}
	var bound uint64
	req := ChangeFeedRead{DefName: feedDefName, After: &cur, Limit: 100,
		afterPage: func(b, _ uint64, _ int) {
			bound = b
			if err := w.Commit(); err != nil { // the writer commits after the statement ran and before `next` is returned
				t.Errorf("commit in the hook: %v", err)
			}
		}}
	page, err := store.ReadChanges(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if bound > xidW {
		t.Fatalf("bound %d passed the writer's xid %d", bound, xidW)
	}
	if page.Next.Pos != (ChangeFeedPosition{XID: bound, Seq: 0}) {
		t.Errorf("next = %+v, want the statement's own bound (%d, 0)", page.Next.Pos, bound)
	}
	got, _, _ := readWhen(t, store, page.Next, 100, func(b, _ uint64) bool { return b > xidW }, "the bound passing the writer's xid")
	if !pageHas(got, x.ID) {
		t.Errorf("a commit between the page and the bound was skipped: %v", pageRunIDs(got))
	}
}

func TestAnIdleDatabaseAnswersALatestCursorWithAnEmptyPage(t *testing.T) {
	timed(t)
	store, db, schema := newFeedStore(t, "cleat_feed_read_idle", false)
	enableFeed(t, db, schema)
	deadline := time.Now().Add(30 * time.Second)
	for {
		c := feedLatest(t, store)
		var hi uint64
		page, err := store.ReadChanges(context.Background(), ChangeFeedRead{DefName: feedDefName, After: &c, Limit: 100,
			afterPage: func(_, h uint64, _ int) { hi = h }})
		if err == nil && c.Pos.XID != hi {
			if time.Now().After(deadline) {
				t.Fatalf("PRECONDITION: the cursor's xid %d never equalled the read's high-water %d (something consumes xids)", c.Pos.XID, hi)
			}
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if err != nil {
			t.Fatalf("a cursor the feed issued itself, on an idle database (xid == high-water %d), answered %v: want 200 with an empty page", hi, err)
		}
		if len(page.Rows) != 0 {
			t.Errorf("rows = %d, want 0", len(page.Rows))
		}
		t.Logf("MEASURED idle: after=latest -> (xid=%d, seq=%d); second read from it: err=nil rows=0 hi=%d", c.Pos.XID, c.Pos.Seq, hi)
		return
	}
}

func TestACursorAtTheHighWaterIsReadAndOneAboveIsExpired(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_highwater", false)
	enableFeed(t, db, schema)
	base := feedLatest(t, store)
	deadline := time.Now().Add(30 * time.Second)

	attempt := func(name string, offset uint64, holds func(cursorXID, hi uint64) bool, verdict func(err error)) {
		for {
			var hi0 uint64
			if _, err := store.ReadChanges(ctx, ChangeFeedRead{DefName: feedDefName, Latest: true, afterPage: func(_, h uint64, _ int) { hi0 = h }}); err != nil {
				t.Fatal(err)
			}
			c := ChangeFeedCursor{Epoch: base.Epoch, Pos: ChangeFeedPosition{XID: hi0 + offset}}
			var hi uint64
			_, err := store.ReadChanges(ctx, ChangeFeedRead{DefName: feedDefName, After: &c, Limit: 10, afterPage: func(_, h uint64, _ int) { hi = h }})
			if holds(c.Pos.XID, hi) {
				t.Logf("MEASURED %s: cursor xid=%d, read's high-water=%d -> err=%v", name, c.Pos.XID, hi, err)
				verdict(err)
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("PRECONDITION: %s: cursor xid %d vs high-water %d never satisfied the case (something consumes xids)", name, c.Pos.XID, hi)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	attempt("at the high-water", 0, func(c, hi uint64) bool { return c == hi }, func(err error) {
		if err != nil {
			t.Errorf("a cursor equal to the high-water mark answered %v, want 200", err)
		}
	})
	attempt("one above the high-water", 1, func(c, hi uint64) bool { return hi < c }, func(err error) {
		if !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Errorf("a cursor above the high-water mark answered %v, want ErrChangeFeedCursorExpired", err)
		}
	})
}

func TestACursorFromAnEarlierEpochIsExpired(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_epoch", false)
	enableFeed(t, db, schema)
	old := feedLatest(t, store)
	if _, err := db.Exec(`SELECT admin.change_feed_disable($1)`, schema); err != nil {
		t.Fatal(err)
	}
	enableFeed(t, db, schema)
	if _, err := store.ReadChanges(ctx, ChangeFeedRead{DefName: feedDefName, After: &old, Limit: 10}); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Errorf("a cursor from before a disable/enable answered %v, want ErrChangeFeedCursorExpired", err)
	}
	fresh := feedLatest(t, store)
	if fresh.Epoch == old.Epoch {
		t.Errorf("the epoch did not change across disable/enable: %s", fresh.Epoch)
	}
	if _, err := store.ReadChanges(ctx, ChangeFeedRead{DefName: feedDefName, After: &fresh, Limit: 10}); err != nil {
		t.Errorf("a fresh cursor answered %v, want 200", err)
	}
}

func TestADisabledFeedRefusesEveryRead(t *testing.T) {
	timed(t)
	ctx := context.Background()
	store, db, schema := newFeedStore(t, "cleat_feed_read_disabled", false)
	check := func(when string) {
		t.Helper()
		if _, err := store.ReadChanges(ctx, ChangeFeedRead{DefName: feedDefName, Latest: true}); !errors.Is(err, ErrChangeFeedDisabled) {
			t.Errorf("%s: latest answered %v, want ErrChangeFeedDisabled", when, err)
		}
		c := ChangeFeedCursor{Epoch: "whatever"}
		if _, err := store.ReadChanges(ctx, ChangeFeedRead{DefName: feedDefName, After: &c, Limit: 10}); !errors.Is(err, ErrChangeFeedDisabled) {
			t.Errorf("%s: a cursor answered %v, want ErrChangeFeedDisabled", when, err)
		}
	}
	check("off by default")
	enableFeed(t, db, schema)
	if _, err := store.ReadChanges(ctx, ChangeFeedRead{DefName: feedDefName, Latest: true}); err != nil {
		t.Fatalf("PRECONDITION: an enabled feed refused a read: %v", err)
	}
	if _, err := db.Exec(`SELECT admin.change_feed_disable($1)`, schema); err != nil {
		t.Fatal(err)
	}
	check("after a disable")
}
