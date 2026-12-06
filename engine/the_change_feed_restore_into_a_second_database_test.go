package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestARestoreIntoASecondDatabaseOfTheSameClusterIsNotDetectedByTheProbe(t *testing.T) {
	timed(t)
	a, sa, da := restorePrimary(t)
	ctx := context.Background()
	r := newClaimedRun(t, ctx, sa, "restore-s0")
	restorePublish(t, sa, r, "1")
	latestA := feedLatest(t, sa)
	oldPage := readFeed(t, sa, ChangeFeedRead{DefName: feedDefName, After: &ChangeFeedCursor{Epoch: latestA.Epoch}, Limit: 1})
	if len(oldPage.Rows) != 1 {
		t.Fatal("PRECONDITION: no source row")
	}
	old := oldPage.Next
	burnXids(t, da, 1000000)
	restorePublish(t, sa, r, "2")
	waitBoundPast(t, da, maxRowXid(t, da, r.ID))
	restoreExec(t, da, "SELECT admin.change_feed_set_retention('public','1 microsecond')")
	sweep, err := sa.SweepChangeFeed(ctx)
	if err != nil || !sweep.Swept {
		t.Fatalf("source sweep: %+v %v", sweep, err)
	}
	mid := feedLatest(t, sa)
	if mid.Pos.XID <= sweep.LowWater.XID || old.Pos.XID >= sweep.LowWater.XID {
		t.Fatalf("PRECONDITION: old=%+v mid=%+v mark=%+v", old, mid, sweep.LowWater)
	}
	restorePublish(t, sa, r, "3")
	dump := dumpCluster(t, a)
	restoreExec(t, da, "CREATE DATABASE a2")
	restoreDump(t, a, dump, "a2")
	s2, d2 := restoreStore(t, strings.Replace(a.dsn, "/cleat?", "/a2?", 1))
	i1, i2 := feedIdentity(t, da), feedIdentity(t, d2)
	latest := feedLatest(t, s2)
	t.Logf("source identity=%s restored identity=%s old=%+v mid=%+v mark=%+v restored latest=%+v", i1, i2, old, mid, sweep.LowWater, latest)
	if i1 != i2 || mid.Epoch != latest.Epoch {
		t.Fatal("same-cluster identity or epoch differs")
	}
	if err := readChangesErr(t, s2, ChangeFeedRead{DefName: feedDefName, After: &old, Limit: 100}); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Fatalf("old below mark: %v", err)
	}
	p := readFeed(t, s2, ChangeFeedRead{DefName: feedDefName, After: &mid, Limit: 100})
	t.Logf("same-cluster mid accepted: rows=%d", len(p.Rows))
	if len(p.Rows) == 0 {
		t.Fatal("same-cluster cursor did not deliver restored row")
	}
	restoreExec(t, d2, "SELECT admin.change_feed_reset_epoch('public')")
	for _, c := range []ChangeFeedCursor{old, mid} {
		if err := readChangesErr(t, s2, ChangeFeedRead{DefName: feedDefName, After: &c, Limit: 100}); !errors.Is(err, ErrChangeFeedCursorExpired) {
			t.Fatalf("post-reset cursor: %v", err)
		}
	}
}
