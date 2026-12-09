package engine

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// cleat#4656: ShardedStore.ListWorkflows merges per-shard pages comparing run ids as BYTES
// (workflowListOrderLess), while a shard orders them under its id column's collation. MySQL's
// varchar(255) is utf8mb4_0900_ai_ci -- case-insensitive -- so a shard puts "a5..." before
// "B0..." where the byte comparator puts "B0..." first. The merge then takes a row believing
// no shard has anything earlier, and a keyset page loses it.
//
// The fix is at creation: ShardedStore admits only the shape it mints itself (lowercase
// canonical UUID, optionally .c<step>.<12 hex>), for which every collation agrees with bytes.
// These tests drive the merge through mock shards that order the way a case-insensitive shard
// does, over every id the store accepts out of a candidate list that includes mixed-case ids.

// collatingShards makes n mock shards that remember the runs started on them and list them
// ordered by (created_at, collate(id)), applying After/Offset/Limit as the shard's SQL does.
func collatingShards(t *testing.T, n int, collate func(string) string, created time.Time) (*ShardedStore, []*mockShardStore) {
	t.Helper()
	ss, mocks := makeShardedStore(t, n)
	for _, m := range mocks {
		m := m
		var mu sync.Mutex
		var rows []WorkflowInstance
		add := func(id string) {
			mu.Lock()
			rows = append(rows, WorkflowInstance{ID: id, CreatedAt: created})
			mu.Unlock()
		}
		m.startNewRunFn = func(_ context.Context, runID, _ string, _ int, _ json.RawMessage, _, _ string, _ int) (string, bool, error) {
			add(runID)
			return runID, true, nil
		}
		m.startChildWorkflowAtomicFn = func(_ context.Context, childID, _, _, _ string, _ int, _ string, _ EventRecord, _ int) (string, error) {
			add(childID)
			return childID, nil
		}
		m.listWorkflowsFn = func(_ context.Context, f WorkflowFilter) ([]WorkflowInstance, error) {
			mu.Lock()
			out := append([]WorkflowInstance(nil), rows...)
			mu.Unlock()
			// before reports whether a is listed ahead of b in the direction asked for.
			before := func(aT time.Time, aID string, bT time.Time, bID string) bool {
				if !aT.Equal(bT) {
					if f.OrderAsc {
						return aT.Before(bT)
					}
					return aT.After(bT)
				}
				if f.OrderAsc {
					return collate(aID) < collate(bID)
				}
				return collate(aID) > collate(bID)
			}
			sort.Slice(out, func(i, j int) bool { return before(out[i].CreatedAt, out[i].ID, out[j].CreatedAt, out[j].ID) })
			if f.After != nil {
				kept := out[:0]
				for _, r := range out {
					if before(f.After.CreatedAt, f.After.ID, r.CreatedAt, r.ID) {
						kept = append(kept, r)
					}
				}
				out = kept
			}
			if f.Offset > 0 {
				if f.Offset >= len(out) {
					return nil, nil
				}
				out = out[f.Offset:]
			}
			if f.Limit > 0 && len(out) > f.Limit {
				out = out[:f.Limit]
			}
			return out, nil
		}
	}
	return ss, mocks
}

// seamCandidates returns run ids whose byte order and case-folded order differ across shards:
// mixed-case UUID-shaped ids (refused), lowercase ones (accepted), and a free-form one.
func seamCandidates() []string {
	var ids []string
	for i, p := range []string{"B0", "a1", "A2", "b3", "C4", "a5", "c6", "D7", "d8", "E9", "e0", "F1"} {
		ids = append(ids, fmt.Sprintf("%s000000-0000-4000-8000-%012x", p, i))
	}
	for i, p := range []string{"b1", "a3", "c5", "d2", "e4", "f6", "a8", "b9"} {
		ids = append(ids, fmt.Sprintf("%s000000-0000-4000-8000-%012x", p, 100+i))
	}
	return append(ids, "my-run-id")
}

func TestAShardedKeysetListingReturnsEveryAcceptedRunExactlyOnce(t *testing.T) {
	created := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	// caseFold is the MySQL utf8mb4_0900_ai_ci / SQL Server default behaviour that matters here.
	// The hyphen-ignoring model is deliberately absent: it was not measured (see the PR).
	collations := map[string]func(string) string{"caseFold": strings.ToLower}
	for name, collate := range collations {
		for _, asc := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/asc=%v", name, asc), func(t *testing.T) {
				ss, mocks := collatingShards(t, 2, collate, created)
				ctx := context.Background()

				accepted := map[string]bool{}
				var firstParent string
				for _, id := range seamCandidates() {
					if _, _, err := ss.StartNewRun(ctx, id, "def", 1, nil, "", "", 0); err == nil {
						accepted[id] = true
						if firstParent == "" && shardedRunIDShape.MatchString(id) {
							firstParent = id
						}
					}
				}
				if firstParent == "" {
					t.Fatal("no candidate conforming id was accepted")
				}
				child := firstParent + ".c1.0123456789ab"
				if _, err := ss.StartChildWorkflowAtomic(ctx, child, firstParent, "def", "{}", 1, "abandon", EventRecord{Step: 1}, 0); err != nil {
					t.Fatalf("child %q refused: %v", child, err)
				}
				accepted[child] = true

				// Vacuity guard: both shards must hold runs, or the seam is not exercised.
				for i, m := range mocks {
					if m.CallCount("StartNewRun")+m.CallCount("StartChildWorkflowAtomic") == 0 {
						t.Fatalf("shard %d holds no run: the listing does not cross a seam", i)
					}
				}

				seen := map[string]int{}
				var after *WorkflowListPosition
				for iter := 0; ; iter++ {
					if iter > 2*len(accepted)+2 {
						t.Fatalf("paging did not terminate; seen so far %v", seen)
					}
					page, err := ss.ListWorkflows(ctx, WorkflowFilter{Limit: 1, After: after, OrderAsc: asc})
					if err != nil {
						t.Fatalf("ListWorkflows: %v", err)
					}
					if len(page) == 0 {
						break
					}
					seen[page[0].ID]++
					after = &WorkflowListPosition{CreatedAt: page[0].CreatedAt, ID: page[0].ID}
				}
				var dropped, repeated []string
				for id := range accepted {
					switch seen[id] {
					case 0:
						dropped = append(dropped, id)
					case 1:
					default:
						repeated = append(repeated, id)
					}
				}
				for id := range seen {
					if !accepted[id] {
						t.Errorf("listed %q, which was never accepted", id)
					}
				}
				sort.Strings(dropped)
				sort.Strings(repeated)
				if len(dropped) > 0 || len(repeated) > 0 {
					t.Errorf("keyset paging lost or repeated runs across shards: dropped=%v repeated=%v", dropped, repeated)
				}
				if len(accepted) < 2 {
					t.Errorf("only %d runs accepted: the test would pass by refusing everything", len(accepted))
				}
			})
		}
	}
}

func TestAShardedStoreRefusesASuppliedRunIDItCannotOrder(t *testing.T) {
	const u = "0a1b2c3d-4e5f-4a6b-8c7d-0123456789ab"
	const h = "0123456789ab"
	refused := []string{
		"my-run-id", "run-1",
		strings.ToUpper(u),
		"{" + u + "}", "urn:uuid:" + u, u + "\n",
		u + ".C3." + h, u + ".c3." + strings.ToUpper(h), u + ".c3.0123456789a", u + ".c-1." + h,
		"é" + strings.Repeat("a", 35), strings.Repeat("a", 300),
	}
	// Each entry point, and how to tell whether a call reached a shard.
	type entry struct {
		name  string
		call  func(ss *ShardedStore, id string) error
		store string
	}
	ctx := context.Background()
	entries := []entry{
		{"StartNewRun", func(ss *ShardedStore, id string) error {
			_, _, err := ss.StartNewRun(ctx, id, "d", 1, nil, "", "", 0)
			return err
		}, "StartNewRun"},
		{"StartNewRunWithOptions", func(ss *ShardedStore, id string) error {
			_, _, err := ss.StartNewRunWithOptions(ctx, id, "d", 1, nil, "", "", 0, StartOptions{})
			return err
		}, "StartNewRun"},
		{"StartNewRunWithConcurrencyKey", func(ss *ShardedStore, id string) error {
			_, _, err := ss.StartNewRunWithConcurrencyKey(ctx, id, "d", 1, nil, "", "", 0, "k")
			return err
		}, "StartNewRun"},
		{"StartChildWorkflowAtomic", func(ss *ShardedStore, id string) error {
			_, err := ss.StartChildWorkflowAtomic(ctx, id, u, "d", "{}", 1, "abandon", EventRecord{Step: 1}, 0)
			return err
		}, "StartChildWorkflowAtomic"},
	}
	total := func(ms []*mockShardStore) int {
		n := 0
		for _, m := range ms {
			n += m.CallCount("StartNewRun") + m.CallCount("StartChildWorkflowAtomic")
		}
		return n
	}
	for _, e := range entries {
		for _, id := range refused {
			t.Run(fmt.Sprintf("%s/refuses/%.24q", e.name, id), func(t *testing.T) {
				ss, mocks := makeShardedStore(t, 2)
				err := e.call(ss, id)
				if !errors.Is(err, errRunIDNotShardable) {
					t.Fatalf("err = %v, want errRunIDNotShardable", err)
				}
				if n := total(mocks); n != 0 {
					t.Fatalf("a refused id reached a shard (%d calls)", n)
				}
			})
		}
	}
	// Admitted: "" (generated, and the generated id conforms), a UUID, and a child id.
	t.Run("admits/generated", func(t *testing.T) {
		ss, mocks := makeShardedStore(t, 1)
		var got string
		mocks[0].startNewRunFn = func(_ context.Context, runID, _ string, _ int, _ json.RawMessage, _, _ string, _ int) (string, bool, error) {
			got = runID
			return runID, true, nil
		}
		if _, _, err := ss.StartNewRun(ctx, "", "d", 1, nil, "", "", 0); err != nil {
			t.Fatal(err)
		}
		if !shardedRunIDShape.MatchString(got) {
			t.Fatalf("generated id %q is outside shardedRunIDShape: the guard and the minting have drifted", got)
		}
	})
	t.Run("admits/supplied", func(t *testing.T) {
		ss, mocks := makeShardedStore(t, 2)
		var got []string
		for _, m := range mocks {
			m.startNewRunFn = func(_ context.Context, runID, _ string, _ int, _ json.RawMessage, _, _ string, _ int) (string, bool, error) {
				got = append(got, runID)
				return runID, true, nil
			}
			m.startChildWorkflowAtomicFn = func(_ context.Context, childID, _, _, _ string, _ int, _ string, _ EventRecord, _ int) (string, error) {
				got = append(got, childID)
				return childID, nil
			}
		}
		if _, _, err := ss.StartNewRun(ctx, u, "d", 1, nil, "", "", 0); err != nil {
			t.Fatal(err)
		}
		if _, err := ss.StartChildWorkflowAtomic(ctx, u+".c3."+h, u, "d", "{}", 1, "abandon", EventRecord{Step: 3}, 0); err != nil {
			t.Fatal(err)
		}
		if want := []string{u, u + ".c3." + h}; strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("shards received %v, want %v", got, want)
		}
	})
}

// conformingTestRunID derives a run id in shardedRunIDShape from a seed. It is deterministic, and
// distinct seeds give distinct ids, so a test that used to name a run "open-run-3" and needs the
// same routing search gets an id the sharded store admits (cleat#4656).
func conformingTestRunID(seed string) string {
	x := fmt.Sprintf("%x", sha256.Sum256([]byte(seed))) // 64 lowercase hex
	return x[0:8] + "-" + x[8:12] + "-4" + x[12:15] + "-8" + x[15:18] + "-" + x[18:30]
}
