package engine

// cleat#4541, part (b), the pieces that are not one store's alone: the merge across shards, a position that names
// no tenant, and the window search over sealed payloads. The ordering and the walk itself, on every dialect, are
// in a_listing_orders_by_created_at_and_pages_by_a_keyset_test.go.

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
)

// Two shards on two databases, rows interleaved, so a merge that concatenated or took the wrong direction would
// differ from the right answer. The listing is walked by position in both directions and must match the globally
// correct order, run for run.
func TestAShardedListingMergesInBothDirectionsAndPagesByPosition(t *testing.T) {
	ctx := context.Background()
	sharded, newestFirst := twoShardsWithInterleavedRows(t, ctx)
	oldestFirst := reversed(newestFirst)

	t.Run("oldest first is the merged reverse", func(t *testing.T) {
		got, err := sharded.ListWorkflows(ctx, WorkflowFilter{Limit: 100, OrderBy: ListOrderCreatedAt, OrderAsc: true})
		if err != nil {
			t.Fatal(err)
		}
		assertIDs(t, got, oldestFirst,
			"an ascending merge across two shards is not the global oldest-first order: the merge compares in the "+
				"listing's direction, and a comparison that stayed descending takes the wrong row from the wrong shard")
	})

	for _, dir := range []struct {
		name string
		asc  bool
		want []string
	}{{"newest first", false, newestFirst}, {"oldest first", true, oldestFirst}} {
		dir := dir
		t.Run("a walk by position over both shards returns every run once, "+dir.name, func(t *testing.T) {
			got := walkByPosition(t, sharded, WorkflowFilter{OrderBy: ListOrderCreatedAt, OrderAsc: dir.asc}, 3)
			if !reflect.DeepEqual(got, dir.want) {
				t.Errorf("walk = %v\nwant   %v", got, dir.want)
			}
		})
	}
}

// A position is a value a caller hands back, and it names no tenant. Run through a connection that bypasses
// row-level security, so the statement is the only scope there is (the lesson of cleat#3740), tenant B holds a
// run before and after every run of tenant A, and tenant B's store is handed a position taken from tenant A's
// run. It must return B's runs after that place, and none of A's.
func TestAPositionTakenFromAnotherTenantsRunReachesNoRunOfThatTenant(t *testing.T) {
	db := testDB(t)
	t.Cleanup(func() { db.Close() })
	var bypass bool
	if err := db.QueryRow(`SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypass); err != nil || !bypass {
		t.Fatalf("this test needs a connection that BYPASSES row-level security (err=%v): the statement is its only scope there", err)
	}
	if _, err := db.Exec(`INSERT INTO admin.tenants (tenant_id, name, suspended) VALUES ($1, 'cleat-4541-b', false) ON CONFLICT (tenant_id) DO NOTHING`, stateFilterTenantB); err != nil {
		t.Fatalf("registering tenant B: %v", err)
	}
	t.Cleanup(func() {
		testutil.CleanupPostgresTestData(t, db)
		_, _ = db.Exec(`DELETE FROM admin.tenants WHERE tenant_id = $1`, stateFilterTenantB)
	})

	a := NewPostgresStore(db).WithTenant(DefaultTenantUUID)
	b := NewPostgresStore(db).WithTenant(stateFilterTenantB)
	deployFaultTestDef(t, a)
	deployFaultTestDef(t, b)
	ctx := context.Background()

	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	var aIDs, bIDs []string
	for i := 0; i < 6; i++ {
		store, tenant, key := a, DefaultTenantUUID, "pos-a-"
		ids := &aIDs
		if i%2 == 1 {
			store, tenant, key, ids = b, stateFilterTenantB, "pos-b-", &bIDs
		}
		id := publishRunAs(t, store, tenant, "test", key+string(rune('0'+i)), map[string]string{"k": "v"})
		setRunCreatedAt(t, store, id, base.Add(time.Duration(i)*time.Second))
		*ids = append(*ids, id)
	}

	// A's second run (i=2) is the position; B's runs at i=1,3,5 straddle it.
	// Read from the listing, not GetWorkflowByID: the listing orders by workflow_leases.created_at, which is the
	// value this test set, and a position has to be one the listing itself reported.
	aRuns, err := a.ListWorkflows(ctx, WorkflowFilter{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var after *WorkflowListPosition
	for _, wf := range aRuns {
		if wf.ID == aIDs[1] {
			after = &WorkflowListPosition{CreatedAt: wf.CreatedAt, ID: wf.ID}
		}
	}
	if after == nil {
		t.Fatalf("UNMEASURED: tenant A's listing did not contain its own run %s", aIDs[1])
	}

	got, err := b.ListWorkflows(ctx, WorkflowFilter{Limit: 100, OrderAsc: true, After: after})
	if err != nil {
		t.Fatal(err)
	}
	gotIDs := publishedIDs(got)
	// B's runs strictly after i=2 are i=3 and i=5.
	want := append([]string(nil), bIDs[1:]...)
	sort.Strings(want)
	if !reflect.DeepEqual(gotIDs, want) {
		t.Errorf("tenant B's page after a position taken from tenant A's run = %v, want only B's %v: the page read the other tenant's runs", gotIDs, want)
	}
}

// The window search is the sealed deployment's answer to a state filter: the N most recent runs, searched in Go,
// paged by offset over what matched. "Oldest first" and "after this position" have no meaning there that would not
// be about the window, so it refuses both by name, and the control shows it still answers without them.
func TestTheWindowSearchRefusesAnOrderAndAPositionItCannotHonour(t *testing.T) {
	db := testDB(t)
	t.Cleanup(func() { db.Close() })
	t.Cleanup(func() { testutil.CleanupPostgresTestData(t, db) })
	store := NewPostgresStore(db).WithTenant(DefaultTenantUUID)
	deployFaultTestDef(t, store)
	ctx := context.Background()
	publishRunAs(t, store, DefaultTenantUUID, "test", "win-ord-1", map[string]string{"k": "v"})

	f := WorkflowFilter{QueryState: map[string]string{"k": "v"}, Limit: 10}
	if res, err := store.SearchQueryStateWindow(ctx, f, 100); err != nil || res.Matched != 1 {
		t.Fatalf("control: the window search without an order = %+v, err %v; want the one run", res, err)
	}
	asc := f
	asc.OrderAsc = true
	if _, err := store.SearchQueryStateWindow(ctx, asc, 100); !errors.Is(err, ErrQueryStateWindowOrder) {
		t.Errorf("direction=asc: err = %v, want ErrQueryStateWindowOrder", err)
	}
	pos := f
	pos.After = &WorkflowListPosition{CreatedAt: time.Now(), ID: "x"}
	if _, err := store.SearchQueryStateWindow(ctx, pos, 100); !errors.Is(err, ErrQueryStateWindowOrder) {
		t.Errorf("a position: err = %v, want ErrQueryStateWindowOrder", err)
	}
}
