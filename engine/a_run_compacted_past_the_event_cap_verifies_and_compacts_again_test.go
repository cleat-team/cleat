package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// cleat#4838 (a state truncated by a build before cleat#5059): past DefaultMaxCompactedEvents a state's CompactedStep is less
// than the first retained step (TruncatedCount carries the difference). MySQL's
// loader replaced CompactedStep with the compaction_step column, which held
// the first retained step, so firstRetainedStep() read past the first row and
// both VerifyWorkflowEvents and the next CompactWorkflowHistory refused the run.
func TestARunCompactedPastTheEventCapVerifiesAndCompactsAgainOnEveryStore(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			setupTestData(t, store)
			truncateAll(t, store)
			started := time.Now()

			id := fmt.Sprintf("past-cap-%d", time.Now().UnixNano())
			if _, _, err := store.StartNewRun(ctx, id, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
				t.Fatalf("StartNewRun: %v", err)
			}
			const threshold = 10 // keeps threshold/2 = 5 rows
			n := DefaultMaxCompactedEvents + 20
			recorded := chainEventMix(n + 20)
			appendRange := func(from, to int) {
				t.Helper()
				for i := from; i < to; i += 500 {
					end := min(i+500, to)
					if err := store.AppendEventHistoryBatch(ctx, id, recorded[i:end]); err != nil {
						t.Fatalf("AppendEventHistoryBatch steps %d..%d: %v", i, end-1, err)
					}
				}
			}

			appendRange(0, n)
			appended := time.Since(started)

			// The first pass is written as a build before cleat#5059 wrote it: CompactWorkflowHistory no longer truncates a state, and a run compacted by an earlier
			// build still holds one. The second pass is the real one, over that state (it still compacts).
			writeTruncatedStateAsBeforeCleat5059(ctx, t, store, id, recorded[:n], n-threshold/2)
			rows, err := store.LoadEventHistory(ctx, id)
			if err != nil {
				t.Fatalf("load event history after compaction 1: %v", err)
			}
			if len(rows) == 0 {
				t.Fatalf("compaction 1 left no rows; want %d", threshold/2)
			}
			if rows[0].Step != n-threshold/2 {
				t.Fatalf("compaction 1 left its boundary at step %d, want %d (the threshold arithmetic moved)", rows[0].Step, n-threshold/2)
			}
			cs, err := store.LoadCompactionState(ctx, id)
			if err != nil || cs == nil {
				t.Fatalf("load compaction state: cs=%v err=%v", cs, err)
			}
			if got := truncatedCompactedEvents(cs); got != 15 {
				t.Fatalf("truncated=%d, want 15: the run did not cross DefaultMaxCompactedEvents, so this test measures nothing", got)
			}
			// t.Errorf from here, so the run continues to the verifier's own message.
			if cs.CompactedStep != DefaultMaxCompactedEvents {
				t.Errorf("loaded CompactedStep=%d, want %d", cs.CompactedStep, DefaultMaxCompactedEvents)
			}
			if len(cs.Events) != DefaultMaxCompactedEvents {
				t.Errorf("state holds %d events, want %d", len(cs.Events), DefaultMaxCompactedEvents)
			}
			if cs.firstRetainedStep() != rows[0].Step {
				t.Errorf("loaded CompactedStep=%d truncated=%d firstRetainedStep=%d; the first row is step %d",
					cs.CompactedStep, truncatedCompactedEvents(cs), cs.firstRetainedStep(), rows[0].Step)
			}
			if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
				t.Errorf("past the cap the run does not verify: %v", err)
			}

			appendRange(n, n+20)
			ids, err := store.GetCompactionCandidates(ctx, threshold, 50)
			if err != nil {
				t.Fatalf("GetCompactionCandidates: %v", err)
			}
			found := false
			for _, c := range ids {
				found = found || c == id
			}
			if !found {
				t.Errorf("a run with %d retained rows over a threshold of %d is not a compaction candidate", len(rows)+20, threshold)
			}

			if err := CompactWorkflowHistory(ctx, store, id, threshold, nil); err != nil {
				t.Fatalf("second compaction: %v", err)
			}
			cs2, err := store.LoadCompactionState(ctx, id)
			if err != nil || cs2 == nil {
				t.Fatalf("load compaction state after compaction 2: cs=%v err=%v", cs2, err)
			}
			rows2, err := store.LoadEventHistory(ctx, id)
			if err != nil || len(rows2) == 0 {
				t.Fatalf("load event history after compaction 2: %d rows, err=%v", len(rows2), err)
			}
			if got := truncatedCompactedEvents(cs2); got != 35 {
				t.Errorf("after compaction 2 truncated=%d, want 35", got)
			}
			if cs2.firstRetainedStep() != n+20-threshold/2 || cs2.firstRetainedStep() != rows2[0].Step {
				t.Errorf("after compaction 2 firstRetainedStep=%d, want %d, the first row's step (%d)", cs2.firstRetainedStep(), n+20-threshold/2, rows2[0].Step)
			}
			if err := store.VerifyWorkflowEvents(ctx, id); err != nil {
				t.Errorf("after compaction 2 the run does not verify: %v", err)
			}
			t.Logf("%s: append %v, total %v", backend.Name(), appended, time.Since(started))
		})
	}
}
