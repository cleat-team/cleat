package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestAResyncedConsumerOfARestoredClusterIsMovedBackByTheRestoredRows(t *testing.T) {
	timed(t)
	a, sa, da := restorePrimary(t)
	burnXids(t, da, 1000000)
	r := newClaimedRun(t, context.Background(), sa, "restore-t2")
	for _, v := range []string{"1", "2", "3"} {
		restorePublish(t, sa, r, v)
	}
	old := feedLatest(t, sa)
	sb, db := restoreTarget(t, dumpCluster(t, a))
	identityA, identityB := feedIdentity(t, da), feedIdentity(t, db)
	if identityA == identityB {
		t.Fatalf("PRECONDITION: clusters have the same identity %q", identityA)
	}
	resync := feedLatest(t, sb)
	// READ: store_change_feed.go checks epoch and position independently.
	// Use B's valid position and A's epoch, without a sweep/mark.
	if _, _, ok := markOf(t, db); ok {
		t.Fatal("PRECONDITION: unexpected mark")
	}
	probe := ChangeFeedCursor{Epoch: old.Epoch, Pos: resync.Pos}
	if err := readChangesErr(t, sb, ChangeFeedRead{DefName: feedDefName, After: &probe, Limit: 100}); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Fatalf("isolated old epoch: %v", err)
	}
	t.Logf("identities A=%s B=%s old=%+v resync=%+v", identityA, identityB, old, resync)
	p := readFeed(t, sb, ChangeFeedRead{DefName: feedDefName, After: &resync, Limit: 100})
	if len(p.Rows) != 0 {
		t.Fatalf("before burn: %d rows", len(p.Rows))
	}
	listed, err := sb.ListQueryState(context.Background(), r.ID)
	if err != nil || listed["v"] != "3" {
		t.Fatalf("resync state: %v %v", listed, err)
	}
	c := newConsumer()
	// READ: ListQueryState returns a map, not a change sequence.
	c.proj[r.ID] = consumed{State: listed}
	xs := rowXids(t, db, r.ID)
	t.Logf("before burn rows=%d resync state=%v restored xids=%v", len(p.Rows), listed, xs)
	for _, x := range xs {
		if x <= resync.Pos.XID {
			t.Fatalf("PRECONDITION: restored xid %d <= cursor %d", x, resync.Pos.XID)
		}
	}
	target := maxRowXid(t, db, r.ID)
	_, hi := clusterBound(t, db)
	if target >= hi {
		burnXids(t, db, int(target-hi)+1)
	}
	p, b, h := readWhen(t, sb, resync, 1, func(b, _ uint64) bool { return b > target }, "bound past restored rows")
	t.Logf("after burn bound=%d hi=%d", b, h)
	moved := false
	n := 0
	for len(p.Rows) > 0 {
		if n >= len(xs) {
			t.Fatal("more pages than restored rows")
		}
		for _, row := range p.Rows {
			c.apply(row)
			state := c.proj[r.ID].State
			t.Logf("delivered pos=%+v kind=%s seq=%d state=%v projection=%v", row.Pos, row.Kind, row.ChangeSeq, row.State, state)
			if row.Kind == "changed" && !reflect.DeepEqual(row.State, listed) && reflect.DeepEqual(state, row.State) {
				moved = true
			}
			n++
		}
		next := p.Next
		p = readFeed(t, sb, ChangeFeedRead{DefName: feedDefName, After: &next, Limit: 1})
	}
	if n != len(xs) || !moved {
		t.Fatalf("delivered=%d want=%d moved back=%v", n, len(xs), moved)
	}
	if final := c.proj[r.ID].State; !reflect.DeepEqual(final, listed) {
		t.Fatalf("final projection=%v want=%v", final, listed)
	}
}
