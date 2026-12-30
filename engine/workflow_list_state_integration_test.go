package engine

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestStateOrderListing(t *testing.T) {
	for _, backend := range registeredBackends {
		t.Run(backend.Name(), func(t *testing.T) {
			store, cleanup := backend.Setup(t)
			t.Cleanup(cleanup)
			ctx := context.Background()
			// On PostgreSQL the sort projection is a trigger that writes nothing
			// while payload_encryption_ever_enabled holds a row, and Setup's
			// cleanup does not reach that table. A mark left by an earlier test
			// in the process turns every run into "absent", ordered by random
			// run id (cleat#5012). Own the precondition; the helper restores the
			// prior state in its own t.Cleanup, registered after cleanup above,
			// so it runs first, while the connection is still open.
			pg, isPostgres := store.(*PostgresStore)
			if isPostgres {
				unmarkSortableStateForTest(t, pg.db)
			}
			const name = "list-state"
			const key = "rank.v1"
			err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: name, Version: 1, ABIVersion: 1, MinVersion: 1, WASMBytes: []byte{0}, SortableStateKeys: []string{key}})
			if err != nil {
				t.Fatal(err)
			}

			empty := publishRunAs(t, store, DefaultTenantUUID, name, "empty", map[string]string{key: ""})
			long := publishRunAs(t, store, DefaultTenantUUID, name, "long", map[string]string{key: "10", "extra": "long state"})
			last := publishRunAs(t, store, DefaultTenantUUID, name, "last", map[string]string{key: "9"})
			absent := publishRunAs(t, store, DefaultTenantUUID, name, "absent", map[string]string{"other": "value"})

			filter := WorkflowFilter{OrderState: key, DefName: name, Limit: 1, IncludeState: true}
			if ids := listIDsInOrder(t, store, WorkflowFilter{OrderState: key, OrderAsc: true, Limit: 1}); !slices.Equal(ids, []string{empty}) {
				if isPostgres {
					marked, err := pg.PayloadEncryptionEverEnabled(ctx)
					t.Fatalf("projection-only first page: %v (want [%s]; payload_encryption_ever_enabled marked=%v err=%v)", ids, empty, marked, err)
				}
				t.Fatalf("projection-only first page: %v (want [%s])", ids, empty)
			}

			for _, asc := range []bool{true, false} {
				f := filter
				f.OrderAsc = asc
				want := []string{empty, long, last, absent}
				if !asc {
					want = []string{last, long, empty, absent}
				}
				for _, id := range want {
					page, err := store.ListWorkflows(ctx, f)
					if err != nil {
						t.Fatal(err)
					}
					if len(page) != 1 || page[0].ID != id {
						t.Fatalf("asc=%v: got %v, want %q", asc, publishedIDs(page), id)
					}
					wf := page[0]
					if wf.ListSortValue == nil || wf.ListSortValue.Absent != (id == absent) || wf.StateVersion == nil {
						t.Fatalf("missing sort or state metadata on %q: %+v", id, wf)
					}
					f.After = &WorkflowListPosition{ID: id, StateSortValue: wf.ListSortValue}
				}
				if page, err := store.ListWorkflows(ctx, f); err != nil || len(page) != 0 {
					t.Fatalf("terminal page: %v %v", page, err)
				}
				if count, err := store.CountWorkflows(ctx, f); err != nil || count != 4 {
					t.Fatalf("count: %d %v", count, err)
				}
			}

			f := filter
			f.OrderAsc = true
			f.Limit = 2
			f.MaxStateBytes = len(key) + 2
			page, err := store.ListWorkflows(ctx, f)
			var budget *ListedStateTooLargeError
			if !errors.As(err, &budget) || len(page) != 0 || budget.Runs != 2 {
				t.Fatalf("budget: %v %v", page, err)
			}
			f.StateKeys = []string{key}
			f.MaxStateBytes = 2*len(key) + 2
			if ids := listIDsInOrder(t, store, f); !slices.Equal(ids, []string{empty, long}) {
				t.Fatalf("projected page: %v", ids)
			}

			f = filter
			f.ExcludeDefNames = []string{name}
			if _, err := store.ListWorkflows(ctx, f); !errors.Is(err, ErrStateKeyNotDeclared) {
				t.Fatalf("hidden declaration: %v", err)
			}
			f.ExcludeDefNames = nil
			f.OrderState = "Rank.v1"
			if _, err := store.ListWorkflows(ctx, f); !errors.Is(err, ErrStateKeyNotDeclared) {
				t.Fatalf("case-folded declaration: %v", err)
			}
		})
	}
}
