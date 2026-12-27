package engine

// cleat#4318: the candidate query keeps a run when compaction_step IS NULL OR
// compaction_step = min_step, and CompactWorkflowHistory refuses when
// events[0].Step != prev.firstRetainedStep(). Two readings of "where does this
// run's history start". This builds runs on which they can differ and checks, on
// every store, what each one does.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestTheCandidateQueryAndTheCompactionRefusalAgreeOnEveryStore(t *testing.T) {
	const threshold = 10
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx := context.Background()
			setupTestData(t, store)
			truncateAll(t, store)

			// run appends n events, compacts once, then appends 30 more so the run is
			// over the threshold again. The second append continues the numbering.
			run := func(t *testing.T, n int) string {
				t.Helper()
				id := fmt.Sprintf("agree-%d-%d", n, time.Now().UnixNano())
				if _, _, err := store.StartNewRun(ctx, id, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				all := chainEventMix(n + 30)
				appendChunks := func(evs []EventRecord) {
					for len(evs) > 0 {
						c := min(len(evs), 1000)
						if err := store.AppendEventHistoryBatch(ctx, id, evs[:c]); err != nil {
							t.Fatalf("AppendEventHistoryBatch: %v", err)
						}
						evs = evs[c:]
					}
				}
				appendChunks(all[:n])
				if err := CompactWorkflowHistory(ctx, store, id, threshold, nil); err != nil {
					t.Fatalf("first CompactWorkflowHistory: %v", err)
				}
				appendChunks(all[n:])
				return id
			}
			offered := func(t *testing.T, id string) bool {
				t.Helper()
				ids, err := store.GetCompactionCandidates(ctx, threshold, 100)
				if err != nil {
					t.Fatalf("GetCompactionCandidates: %v", err)
				}
				for _, c := range ids {
					if c == id {
						return true
					}
				}
				return false
			}
			firstRow := func(t *testing.T, id string) int {
				t.Helper()
				ev, err := store.LoadEventHistory(ctx, id)
				if err != nil || len(ev) == 0 {
					t.Fatalf("LoadEventHistory: %d rows, %v", len(ev), err)
				}
				return ev[0].Step
			}
			state := func(t *testing.T, id string) *CompactionState {
				t.Helper()
				cs, err := store.LoadCompactionState(ctx, id)
				if err != nil || cs == nil {
					t.Fatalf("LoadCompactionState = %v, %v", cs, err)
				}
				return cs
			}

			// The IS NULL arm of the query: a run nothing has compacted has a NULL
			// compaction_step, and must be offered. (A NULL column beside a non-null
			// state is not seeded: CompactHistory writes both in one statement, so the
			// store's own path cannot produce it.)
			t.Run("never-compacted", func(t *testing.T) {
				id := fmt.Sprintf("agree-never-%d", time.Now().UnixNano())
				if _, _, err := store.StartNewRun(ctx, id, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				if err := store.AppendEventHistoryBatch(ctx, id, chainEventMix(40)); err != nil {
					t.Fatalf("AppendEventHistoryBatch: %v", err)
				}
				if cs, err := store.LoadCompactionState(ctx, id); err != nil || cs != nil {
					t.Fatalf("control: a never-compacted run has state %v, %v", cs, err)
				}
				if !offered(t, id) {
					t.Fatal("a never-compacted run over the threshold is not offered (the IS NULL arm of the candidate query)")
				}
				if err := CompactWorkflowHistory(ctx, store, id, threshold, nil); err != nil {
					t.Fatalf("CompactWorkflowHistory: %v", err)
				}
				if cs, err := store.LoadCompactionState(ctx, id); err != nil || cs == nil {
					t.Fatalf("after compaction: state %v, %v", cs, err)
				}
			})

			t.Run("consistent", func(t *testing.T) {
				id := run(t, 40)
				if !offered(t, id) {
					t.Fatal("known-positive: an unedited compacted run over the threshold is not offered, so the cases below prove nothing")
				}
				if err := CompactWorkflowHistory(ctx, store, id, threshold, nil); err != nil {
					t.Fatalf("an unedited run was refused: %v", err)
				}
			})

			t.Run("column-edited", func(t *testing.T) {
				id := run(t, 40)
				if !offered(t, id) {
					t.Fatal("control: the run is not offered before the edit")
				}
				editChainState(t, store, "column", id)
				// The column now says one step more than the rows start at, so the
				// query excludes the run. Consequence, stated rather than hidden: such
				// a run is never offered again, so it is never compacted, and nothing
				// refuses or parks it. Only an outside edit makes it: compaction writes
				// the column and the state in one transaction.
				if offered(t, id) {
					t.Fatal("the query still offers a run whose compaction_step differs from its first row (or the edit matched no row)")
				}
			})

			t.Run("state-edited", func(t *testing.T) {
				id := run(t, 40)
				before := state(t, id).firstRetainedStep()
				editChainState(t, store, "state", id)
				if got := state(t, id).firstRetainedStep(); got != before+1 {
					t.Fatalf("control: first retained step %d after the edit, want %d (the edit matched no row?)", got, before+1)
				}
				// The query reads the column, which was not touched, so it still
				// offers the run; the compaction reads the state and refuses. The
				// disagreement is possible. The worker parks it on the sentinel, so it
				// is harmless to the other runs, and the run stays uncompacted for as
				// long as the state stays wrong.
				if !offered(t, id) {
					t.Fatal("the query does not offer a run whose state was edited; this case cannot reach the refusal")
				}
				err := CompactWorkflowHistory(ctx, store, id, threshold, nil)
				if !errors.Is(err, ErrCompactionRefused) {
					t.Fatalf("err = %v, want ErrCompactionRefused", err)
				}
			})

			// No outside edit at all: a run whose state a build before cleat#5059 truncated
			// at the DefaultMaxCompactedEvents cap. Query and refusal must still agree, on
			// every dialect.
			t.Run("truncated-no-edit", func(t *testing.T) {
				id := fmt.Sprintf("agree-trunc-%d", time.Now().UnixNano())
				if _, _, err := store.StartNewRun(ctx, id, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				n := DefaultMaxCompactedEvents + 20
				all := chainEventMix(n + 30)
				appendChunks := func(evs []EventRecord) {
					for len(evs) > 0 {
						c := min(len(evs), 1000)
						if err := store.AppendEventHistoryBatch(ctx, id, evs[:c]); err != nil {
							t.Fatalf("AppendEventHistoryBatch: %v", err)
						}
						evs = evs[c:]
					}
				}
				appendChunks(all[:n])
				// The first pass is written as a build before cleat#5059 wrote it: CompactWorkflowHistory no longer truncates a state, and a run compacted by an earlier
				// build still holds one.
				writeTruncatedStateAsBeforeCleat5059(ctx, t, store, id, all[:n], n-threshold/2)
				if truncatedCompactedEvents(state(t, id)) == 0 {
					t.Fatal("control: the cap was not crossed, so the state is not truncated")
				}
				if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
					t.Fatalf("a truncated compacted run does not verify: %v", err)
				}
				if got, want := state(t, id).firstRetainedStep(), firstRow(t, id); got != want {
					t.Fatalf("the loaded state's first retained step is %d but the first row is step %d", got, want)
				}
				appendChunks(all[n:])
				if !offered(t, id) {
					t.Fatal("a truncated compacted run over the threshold is not offered")
				}
				if err := CompactWorkflowHistory(ctx, store, id, threshold, nil); err != nil {
					t.Fatalf("an unedited truncated run was refused on its second compaction: %v", err)
				}
				if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
					t.Fatalf("after the second compaction: %v", err)
				}
			})
			// cleat#5059: a state at the cap, never truncated. The candidate query offers it (it counts rows past the threshold and knows nothing of the cap) and
			// the compaction refuses it by name, every time. This is the disagreement the query's own comment calls a defect (cleat#3838), pinned so the follow-up
			// that excludes such a run from GetCompactionCandidates has a test to flip.
			t.Run("at-cap-no-edit", func(t *testing.T) {
				id := fmt.Sprintf("agree-cap-%d", time.Now().UnixNano())
				if _, _, err := store.StartNewRun(ctx, id, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
					t.Fatalf("StartNewRun: %v", err)
				}
				n := DefaultMaxCompactedEvents + 20
				all := chainEventMix(n + 30)
				for i := 0; i < n+30; i += 1000 {
					if err := store.AppendEventHistoryBatch(ctx, id, all[i:min(i+1000, n+30)]); err != nil {
						t.Fatalf("AppendEventHistoryBatch: %v", err)
					}
				}
				if err := CompactWorkflowHistory(ctx, store, id, threshold, nil); err != nil {
					t.Fatalf("first CompactWorkflowHistory: %v", err)
				}
				if cs := state(t, id); truncatedCompactedEvents(cs) != 0 || len(cs.Events) != DefaultMaxCompactedEvents {
					t.Fatalf("control: the state holds %d events with %d truncated, want %d and none", len(cs.Events), truncatedCompactedEvents(cs), DefaultMaxCompactedEvents)
				}
				if got, want := state(t, id).firstRetainedStep(), firstRow(t, id); got != want {
					t.Fatalf("the loaded state's first retained step is %d but the first row is step %d", got, want)
				}
				if !offered(t, id) {
					t.Fatal("a run at the cap with rows over the threshold is not offered")
				}
				before := state(t, id)
				err := CompactWorkflowHistory(ctx, store, id, threshold, nil)
				if !errors.Is(err, ErrCompactionAtCap) || !errors.Is(err, ErrCompactionRefused) {
					t.Fatalf("err = %v, want ErrCompactionAtCap and ErrCompactionRefused", err)
				}
				if after := state(t, id); after.CompactedStep != before.CompactedStep || len(after.Events) != len(before.Events) {
					t.Fatalf("a refused pass changed the state: %d/%d events, step %d/%d", len(before.Events), len(after.Events), before.CompactedStep, after.CompactedStep)
				}
				if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
					t.Fatalf("a run at the cap does not verify: %v", err)
				}
			})
		})
	}
}
