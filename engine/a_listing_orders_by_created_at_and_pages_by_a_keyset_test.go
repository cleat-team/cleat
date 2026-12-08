package engine

// cleat#4541, part (b). A listing can be ordered oldest first (OrderAsc) and paged by a keyset position (After)
// instead of an offset. Ordering by a published state key is not offered: cleat#4647 has why.
//
// The things that have to hold, each written so that the obvious wrong implementation fails it:
//
//   - ASC is the exact reverse of DESC, ties included. Two runs share a created_at here on purpose, so an order that
//     breaks the tie the same way in both directions (id DESC under ASC) is caught;
//   - walking the whole set a page at a time by position returns every run once, in order, in BOTH directions, at one run
//     per page. That crosses the tie at every boundary, and it round-trips the timestamp through the position, which is
//     where a precision lost on one dialect (a position truncated to the millisecond) would skip or repeat a run;
//   - a run that arrives at the front while the walk is in progress changes nothing a walk by position returns, and
//     does change what a walk by offset returns. The second half is why the cursor exists, so it is asserted, not assumed;
//   - the position composes with a filter and does not move the count, which is the total of the filter;
//   - an order that is not created_at, and a position with an offset, are refused by name on every dialect.

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"
)

// setRunCreatedAt gives a run an explicit created_at. ListWorkflows orders by workflow_leases.created_at on
// PostgreSQL (cleat#3245 Phase 3 step 3 piece F) and workflow_instances.created_at on the others.
func setRunCreatedAt(t *testing.T, store WorkflowStore, id string, at time.Time) {
	t.Helper()
	var err error
	switch s := store.(type) {
	case *PostgresStore:
		_, err = s.db.Exec(`UPDATE workflow_leases SET created_at = $1 WHERE id = $2`, at, id)
	case *MySQLStore:
		_, err = s.db.Exec(`UPDATE workflow_instances SET created_at = ? WHERE id = ?`, at, id)
	case *MSSQLStore:
		_, err = s.db.Exec(`UPDATE workflow_instances SET created_at = @p1 WHERE id = @p2`, at, id)
	default:
		t.Fatalf("UNMEASURED: no way to set created_at on %T", store)
	}
	if err != nil {
		t.Fatalf("UNMEASURED: setting created_at for %s: %v", id, err)
	}
}

// walkByPosition pages the whole listing by After, size runs a page, and returns the ids in the order read.
func walkByPosition(t *testing.T, store WorkflowStore, base WorkflowFilter, size int) []string {
	t.Helper()
	var got []string
	f := base
	f.Limit = size
	for pages := 0; pages < 100; pages++ {
		page, err := store.ListWorkflows(context.Background(), f)
		if err != nil {
			t.Fatalf("ListWorkflows(page %d): %v", pages, err)
		}
		for _, wf := range page {
			got = append(got, wf.ID)
		}
		if len(page) < size {
			return got
		}
		last := page[len(page)-1]
		f.After = &WorkflowListPosition{CreatedAt: last.CreatedAt, ID: last.ID}
	}
	t.Fatalf("a walk by position did not end in 100 pages: it is not advancing")
	return nil
}

func reversed(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[len(in)-1-i] = s
	}
	return out
}

func listIDsInOrder(t *testing.T, store WorkflowStore, f WorkflowFilter) []string {
	t.Helper()
	got, err := store.ListWorkflows(context.Background(), f)
	if err != nil {
		t.Fatalf("ListWorkflows(%+v): %v", f, err)
	}
	out := make([]string, 0, len(got))
	for _, wf := range got {
		out = append(out, wf.ID)
	}
	return out
}

func TestAListingOrdersByCreatedAtBothWaysAndPagesByPosition(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()

			// Eight runs, inserted in one order and given created_at values in another, two of them identical. A
			// microsecond part that is not a multiple of a millisecond, so a position that loses precision fails.
			state := func(i int) map[string]string {
				if i%2 == 0 {
					return map[string]string{"parity": "even"}
				}
				return map[string]string{"parity": "odd"}
			}
			base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
			offsets := []time.Duration{
				5*time.Second + 123456*time.Microsecond,
				1*time.Second + 654321*time.Microsecond,
				7*time.Second + 111111*time.Microsecond,
				3*time.Second + 999999*time.Microsecond,
				3*time.Second + 999999*time.Microsecond, // the tie
				0*time.Second + 500001*time.Microsecond,
				6*time.Second + 222222*time.Microsecond,
				2*time.Second + 333333*time.Microsecond,
			}
			type run struct {
				id string
				at time.Time
			}
			var runs []run
			for i, off := range offsets {
				id := publishRun(t, store, "ord-"+string(rune('a'+i)), state(i))
				at := base.Add(off)
				setRunCreatedAt(t, store, id, at)
				runs = append(runs, run{id, at})
			}
			// The order the listing must produce: created_at, then id, both descending.
			sort.Slice(runs, func(i, j int) bool {
				if !runs[i].at.Equal(runs[j].at) {
					return runs[i].at.After(runs[j].at)
				}
				return runs[i].id > runs[j].id
			})
			newestFirst := make([]string, len(runs))
			for i, r := range runs {
				newestFirst[i] = r.id
			}
			oldestFirst := reversed(newestFirst)

			t.Run("the default order is newest first, and naming created_at changes nothing", func(t *testing.T) {
				if got := listIDsInOrder(t, store, WorkflowFilter{Limit: 100}); !reflect.DeepEqual(got, newestFirst) {
					t.Errorf("default order = %v, want %v", got, newestFirst)
				}
				if got := listIDsInOrder(t, store, WorkflowFilter{Limit: 100, OrderBy: ListOrderCreatedAt}); !reflect.DeepEqual(got, newestFirst) {
					t.Errorf("order_by=created_at = %v, want %v", got, newestFirst)
				}
			})

			t.Run("oldest first is the exact reverse, the tie included", func(t *testing.T) {
				got := listIDsInOrder(t, store, WorkflowFilter{Limit: 100, OrderBy: ListOrderCreatedAt, OrderAsc: true})
				if !reflect.DeepEqual(got, oldestFirst) {
					t.Errorf("ascending = %v, want %v: the tiebreak on id has to run the same way as created_at", got, oldestFirst)
				}
			})

			for _, dir := range []struct {
				name string
				asc  bool
				want []string
			}{{"newest first", false, newestFirst}, {"oldest first", true, oldestFirst}} {
				dir := dir
				t.Run("a walk by position at one run a page returns every run once, "+dir.name, func(t *testing.T) {
					got := walkByPosition(t, store, WorkflowFilter{OrderBy: ListOrderCreatedAt, OrderAsc: dir.asc}, 1)
					if !reflect.DeepEqual(got, dir.want) {
						t.Errorf("walk = %v\nwant   %v", got, dir.want)
					}
				})
				t.Run("a walk by position in pages of three agrees, "+dir.name, func(t *testing.T) {
					got := walkByPosition(t, store, WorkflowFilter{OrderBy: ListOrderCreatedAt, OrderAsc: dir.asc}, 3)
					if !reflect.DeepEqual(got, dir.want) {
						t.Errorf("walk = %v\nwant   %v", got, dir.want)
					}
				})
			}

			t.Run("the position composes with a filter, and the count stays the total of the filter", func(t *testing.T) {
				filter := WorkflowFilter{QueryState: map[string]string{"parity": "even"}, OrderBy: ListOrderCreatedAt}
				all := listIDsInOrder(t, store, WorkflowFilter{QueryState: filter.QueryState, Limit: 100, OrderBy: ListOrderCreatedAt})
				if len(all) != 4 {
					t.Fatalf("premise: %d even runs, want 4", len(all))
				}
				page1, err := store.ListWorkflows(ctx, WorkflowFilter{QueryState: filter.QueryState, Limit: 2, OrderBy: ListOrderCreatedAt})
				if err != nil || len(page1) != 2 {
					t.Fatalf("page 1 = %d runs, err %v", len(page1), err)
				}
				after := &WorkflowListPosition{CreatedAt: page1[1].CreatedAt, ID: page1[1].ID}
				page2 := listIDsInOrder(t, store, WorkflowFilter{QueryState: filter.QueryState, Limit: 2, OrderBy: ListOrderCreatedAt, After: after})
				if !reflect.DeepEqual(page2, all[2:]) {
					t.Errorf("page after the position = %v, want %v", page2, all[2:])
				}
				count, err := store.CountWorkflows(ctx, WorkflowFilter{QueryState: filter.QueryState, After: after})
				if err != nil || count != 4 {
					t.Errorf("CountWorkflows with a position = %d (err %v), want 4: the total of the filter does not shrink as pages go by", count, err)
				}
			})

			t.Run("a run arriving at the front moves a walk by offset and not a walk by position", func(t *testing.T) {
				first, err := store.ListWorkflows(ctx, WorkflowFilter{Limit: 3})
				if err != nil || len(first) != 3 {
					t.Fatalf("first page = %d runs, err %v", len(first), err)
				}
				byOffsetBefore := listIDsInOrder(t, store, WorkflowFilter{Limit: 3, Offset: 3})
				after := &WorkflowListPosition{CreatedAt: first[2].CreatedAt, ID: first[2].ID}
				byPositionBefore := listIDsInOrder(t, store, WorkflowFilter{Limit: 3, After: after})
				if !reflect.DeepEqual(byOffsetBefore, byPositionBefore) {
					t.Fatalf("premise: the two second pages differ before anything arrives: %v vs %v", byOffsetBefore, byPositionBefore)
				}

				newest := publishRun(t, store, "ord-arrives", map[string]string{"parity": "new"})
				setRunCreatedAt(t, store, newest, time.Now().UTC().Add(-time.Minute))

				byOffsetAfter := listIDsInOrder(t, store, WorkflowFilter{Limit: 3, Offset: 3})
				byPositionAfter := listIDsInOrder(t, store, WorkflowFilter{Limit: 3, After: after})
				if !reflect.DeepEqual(byPositionAfter, byPositionBefore) {
					t.Errorf("the page after the position changed when a run arrived at the front: %v, was %v", byPositionAfter, byPositionBefore)
				}
				if reflect.DeepEqual(byOffsetAfter, byOffsetBefore) {
					t.Errorf("the offset page did not move when a run arrived at the front (%v): the premise of this test, and of the cursor, is that it does", byOffsetAfter)
				}
			})

			t.Run("an order that is not created_at is refused by name, and so is a position with an offset", func(t *testing.T) {
				_, err := store.ListWorkflows(ctx, WorkflowFilter{OrderBy: "state.status", Limit: 10})
				if !errors.Is(err, ErrListOrderUnsupported) {
					t.Errorf("order_by a state key: err = %v, want ErrListOrderUnsupported", err)
				}
				_, err = store.ListWorkflows(ctx, WorkflowFilter{OrderBy: "id", Limit: 10})
				if !errors.Is(err, ErrListOrderUnsupported) {
					t.Errorf("order_by id: err = %v, want ErrListOrderUnsupported", err)
				}
				_, err = store.ListWorkflows(ctx, WorkflowFilter{Limit: 10, Offset: 2, After: &WorkflowListPosition{CreatedAt: time.Now(), ID: "x"}})
				if !errors.Is(err, ErrListCursorWithOffset) {
					t.Errorf("a position with an offset: err = %v, want ErrListCursorWithOffset", err)
				}
			})
		})
	}
}
