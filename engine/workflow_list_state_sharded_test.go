package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

func TestStateOrderSharded(t *testing.T) {
	ctx := context.Background()
	const def = "shard-state"
	const same = "00000000-0000-0000-0000-000000000001"
	const absent = "00000000-0000-0000-0000-000000000002"
	var stores []WorkflowStore
	for _, name := range []string{"a", "b"} {
		db := testutil.SuiteTestDB(t, "stateorder"+name)
		store := NewPostgresStore(db)
		stores = append(stores, store)
		if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: def, Version: 1, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"}}); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{same, absent} {
			if _, _, err := store.StartNewRun(ctx, id, def, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
				t.Fatal(err)
			}
		}
		state := `{"rank":"present"}`
		if name == "b" {
			state = `{"rank":"present","extra":"` + strings.Repeat("x", 150) + `"}`
		}
		if _, err := db.Exec(`UPDATE workflow_payloads SET query_state=$1 WHERE id=$2`, state, same); err != nil {
			t.Fatal(err)
		}
		if err := store.checkStateOrderCatalog(ctx, name); !errors.Is(err, ErrStateOrderShardNotEligible) {
			t.Fatalf("default collation: %v", err)
		}
		if _, err := db.Exec(`ALTER TABLE workflow_instances ALTER COLUMN id TYPE text COLLATE "C";
   ALTER TABLE workflow_state_sort ALTER COLUMN run_id TYPE text COLLATE "POSIX"`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`ALTER TABLE workflow_instances ADD CONSTRAINT workflow_instances_id_shape_v1 CHECK (id <> '')`); err != nil {
			t.Fatal(err)
		}
		if err := store.checkStateOrderCatalog(ctx, name); !errors.Is(err, ErrStateOrderShardNotEligible) || !strings.Contains(err.Error(), "DROP CONSTRAINT") {
			t.Fatalf("weaker constraint: %v", err)
		}
		if _, err := db.Exec(`ALTER TABLE workflow_instances DROP CONSTRAINT workflow_instances_id_shape_v1;
   ALTER TABLE workflow_instances ADD CONSTRAINT workflow_instances_id_shape_v1 ` + stateOrderIDConstraint + ` NOT VALID`); err != nil {
			t.Fatal(err)
		}
		if err := store.checkStateOrderCatalog(ctx, name); !errors.Is(err, ErrStateOrderShardNotEligible) || !strings.Contains(err.Error(), "has an unvalidated") {
			t.Fatalf("unvalidated constraint: %v", err)
		}
		if _, err := db.Exec(`ALTER TABLE workflow_instances VALIDATE CONSTRAINT workflow_instances_id_shape_v1`); err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.StartNewRun(ctx, "A0000000-0000-0000-0000-000000000003", def, 1, []byte("{}"), "", DefaultTenantUUID, 0); err == nil {
			t.Fatal("canonical CHECK admitted uppercase ID")
		}
	}
	sh, err := NewShardedStore([]ShardConfig{{Name: "a"}, {Name: "b"}}, stores, []func() error{func() error { return nil }, func() error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	for _, asc := range []bool{true, false} {
		t.Run(fmt.Sprint(asc), func(t *testing.T) {
			f := WorkflowFilter{OrderState: "rank", OrderAsc: asc, Limit: 1, DefName: def, Status: "ready"}
			names := []string{"b", "a"}
			if asc {
				names = []string{"a", "b"}
			}
			for _, id := range []string{same, absent} {
				for _, name := range names {
					page, err := sh.ListWorkflows(ctx, f)
					if err != nil {
						t.Fatal(err)
					}
					if len(page) != 1 || page[0].ID != id || page[0].ListShard != name || page[0].ListSortValue.Absent != (id == absent) {
						t.Fatalf("page %+v, want %s/%s", page, name, id)
					}
					f.After = &WorkflowListPosition{ID: id, Shard: name, StateSortValue: page[0].ListSortValue}
				}
			}
			if page, err := sh.ListWorkflows(ctx, f); len(page) != 0 || err != nil {
				t.Fatalf("terminal page: %+v %v", page, err)
			}
		})
	}
	f := WorkflowFilter{OrderState: "rank", OrderAsc: true, Limit: 1, IncludeState: true, MaxStateBytes: 20}
	page, err := sh.ListWorkflows(ctx, f)
	if err != nil || len(page) != 1 || page[0].ListShard != "a" {
		t.Fatalf("losing shard was charged: %+v %v", page, err)
	}
	f.Limit = 2
	f.MaxStateBytes = 170 // Each winner fits on its own, and together they use 177 bytes.
	if _, err := sh.ListWorkflows(ctx, f); !errors.As(err, new(*ListedStateTooLargeError)) {
		t.Fatalf("global budget: %v", err)
	}

	// A declaration on only one shard still selects both shards' absent runs.
	if err := stores[0].DeployWorkflowDef(ctx, &WorkflowDef{Name: "one-shard", Version: 1, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{"union"}}); err != nil {
		t.Fatal(err)
	}
	if ids := listIDsInOrder(t, sh, WorkflowFilter{OrderState: "union"}); !slices.Equal(ids, []string{absent, absent, same, same}) {
		t.Fatalf("union listing: %v", ids)
	}
	pg := stores[0].(*PostgresStore)
	if _, err := pg.db.Exec(`ALTER TABLE workflow_instances DROP CONSTRAINT workflow_instances_id_shape_v1`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"B0000000-0000-0000-0000-000000000003", "a0000000-0000-0000-0000-000000000003"} {
		if _, _, err := pg.StartNewRun(ctx, id, def, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.db.Exec(`UPDATE workflow_payloads SET query_state='{"rank":"present"}' WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	if page, err := sh.ListWorkflows(ctx, WorkflowFilter{OrderState: "rank", OrderAsc: true, Limit: 1}); !errors.Is(err, ErrStateOrderShardNotEligible) || !strings.Contains(err.Error(), "is missing") || len(page) != 0 {
		t.Fatalf("missing constraint on populated shard: page=%+v err=%v", page, err)
	}
	if _, err := pg.db.Exec(`DELETE FROM workflow_instances WHERE id IN ('B0000000-0000-0000-0000-000000000003', 'a0000000-0000-0000-0000-000000000003');
		ALTER TABLE workflow_instances ADD CONSTRAINT workflow_instances_id_shape_v1 ` + stateOrderIDConstraint); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.db.Exec(`CREATE COLLATION order_numeric (provider=icu, locale='en-u-kn-true');
        ALTER TABLE workflow_instances ALTER COLUMN id TYPE text COLLATE order_numeric;
        ALTER TABLE workflow_state_sort ALTER COLUMN run_id TYPE text COLLATE order_numeric`); err != nil {
		t.Fatal(err)
	}
	for _, step := range []int{2, 10, 11} {
		id := fmt.Sprintf("00000000-0000-0000-0000-000000000001.c%d.123456789abc", step)
		if _, _, err := pg.StartNewRun(ctx, id, def, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := pg.db.Exec(`UPDATE workflow_payloads SET query_state='{"rank":"present"}' WHERE id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	other := stores[1].(*PostgresStore)
	step10 := same + ".c10.123456789abc"
	if _, _, err := other.StartNewRun(ctx, step10, def, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := other.db.Exec(`UPDATE workflow_payloads SET query_state='{"rank":"present"}' WHERE id=$1`, step10); err != nil {
		t.Fatal(err)
	}
	filter := WorkflowFilter{OrderState: "rank", OrderAsc: true, Limit: 1, IDPrefix: same + ".c"}
	if page, err := sh.ListWorkflows(ctx, filter); !errors.Is(err, ErrStateOrderShardNotEligible) || !strings.Contains(err.Error(), "order_numeric") || len(page) != 0 {
		t.Fatalf("numeric collation: page=%+v err=%v", page, err)
	}

	// Single-store keysets use the column's native order, even for an ICU
	// collation that orders otherwise byte-identical prefixes numerically.
	prefix := same + ".c"
	for _, absent := range []bool{false, true} {
		if absent {
			if _, err := pg.db.Exec(`UPDATE workflow_payloads SET query_state='{}' WHERE id LIKE $1`, prefix+"%"); err != nil {
				t.Fatal(err)
			}
		}
		filter := WorkflowFilter{OrderState: "rank", OrderAsc: true, Limit: 1, IDPrefix: prefix}
		for _, step := range []int{2, 10, 11} {
			page, err := pg.ListWorkflows(ctx, filter)
			id := fmt.Sprintf("%s%d.123456789abc", prefix, step)
			if err != nil || len(page) != 1 || page[0].ID != id || page[0].ListSortValue.Absent != absent {
				t.Fatalf("numeric single-store page: %+v %v, want %q (absent=%t)", page, err, id, absent)
			}
			filter.After = &WorkflowListPosition{ID: id, StateSortValue: page[0].ListSortValue}
		}
	}

}

// Interpose at transaction start to change the database after the preceding
// statement has closed, using the same coordinator as the production stores.
func TestStateOrderStatementRaces(t *testing.T) {
	ctx := context.Background()
	for index, test := range []string{"refill", "reselect", "exhausted", "seal during reselection"} {
		t.Run(test, func(t *testing.T) {
			db := testutil.SuiteTestDB(t, fmt.Sprintf("stateorderrace%d", index))
			pg := NewPostgresStore(db)
			const name = "state-order-race"
			if err := pg.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{"rank"}}); err != nil {
				t.Fatal(err)
			}
			for i, id := range []string{"a", "b", "c", "d"} {
				if _, _, err := pg.StartNewRun(ctx, id, name, 1, []byte("{}"), "", DefaultTenantUUID, 0); err != nil {
					t.Fatal(err)
				}
				if i < 3 && test != "refill" || i == 0 {
					if _, err := db.Exec(`UPDATE workflow_payloads SET query_state=jsonb_build_object('rank', $1::text) WHERE id=$1`, id); err != nil {
						t.Fatal(err)
					}
				}
			}
			f := WorkflowFilter{OrderState: "rank", OrderAsc: true, Limit: 1, DefName: name}
			oversized := strings.Repeat("x", 2048)
			if test == "refill" {
				f.Limit = 2
				f.IncludeState = true
				// Charge the moved run once. Charging its discarded absent
				// candidate as well would exceed this exact page budget.
				f.MaxStateBytes = len("oversized") + len(oversized) + len("extra") + len("b")
				if _, err := db.Exec(`UPDATE workflow_payloads SET query_state='{"extra":"b"}' WHERE id='b'`); err != nil {
					t.Fatal(err)
				}
			}
			checks := 0
			f.AfterStateOrderRead = func(ctx context.Context) error {
				checks++
				marked, err := pg.PayloadEncryptionEverEnabled(ctx)
				if marked {
					return ErrStateOrderUnavailableUnderEncryption
				}
				return err
			}
			source := pg.stateListing()
			begin := source.begin
			statements := 0
			source.begin = func(ctx context.Context) (*sql.Tx, error) {
				statements++
				if test == "refill" && statements == 2 {
					if _, err := db.Exec(`UPDATE workflow_payloads SET query_state=jsonb_build_object('oversized', $1::text) WHERE id='a'`, oversized); err != nil {
						return nil, err
					}
				}
				if statements == 2 && test != "refill" || test == "exhausted" && statements%2 == 0 {
					id := string(rune('a' + statements/2 - 1))
					if _, err := db.Exec(`DELETE FROM workflow_instances WHERE id=$1`, id); err != nil {
						return nil, err
					}
					if test == "seal during reselection" {
						if err := pg.MarkPayloadEncryptionEnabled(ctx); err != nil {
							return nil, err
						}
					}
				}
				return begin(ctx)
			}
			page, err := listStatePage(ctx, f, []stateListing{source})
			switch test {
			case "refill":
				if err != nil || len(page) != 2 || page[0].ID != "a" || page[1].ID != "b" || page[0].ListSortValue.Absent || page[0].State["oversized"] != oversized || page[1].State["extra"] != "b" || checks != 1 {
					t.Fatalf("refilled page: %+v, checks=%d, %v", page, checks, err)
				}

			case "reselect":
				if err != nil || len(page) != 1 || page[0].ID != "b" || checks != 1 {
					t.Fatalf("reselected page: %+v, checks=%d, %v", page, checks, err)
				}
			case "exhausted":
				if !errors.Is(err, ErrListReselectExhausted) || len(page) != 0 || statements != 6 {
					t.Fatalf("exhaustion: %+v, statements=%d, %v", page, statements, err)
				}
			case "seal during reselection":
				if !errors.Is(err, ErrStateOrderUnavailableUnderEncryption) || len(page) != 0 || checks != 1 {
					t.Fatalf("marker fence: %+v, checks=%d, %v", page, checks, err)
				}
			}
		})
	}
}

type stateOrderResolverStub struct {
	stubWorkflowStore
	err error
}

func (s *stateOrderResolverStub) ResolveStateOrder(context.Context, WorkflowFilter, string) error {
	return s.err
}

func TestStateOrderShardedResolverPropagatesFailures(t *testing.T) {
	failure := errors.New("definition catalog unavailable")
	for _, first := range []error{nil, ErrStateKeyNotDeclared} {
		sh, err := NewShardedStore([]ShardConfig{{Name: "a"}, {Name: "b"}}, []WorkflowStore{&stateOrderResolverStub{err: first}, &stateOrderResolverStub{err: failure}}, []func() error{func() error { return nil }, func() error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		if err := sh.ResolveStateOrder(context.Background(), WorkflowFilter{}, "rank"); !errors.Is(err, failure) {
			t.Fatalf("first result %v, got %v, want %v", first, err, failure)
		}
	}
}

func TestStateOrderShardedRequiresDistinctNames(t *testing.T) {
	for _, name := range []string{"", "a"} {
		sh, err := NewShardedStore([]ShardConfig{{Name: name}, {Name: "a"}}, []WorkflowStore{&PostgresStore{}, &PostgresStore{}}, []func() error{func() error { return nil }, func() error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		names, err := sh.ActiveStateOrderShardNames(context.Background())
		if len(names) != 0 || !errors.Is(err, ErrStateOrderShardNotEligible) || !strings.Contains(err.Error(), "nonempty and unique") {
			t.Fatalf("names=%v error=%v", names, err)
		}
	}
}
