package engine

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

// T1: gap and boundary (design tests 2 and 3).
func TestAMySQLFeedRowCommittedAfterALatestCursorIsDelivered(t *testing.T) {
	h := newReadFixture(t, "r1", "r2")

	t.Run("a row open at the latest cursor is delivered after it commits", func(t *testing.T) {
		c0 := latestMy(t, h.store)
		tx, pos, _ := emitOpen(t, h.db, "r1")
		if got := latestMy(t, h.store); got.Pos.XID != c0.Pos.XID {
			t.Fatalf("latest while T1 is open: next=%d, want the committed counter %d (T1 holds %d)", got.Pos.XID, c0.Pos.XID, pos)
		}
		if p := mustRead(t, h.store, c0, 100); len(p.Rows) != 0 || p.Next.Pos.XID != c0.Pos.XID {
			t.Fatalf("a read while T1 is open: %v next=%d, want no rows and next=%d", rowPositions(p), p.Next.Pos.XID, c0.Pos.XID)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit T1: %v", err)
		}
		p := mustRead(t, h.store, c0, 100)
		if got := rowPositions(p); !reflect.DeepEqual(got, []uint64{pos}) {
			t.Fatalf("after T1 committed, a read from the cursor taken while it was open returned %v, want [%d]", got, pos)
		}
	})

	t.Run("a writer queued behind an open one cannot commit with a lower position", func(t *testing.T) {
		c0 := latestMy(t, h.store)
		tx, p1, id := emitOpen(t, h.db, "r1")
		errc := startWriter(t, h.db, "r2")
		requireWaiterOn(t, h.db, id)
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit T1: %v", err)
		}
		waitWriter(t, errc)
		p := mustRead(t, h.store, c0, 100)
		got := rowPositions(p)
		if len(got) != 2 || got[0] != p1 || got[1] != p1+1 {
			t.Fatalf("rows from the cursor taken before both: %v, want [%d %d] in position order", got, p1, p1+1)
		}
	})
}

// T2: stall (design test 1). On MySQL the holder is the counter row lock.
func TestAMySQLFeedReadIsNotBlockedByAnOpenEmitterAndOmitsItsRow(t *testing.T) {
	h := newReadFixture(t, "r1", "r2", "r3")
	c0 := latestMy(t, h.store)
	tx, pos, id := emitOpen(t, h.db, "r1")
	errc := startWriter(t, h.db, "r2")
	requireWaiterOn(t, h.db, id) // nothing later than T1 can commit while T1 is open

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p, err := h.store.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &c0, Limit: 100})
	if err != nil {
		t.Fatalf("a read while T1 is open (it must not wait on the counter's lock): %v", err)
	}
	if len(p.Rows) != 0 {
		t.Fatalf("a read while T1 is open returned %v, want none", rowPositions(p))
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit T1: %v", err)
	}
	waitWriter(t, errc)
	if got := rowPositions(mustRead(t, h.store, c0, 100)); len(got) != 2 || got[0] != pos {
		t.Fatalf("after both committed: %v, want two rows starting at %d", got, pos)
	}

	t.Run("an open transaction that emits nothing holds nothing back", func(t *testing.T) {
		c1 := latestMy(t, h.store)
		other, err := h.db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		t.Cleanup(func() { _ = other.Rollback() })
		var x string
		if err := other.QueryRowContext(context.Background(), `SELECT id FROM workflow_instances WHERE id = 'r3' FOR UPDATE`).Scan(&x); err != nil {
			t.Fatalf("lock r3: %v", err)
		}
		want := emitCommitted(t, h.db, "r1")
		if got := rowPositions(mustRead(t, h.store, c1, 100)); !reflect.DeepEqual(got, []uint64{want}) {
			t.Fatalf("a read while an emit-nothing transaction is open: %v, want [%d]", got, want)
		}
	})
}

// T3: per-run order (design test 4). On MySQL a run's changes arrive n then n+1.
func TestOneRunsChangesArriveInCounterOrderOnMySQL(t *testing.T) {
	h := newReadFixture(t, "r1")
	c0 := latestMy(t, h.store)
	for i := 0; i < 3; i++ {
		emitCommitted(t, h.db, "r1")
	}
	p := mustRead(t, h.store, c0, 100)
	if len(p.Rows) != 3 {
		t.Fatalf("got %d rows, want 3", len(p.Rows))
	}
	for i, r := range p.Rows {
		if r.ChangeSeq != int64(i)+1 {
			t.Fatalf("row %d has change_seq %d, want %d", i, r.ChangeSeq, i+1)
		}
		if i > 0 && r.Pos.XID <= p.Rows[i-1].Pos.XID {
			t.Fatalf("positions do not increase: %v", rowPositions(p))
		}
	}
}

// T4: the idle database and the strict high-water test.
func TestAnIdleMySQLFeedAnswersItsOwnLatestCursorAndOneAboveIsExpired(t *testing.T) {
	h := newReadFixture(t, "r1")
	emitCommitted(t, h.db, "r1")
	c := latestMy(t, h.store)
	p, err := readMy(t, h.store, &c, 100)
	if err != nil {
		t.Fatalf("a cursor the feed just issued on an idle database: %v", err)
	}
	if len(p.Rows) != 0 || p.Next != c {
		t.Fatalf("idle read: rows=%v next=%+v, want none and next=%+v", rowPositions(p), p.Next, c)
	}
	above := ChangeFeedCursor{Epoch: c.Epoch, Pos: ChangeFeedPosition{XID: c.Pos.XID + 1}}
	if _, err := readMy(t, h.store, &above, 100); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Fatalf("a cursor above the counter: err=%v, want ErrChangeFeedCursorExpired", err)
	}
}

// T5: a disabled feed refuses every read.
func TestADisabledMySQLFeedRefusesEveryRead(t *testing.T) {
	h := newFeedHarness(t, 0)
	h.deployFeedDef(readDef, 1)
	check := func(when string) {
		t.Helper()
		if _, err := h.store.ReadChanges(h.ctx, ChangeFeedRead{DefName: readDef, Latest: true}); !errors.Is(err, ErrChangeFeedDisabled) {
			t.Fatalf("%s, latest: err=%v, want ErrChangeFeedDisabled", when, err)
		}
		c := ChangeFeedCursor{Epoch: "x"}
		if _, err := h.store.ReadChanges(h.ctx, ChangeFeedRead{DefName: readDef, After: &c, Limit: 10}); !errors.Is(err, ErrChangeFeedDisabled) {
			t.Fatalf("%s, cursor: err=%v, want ErrChangeFeedDisabled", when, err)
		}
	}
	check("fresh migrate")
	h.enable()
	latestMy(t, h.store) // the control: an enabled feed answers
	h.disable()
	check("after disable")
}

// T6: epoch.
func TestAMySQLFeedCursorFromAnotherEpochIsExpired(t *testing.T) {
	h := newReadFixture(t, "r1")
	t.Run("another epoch", func(t *testing.T) {
		c := latestMy(t, h.store)
		// reset-epoch belongs to the sweeper/setter text, so the epoch is changed by writing a new UUID into change_feed_switch directly.
		h.mustExec("change the epoch", `UPDATE change_feed_switch SET epoch = UUID() WHERE id = 1`)
		if _, err := readMy(t, h.store, &c, 10); !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Fatalf("a cursor of the old epoch: err=%v, want ErrChangeFeedCursorExpired", err)
		}
	})
	t.Run("a nonzero Seq", func(t *testing.T) {
		c := latestMy(t, h.store) // taken AFTER the epoch change
		if _, err := readMy(t, h.store, &c, 10); err != nil {
			t.Fatalf("the unmodified cursor is the known-positive: %v", err)
		}
		c.Pos.Seq = 1
		if _, err := readMy(t, h.store, &c, 10); !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Fatalf("a cursor with Seq=1: err=%v, want ErrChangeFeedCursorExpired", err)
		}
	})
}

// T8: the low-water mark.
func TestAMySQLCursorBelowTheLowWaterMarkIsExpiredAndAtItIsNot(t *testing.T) {
	h := newReadFixture(t, "r1")
	c0 := latestMy(t, h.store)
	p1 := emitCommitted(t, h.db, "r1")
	p2 := emitCommitted(t, h.db, "r1")
	p3 := emitCommitted(t, h.db, "r1")
	if !(p1 < p2 && p2 < p3 && p3 <= uint64(h.counterPos())) {
		t.Fatalf("setup: positions %d %d %d, counter %d", p1, p2, p3, h.counterPos())
	}
	// The sweeper writes the mark later; here it is seeded by SQL. Rows are emitted first so that mark <= counter.
	h.mustExec("seed the mark", `INSERT INTO workflow_change_marks (tenant_id, low_water_pos) VALUES (?, ?)`, DefaultTenantUUID, p2)
	below := ChangeFeedCursor{Epoch: c0.Epoch, Pos: ChangeFeedPosition{XID: p2 - 1}}
	if _, err := readMy(t, h.store, &below, 10); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Fatalf("a cursor below the mark: err=%v, want ErrChangeFeedCursorExpired", err)
	}
	at := ChangeFeedCursor{Epoch: c0.Epoch, Pos: ChangeFeedPosition{XID: p2}}
	if got := rowPositions(mustRead(t, h.store, at, 10)); !reflect.DeepEqual(got, []uint64{p3}) {
		t.Fatalf("a cursor at the mark: %v, want [%d]", got, p3)
	}
}

// T13: the read is pinned above READ UNCOMMITTED.
func TestTheMySQLFeedReadIsPinnedAboveReadUncommitted(t *testing.T) {
	h := newReadFixture(t, "r1", "r2")
	base, _ := mysqlChangeFeedDSN(t)
	cfg, err := mysql.ParseDSN(base)
	if err != nil {
		t.Fatalf("parse the DSN: %v", err)
	}
	cfg.DBName = h.dbName
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	cfg.Params["transaction_isolation"] = "'READ-UNCOMMITTED'"
	ru, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { ru.Close() })
	var iso string
	if err := ru.QueryRow(`SELECT @@SESSION.transaction_isolation`).Scan(&iso); err != nil || iso != "READ-UNCOMMITTED" {
		t.Fatalf("setup: the pool's session isolation is %q (err %v), want READ-UNCOMMITTED", iso, err)
	}
	st := NewMySQLStore(ru)

	c0 := latestMy(t, st)
	tx, _, _ := emitOpen(t, h.db, "r1") // bumps the counter to c+1, uncommitted
	if got := latestMy(t, st); got.Pos.XID != c0.Pos.XID {
		t.Fatalf("latest through a READ-UNCOMMITTED pool while T1 is open: next=%d, want %d (an uncommitted counter was read)", got.Pos.XID, c0.Pos.XID)
	}
	if p := mustRead(t, st, c0, 100); len(p.Rows) != 0 || p.Next.Pos.XID != c0.Pos.XID {
		t.Fatalf("a read while T1 is open: rows=%v next=%d", rowPositions(p), p.Next.Pos.XID)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("roll back T1: %v", err)
	}
	want := emitCommitted(t, h.db, "r2") // takes c+1 again
	if got := rowPositions(mustRead(t, st, c0, 100)); !reflect.DeepEqual(got, []uint64{want}) {
		t.Fatalf("after the rollback, a read from the cursor taken during T1: %v, want [%d]", got, want)
	}
}
