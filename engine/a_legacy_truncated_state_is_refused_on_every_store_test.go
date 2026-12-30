package engine

import (
	"context"
	"errors"
	"testing"
	"time"
)

// cleat#5059. A run an earlier build compacted past the cap holds a front-truncated state. Loaded back from each store, its history is continuous from the first retained
// step, and a replay of it is refused by name before any guest code runs: the oldest calls' results exist nowhere, so a replay cannot hand them to the guest.
func TestALegacyTruncatedStateIsRefusedByNameOnEveryStore(t *testing.T) {
	const threshold = 10
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			for _, seeded := range []bool{false, true} {
				name := map[bool]string{false: "unseeded", true: "seeded"}[seeded]
				t.Run(name, func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
					defer cancel()
					setupTestData(t, store)
					truncateAll(t, store)
					run := startCapRun(ctx, t, store, "legacy-"+name, seeded)
					want := writeTruncatedStateAsBeforeCleat5059(ctx, t, store, run.id, run.rows, len(run.rows)-threshold/2)

					cs, err := store.LoadCompactionState(ctx, run.id)
					if err != nil || cs == nil {
						t.Fatalf("LoadCompactionState: cs=%v err=%v", cs, err)
					}
					tail, err := store.LoadEventHistory(ctx, run.id)
					if err != nil || len(tail) != threshold/2 {
						t.Fatalf("LoadEventHistory: %d rows, want %d, err=%v", len(tail), threshold/2, err)
					}
					dropped := truncatedCompactedEvents(cs)
					if dropped == 0 || dropped != truncatedCompactedEvents(want) {
						t.Fatalf("the loaded state dropped %d events, the written one %d", dropped, truncatedCompactedEvents(want))
					}
					history := buildFullHistoryFromCompaction(tail, cs)
					for i := range history {
						if history[i].Step != dropped+i {
							t.Fatalf("history[%d] carries step %d, want %d: the rebuilt history is not continuous from the first retained step", i, history[i].Step, dropped+i)
						}
					}
					if history[len(cs.Events)].Step != tail[0].Step {
						t.Fatalf("the first retained row carries step %d, the loaded row's step is %d", history[len(cs.Events)].Step, tail[0].Step)
					}
					if err := validateReplayHistory(history, cs); !errors.Is(err, errReplayHistoryTruncated) {
						t.Fatalf("a replay of the truncated state returned %v, want errReplayHistoryTruncated", err)
					}
				})
			}
		})
	}
}
