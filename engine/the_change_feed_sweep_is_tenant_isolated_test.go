package engine

import (
	"testing"

	"github.com/google/uuid"
)

// cleat#4553, slice 3a. A sweep for one tenant deletes nothing of another tenant's rows, mark or heads. The tables FORCE row-level security and production sweeps under beginTxWithRLS, but the scratch
// database is owned by a superuser, which bypasses it, so this test removes that second layer on purpose: what is left protecting tenant B is the explicit `tenant_id = $1` of every statement.
func TestASweepForOneTenantTouchesNoOtherTenantsRowsMarksOrHeads(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_isolated", false)
	enableFeed(t, db, schema)
	var bypass bool
	if err := db.QueryRow(`SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypass); err != nil || !bypass {
		t.Fatalf("PRECONDITION: the test connection must bypass row-level security so that only the explicit predicate protects tenant B (bypass=%v, err=%v)", bypass, err)
	}
	tenantA, tenantB := uuid.NewString(), uuid.NewString()
	bound := feedXmin(t, db)
	seedFeedRow(t, db, tenantA, "iso-a", bound-30, "10 days")
	// B's row has the HIGHER position, so a sweep that ignores the tenant finds P in B's rows and deletes A's and B's alike.
	bRow := seedFeedRow(t, db, tenantB, "iso-b", bound-20, "10 days")
	mark := ChangeFeedPosition{XID: 5, Seq: 1}
	if _, err := db.Exec(`INSERT INTO workflow_change_marks (tenant_id, low_water_xid, low_water_seq) VALUES ($1, '5', 1)`, tenantB); err != nil {
		t.Fatalf("seed B's mark: %v", err)
	}
	for _, h := range []struct{ tenant, run string }{{tenantA, "iso-head-a"}, {tenantB, "iso-head-b"}} {
		if _, err := db.Exec(`INSERT INTO workflow_change_heads (tenant_id, run_id, change_seq, changed_at) VALUES ($1, $2, 1, now() - interval '10 days')`, h.tenant, h.run); err != nil {
			t.Fatalf("seed head %s: %v", h.run, err)
		}
	}

	r := sweepOnce(t, store.WithTenant(tenantA))
	if !r.Swept || r.RowsDeleted != 1 || r.HeadsDeleted != 1 {
		t.Fatalf("the sweep for A = %+v, want Swept with exactly 1 row and 1 head deleted (A's own): more means it reached another tenant's", r)
	}
	if feedRowPresent(t, db, "iso-a") {
		t.Errorf("A's own old row was not deleted")
	}
	if !feedRowPresent(t, db, "iso-b") {
		t.Errorf("B's row was deleted by a sweep for A (position %+v)", bRow)
	}
	if m, ok := markRow(t, db, tenantB); !ok || m != mark {
		t.Errorf("B's mark = %+v (present %v), want it unchanged at %+v", m, ok, mark)
	}
	var heads int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_change_heads WHERE tenant_id = $1`, tenantB).Scan(&heads); err != nil || heads != 1 {
		t.Errorf("B's heads = %d (err %v), want 1: a sweep for A deleted it", heads, err)
	}
}

// TestASweepDeletesATombstoneHeadOlderThanTheCutoffAndKeepsTheRest: a head is a tombstone when its run no longer exists, and only an old one goes.
func TestASweepDeletesATombstoneHeadOlderThanTheCutoffAndKeepsTheRest(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_sweep_heads", false)
	enableFeed(t, db, schema)
	live := newIntentWorkflow(t, t.Context(), store, "sweep-live") // a real run: the trigger writes its head
	for _, h := range []struct{ run, age string }{{"gone-old", "10 days"}, {"gone-young", "1 day"}} {
		if _, err := db.Exec(`INSERT INTO workflow_change_heads (tenant_id, run_id, change_seq, changed_at) VALUES ($1, $2, 1, now() - $3::interval)`, store.tenantID, h.run, h.age); err != nil {
			t.Fatalf("seed head %s: %v", h.run, err)
		}
	}
	if _, err := db.Exec(`UPDATE workflow_change_heads SET changed_at = now() - interval '10 days' WHERE tenant_id = $1 AND run_id = $2`, store.tenantID, live); err != nil {
		t.Fatalf("age the live run's head: %v", err)
	}
	has := func(run string) bool {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM workflow_change_heads WHERE tenant_id = $1 AND run_id = $2`, store.tenantID, run).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	if !has(live) {
		t.Fatalf("PRECONDITION: the live run %s has no head: the trigger did not write it", live)
	}

	r := sweepOnce(t, store)
	if r.HeadsDeleted != 1 {
		t.Errorf("HeadsDeleted = %d, want 1 (only the old head of a run that is gone)", r.HeadsDeleted)
	}
	if has("gone-old") {
		t.Errorf("the old head of a deleted run is still present: heads are never swept")
	}
	if !has("gone-young") {
		t.Errorf("a head younger than the cutoff was deleted")
	}
	if !has(live) {
		t.Errorf("the head of a LIVE run was deleted: its change_seq would restart")
	}
}
