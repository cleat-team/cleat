package engine

import (
	"context"
	"errors"
	"testing"
)

func TestADumpRestoredIntoANewClusterExpiresEveryCursorUntilTheEpochIsReset(t *testing.T) {
	timed(t)
	ctx := context.Background()
	a, sa, da := restorePrimary(t)
	r := newClaimedRun(t, ctx, sa, "restore-t1")
	restorePublish(t, sa, r, "1")
	restorePublish(t, sa, newClaimedRun(t, ctx, sa, "restore-t1-other"), "1")
	waitBoundPast(t, da, maxRowXid(t, da, r.ID))
	oldLatest := feedLatest(t, sa)
	page := readFeed(t, sa, ChangeFeedRead{DefName: feedDefName, After: &ChangeFeedCursor{Epoch: oldLatest.Epoch}, Limit: 1})
	if len(page.Rows) != 1 {
		t.Fatal("PRECONDITION: no source row")
	}
	old := page.Next
	t.Logf("old=%+v latest=%+v", old, oldLatest)
	burnXids(t, da, 1000000)
	restorePublish(t, sa, r, "2")
	waitBoundPast(t, da, maxRowXid(t, da, r.ID))
	restoreExec(t, da, "SELECT admin.change_feed_set_retention('public','1 microsecond')")
	swept, err := sa.SweepChangeFeed(ctx)
	if err != nil || !swept.Swept || swept.P.XID < 100000 {
		t.Fatalf("source sweep: %+v %v", swept, err)
	}
	t.Logf("source sweep: %+v", swept)
	for _, v := range []string{"3", "4", "5"} {
		restorePublish(t, sa, r, v)
	}
	sb, db := restoreTarget(t, dumpCluster(t, a))
	x, seq, ok := markOf(t, db)
	bound, hi := clusterBound(t, db)
	t.Logf("restored bound=%d hi=%d mark=%d/%d", bound, hi, x, seq)
	if !ok || bound >= x || old.Pos.XID >= x {
		t.Fatal("PRECONDITION: restored mark must exceed B bound and old cursor")
	}
	ia, ib := feedIdentity(t, da), feedIdentity(t, db)
	t.Logf("identities A=%s B=%s", ia, ib)
	if readSwitch(t, da).epoch != readSwitch(t, db).epoch {
		t.Fatal("restored meta epoch differs from source")
	}
	if ia == ib || old.Epoch == feedLatest(t, sb).Epoch {
		t.Fatal("identities match")
	}
	for _, c := range []ChangeFeedCursor{old, oldLatest} {
		if err := readChangesErr(t, sb, ChangeFeedRead{DefName: feedDefName, After: &c, Limit: 100}); !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Fatalf("old cursor: %v", err)
		}
	}
	for i := 0; i < 5; i++ {
		c := feedLatest(t, sb)
		err := readChangesErr(t, sb, ChangeFeedRead{DefName: feedDefName, After: &c, Limit: 100})
		t.Logf("resync %d cursor=%+v err=%v", i, c, err)
		if !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Fatalf("resync %d: %v", i, err)
		}
	}
	below, above := rowXidCounts(t, db, bound)
	t.Logf("restored rows below=%d at or above=%d", below, above)
	if below != 0 || above != 3 {
		t.Fatalf("unexpected restored counts: %d/%d", below, above)
	}
	bs, err := sb.SweepChangeFeed(ctx)
	t.Logf("restored sweep: %+v err=%v", bs, err)
	if err != nil || bs.Swept || bs.RowsDeleted != 0 || bs.HeadsDeleted != 0 || bs.LowWater != swept.LowWater || countRows(t, db, "workflow_changes") != above {
		t.Fatalf("restored sweep: %+v %v", bs, err)
	}
	before := readSwitch(t, db)
	// READ: cmd/cleatctl/changefeed.go calls this same admin function.
	restoreExec(t, db, "SELECT admin.change_feed_reset_epoch('public')")
	after := readSwitch(t, db)
	t.Logf("reset switch before=%+v after=%+v", before, after)
	markX, markSeq, markOK := markOf(t, db)
	t.Logf("post-reset mark=%d/%d present=%v", markX, markSeq, markOK)
	if before.epoch == after.epoch || before.enabled != after.enabled {
		t.Fatal("reset did not change only epoch")
	}
	for _, c := range []ChangeFeedCursor{old, oldLatest} {
		if err := readChangesErr(t, sb, ChangeFeedRead{DefName: feedDefName, After: &c, Limit: 100}); !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Fatalf("post-reset old cursor: %v", err)
		}
	}
	fresh := feedLatest(t, sb)
	p := readFeed(t, sb, ChangeFeedRead{DefName: feedDefName, After: &fresh, Limit: 100})
	t.Logf("post-reset fresh=%+v rows=%d", fresh, len(p.Rows))
	if len(p.Rows) != 0 {
		t.Fatal("fresh cursor returned rows")
	}
	for _, table := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		n := countRows(t, db, table)
		t.Logf("post-reset %s=%d", table, n)
		if n != 0 {
			t.Fatalf("post-reset %s contains %d rows", table, n)
		}
	}
	newRun := newClaimedRun(t, ctx, sb, "restore-t1-new")
	restorePublish(t, sb, newRun, "new")
	target := maxRowXid(t, db, newRun.ID)
	p, b, h := readWhen(t, sb, fresh, 100, func(b, _ uint64) bool { return b > target }, "bound past new run")
	t.Logf("post-reset new run xids=%v bound=%d hi=%d rows=%d", rowXids(t, db, newRun.ID), b, h, len(p.Rows))
	for _, row := range p.Rows {
		if row.RunID == newRun.ID && row.State["v"] == "new" {
			return
		}
	}
	t.Fatal("new run state not delivered")
}
