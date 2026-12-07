package engine

import (
	"reflect"
	"testing"

	"github.com/google/uuid"
)

// T9: a tenant reads only its own feed. MySQL has no row-level security: the predicate is the layer.
func TestAMySQLTenantReadsOnlyItsOwnFeed(t *testing.T) {
	h := newReadFixture(t, "r1")
	c0 := latestMy(t, h.store)
	p1 := emitCommitted(t, h.db, "r1")
	// An explicit cursor below every row: a Latest read is LIMIT 0 and is empty whatever the predicate says.
	from := ChangeFeedCursor{Epoch: c0.Epoch, Pos: ChangeFeedPosition{}}
	if got := rowPositions(mustRead(t, h.store, from, 100)); !reflect.DeepEqual(got, []uint64{p1}) {
		t.Fatalf("the known-positive, tenant A: %v, want [%d]", got, p1)
	}
	b := h.store.WithTenant(uuid.NewString())
	if p := mustRead(t, b, from, 100); len(p.Rows) != 0 {
		t.Fatalf("tenant B read %v of tenant A's feed", rowPositions(p))
	}
}

// T10: the state budget.
func TestAMySQLFeedPageIsCutAtTheStateBudget(t *testing.T) {
	h := newReadFixture(t, "r1")
	c0 := latestMy(t, h.store)
	p1 := emitCommittedPad(t, h.db, "r1", 1000)
	p2 := emitCommittedPad(t, h.db, "r1", 1000)
	ctx := h.ctx
	page, err := h.store.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: &c0, Limit: 100, MaxStateBytes: 1500})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if got := rowPositions(page); !reflect.DeepEqual(got, []uint64{p1}) || page.Next.Pos.XID != p1 {
		t.Fatalf("a budget cut: rows %v next %d, want [%d] and next=%d", got, page.Next.Pos.XID, p1, p1)
	}
	if got := rowPositions(mustRead(t, h.store, page.Next, 100)); !reflect.DeepEqual(got, []uint64{p2}) {
		t.Fatalf("the read after the cut: %v, want [%d]", got, p2)
	}
}

// T11: limit, and an unknown definition.
func TestAMySQLFeedPageCutByLimitResumesAtItsLastRow(t *testing.T) {
	h := newReadFixture(t, "r1")
	c0 := latestMy(t, h.store)
	p1 := emitCommitted(t, h.db, "r1")
	p2 := emitCommitted(t, h.db, "r1")
	page := mustRead(t, h.store, c0, 1)
	if got := rowPositions(page); !reflect.DeepEqual(got, []uint64{p1}) || page.Next.Pos.XID != p1 {
		t.Fatalf("limit 1: rows %v next %d, want [%d] and next=%d", got, page.Next.Pos.XID, p1, p1)
	}
	if got := rowPositions(mustRead(t, h.store, page.Next, 1)); !reflect.DeepEqual(got, []uint64{p2}) {
		t.Fatalf("resumed: %v, want [%d]", got, p2)
	}
	other, err := h.store.ReadChanges(h.ctx, ChangeFeedRead{DefName: "no-such-def", After: &c0, Limit: 10})
	if err != nil || len(other.Rows) != 0 || other.Next.Pos.XID != p2 {
		t.Fatalf("an unknown def_name: err=%v rows=%d next=%d, want an empty page at %d", err, len(other.Rows), other.Next.Pos.XID, p2)
	}
}

// T12: a row that will not open is delivered marked, and the next row is reachable.
func TestAMySQLFeedRowThatWillNotOpenIsDeliveredMarked(t *testing.T) {
	h := newReadFixture(t, "r1")
	if _, err := queryStateFromJSON([]byte("[1, 2]")); err == nil {
		t.Fatalf("setup: queryStateFromJSON accepted a JSON array, so the seed below would not be unreadable")
	}
	c0 := latestMy(t, h.store)
	p1 := emitCommitted(t, h.db, "r1")
	p2 := emitCommitted(t, h.db, "r1")
	// No trigger watches workflow_changes, so the stored state can be corrupted by SQL.
	h.mustExec("corrupt row 1", `UPDATE workflow_changes SET state = CAST('[1,2]' AS JSON) WHERE pos = ?`, p1)
	page := mustRead(t, h.store, c0, 100)
	if got := rowPositions(page); !reflect.DeepEqual(got, []uint64{p1, p2}) {
		t.Fatalf("rows %v, want [%d %d]", got, p1, p2)
	}
	if !page.Rows[0].Unreadable || page.Rows[0].State != nil || page.Rows[1].Unreadable {
		t.Fatalf("row 1 unreadable=%v state=%v, row 2 unreadable=%v; want row 1 marked and row 2 clean", page.Rows[0].Unreadable, page.Rows[0].State, page.Rows[1].Unreadable)
	}
}
