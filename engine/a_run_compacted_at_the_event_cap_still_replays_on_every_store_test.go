package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// cleat#5059. A run whose history outgrows DefaultMaxCompactedEvents used to have its compaction state front-truncated, and a state with its oldest events
// dropped and a retained tail cannot be replayed: the rebuilt history started at step 0 and then jumped to the tail's first stored step, which
// validateReplayStepDensity refuses before any guest code runs. Now compaction stops at the cap, so the state keeps every event and the rebuilt history is dense.
//
// This test uses only symbols that exist without the fix, so it runs against the tree before it and fails there: the unseeded arm on its truncated count, the
// seeded arm on the cleat#5050 deferral.

// capRun is a run with DefaultMaxCompactedEvents+20 recorded rows (one more when seeded) on a real store.
type capRun struct {
	id   string
	rows []EventRecord // every row appended, seed first when seeded
}

// startCapRun appends the rows of a run that has crossed the cap. A seeded run is a continuation whose first row is the carried wait-deadline seed, with a wait still
// owed (its path_len is past every row), so nothing but the cap decides what compaction does with it.
func startCapRun(ctx context.Context, t *testing.T, store WorkflowStore, name string, seeded bool) capRun {
	t.Helper()
	const D = int64(1_900_000_000_000)
	n := DefaultMaxCompactedEvents + 20
	var id string
	var shift int
	if seeded {
		wf := claimedPredecessor(t, store, name)
		next, err := store.ContinueAsNew(ctx, wf.ID, "worker-1", wf.Generation, name, 1, json.RawMessage(`{}`),
			[]EventRecord{{Step: 0, EventType: EventTypeContinueAsNew, NewInput: `{}`, WaitDeadlinesOwed: carryTestOwed(D, n+50)}}, "", nil, 0)
		if err != nil {
			t.Fatalf("ContinueAsNew: %v", err)
		}
		id, shift = next, 1 // step 0 is the seed
	} else {
		id = fmt.Sprintf("%s-%d", name, time.Now().UnixNano())
		if _, _, err := store.StartNewRun(ctx, id, "test-workflow", 1, json.RawMessage(`{}`), "", DefaultTenantUUID, 0); err != nil {
			t.Fatalf("StartNewRun: %v", err)
		}
	}
	recorded := chainEventMix(n)
	for i := range recorded {
		recorded[i].Step += shift
	}
	for i := 0; i < n; i += 500 {
		if err := store.AppendEventHistoryBatch(ctx, id, recorded[i:min(i+500, n)]); err != nil {
			t.Fatalf("AppendEventHistoryBatch steps %d..%d: %v", i+shift, min(i+500, n)-1+shift, err)
		}
	}
	rows, err := store.LoadEventHistory(ctx, id)
	if err != nil || len(rows) != n+shift {
		t.Fatalf("loaded %d rows, want %d, err=%v", len(rows), n+shift, err)
	}
	return capRun{id: id, rows: rows}
}

func TestARunCompactedAtTheEventCapStillReplaysOnEveryStore(t *testing.T) {
	const threshold = 10 // keeps threshold/2 = 5 rows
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
					run := startCapRun(ctx, t, store, "at-cap-"+name, seeded)
					if len(run.rows)-threshold/2 <= DefaultMaxCompactedEvents {
						t.Fatalf("PRECONDITION: %d rows leave %d to compact, not past the cap of %d, so the case measures nothing", len(run.rows), len(run.rows)-threshold/2, DefaultMaxCompactedEvents)
					}

					if err := CompactWorkflowHistory(ctx, store, run.id, threshold, nil); err != nil {
						t.Fatalf("CompactWorkflowHistory: %v", err)
					}
					cs, err := store.LoadCompactionState(ctx, run.id)
					if err != nil || cs == nil {
						t.Fatalf("LoadCompactionState: cs=%v err=%v", cs, err)
					}
					tail, err := store.LoadEventHistory(ctx, run.id)
					if err != nil || len(tail) == 0 {
						t.Fatalf("LoadEventHistory: %d rows, err=%v", len(tail), err)
					}
					if got := truncatedCompactedEvents(cs); got != 0 {
						t.Fatalf("the state dropped its oldest %d events: a run with a retained tail cannot replay from it", got)
					}
					if len(cs.Events) != DefaultMaxCompactedEvents {
						t.Fatalf("the state holds %d events, want the cap, %d", len(cs.Events), DefaultMaxCompactedEvents)
					}
					if cs.firstRetainedStep() != tail[0].Step || tail[0].Step != DefaultMaxCompactedEvents {
						t.Fatalf("state first retained step %d, first row's step %d, want both %d", cs.firstRetainedStep(), tail[0].Step, DefaultMaxCompactedEvents)
					}
					if seeded && (cs.Events[0].Type != eventTypeToCode[EventTypeAdminAction] || !isCarrySeed(EventTypeAdminAction, cs.Events[0].Request)) {
						t.Fatalf("the seed is not the state's first event: %+v", cs.Events[0])
					}
					e := NewEngine(nil, &mockCaller{}, WithCompactionState(cs), WithWorkflowID(run.id))
					history, _ := e.replayHistoryFor(tail)
					if err := validateReplayStepDensity(history); err != nil {
						t.Fatalf("the history the engine would replay is refused: %v", err)
					}
					if err := store.VerifyWorkflowEvents(ctx, run.id); err != nil {
						t.Fatalf("the compacted run does not verify: %v", err)
					}

					// A second pass has no room and changes nothing.
					before := len(tail)
					if err := CompactWorkflowHistory(ctx, store, run.id, threshold, nil); !errors.Is(err, ErrCompactionRefused) {
						t.Fatalf("a pass over a state at the cap returned %v, want a refusal", err)
					}
					after, err := store.LoadEventHistory(ctx, run.id)
					if err != nil || len(after) != before || after[0].Step != tail[0].Step {
						t.Fatalf("a refused pass changed the rows: %d -> %d, err=%v", before, len(after), err)
					}
				})
			}
		})
	}
}
