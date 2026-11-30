package engine

// cleat#4548. The start response now carries the run's `created_at`, read back with GetWorkflowByID right after
// StartNewRun. An app that uses the run as its record orders its own requests by that value and expects the listing,
// which orders by created_at, to agree with it. On PostgreSQL the two reads touch different tables for the column
// (GetWorkflowByID and the listing both select workflow_leases.created_at, not workflow_instances'), so "they
// agree" is something to establish on each dialect and not to assume.
//
// Held to here, on every registered backend:
//
//   - the created_at GetWorkflowByID returns for a run is the one the listing returns for it, to the nanosecond;
//   - sorted by that value (and the id as the tiebreak) descending, a handful of runs started one after another
//     come out in the listing's own order, which is the property an app ordering by the start response depends on;
//   - the status a fresh run reads back is the one the listing shows for it.

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"testing"
)

func TestARunsCreatedAtIsTheSameValueWhetherReadSinglyOrListed(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			setupTestData(t, store)
			truncateAll(t, store)
			ctx := context.Background()

			var ids []string
			for i := 0; i < 6; i++ {
				id, existed, err := store.StartNewRun(ctx, "", "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0)
				if err != nil || existed {
					t.Fatalf("StartNewRun %d = %q, existed=%v, err=%v", i, id, existed, err)
				}
				ids = append(ids, id)
			}

			single := map[string]*WorkflowInstance{}
			for _, id := range ids {
				wf, err := store.GetWorkflowByID(ctx, id)
				if err != nil || wf == nil {
					t.Fatalf("GetWorkflowByID(%s) = %v, %v", id, wf, err)
				}
				if wf.CreatedAt.IsZero() || wf.Status == "" {
					t.Fatalf("a freshly started run reads back created_at=%v status=%q: the start response would carry nothing", wf.CreatedAt, wf.Status)
				}
				single[id] = wf
			}

			listed, err := store.ListWorkflows(ctx, WorkflowFilter{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			if len(listed) != len(ids) {
				t.Fatalf("listed %d runs, started %d", len(listed), len(ids))
			}
			for _, l := range listed {
				s := single[l.ID]
				if s == nil {
					t.Fatalf("the listing returned %s, which was not started here", l.ID)
				}
				if !l.CreatedAt.Equal(s.CreatedAt) {
					t.Errorf("run %s: the listing says created_at %s, GetWorkflowByID says %s: a start response built from the second would disagree with the order the first sorts by",
						l.ID, l.CreatedAt.Format("2006-01-02T15:04:05.999999999Z07:00"), s.CreatedAt.Format("2006-01-02T15:04:05.999999999Z07:00"))
				}
				if l.Status != s.Status {
					t.Errorf("run %s: the listing says status %q, GetWorkflowByID says %q", l.ID, l.Status, s.Status)
				}
			}

			byStartResponse := append([]string(nil), ids...)
			sort.Slice(byStartResponse, func(i, j int) bool {
				a, b := single[byStartResponse[i]], single[byStartResponse[j]]
				if !a.CreatedAt.Equal(b.CreatedAt) {
					return a.CreatedAt.After(b.CreatedAt)
				}
				return a.ID > b.ID
			})
			var byList []string
			for _, l := range listed {
				byList = append(byList, l.ID)
			}
			if !reflect.DeepEqual(byStartResponse, byList) {
				t.Errorf("ordering the runs by the created_at a start would carry gives\n  %v\nbut the listing orders them\n  %v", byStartResponse, byList)
			}
		})
	}
}
