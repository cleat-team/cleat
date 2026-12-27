package engine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// cleat#5050, on every dialect. The carried deadline is written into the SUCCESSOR's own history by the store's ContinueAsNew, in the transaction that
// creates it, so a successor that starts long after its predecessor's history is gone still has it, and compaction does not truncate it away before the
// wait it is for has made its first claim.

func carryTestOwed(deadline int64, pathLen int) string {
	e := waitTestEntry(deadline)
	e.PathLen = pathLen
	b, _ := json.Marshal(waitDeadlineCarry{V: 1, Waits: []carriedWait{e}})
	return string(b)
}

func claimedPredecessor(t *testing.T, store WorkflowStore, name string) *WorkflowInstance {
	t.Helper()
	deployAndStart(t, store, name)
	wf, err := store.ClaimWorkflow(context.Background(), "worker-1")
	if err != nil || wf == nil {
		t.Fatalf("ClaimWorkflow: wf=%v err=%v", wf, err)
	}
	return wf
}

func TestACarriedWaitDeadlineIsTheSuccessorsOwnHistory(t *testing.T) {
	const D = int64(1_900_000_000_000)
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			truncateAll(t, store)
			ctx := context.Background()

			// Steps 1-2: the event cap's continuation hands its owed list to the successor's step 0.
			wf := claimedPredecessor(t, store, "carry-seed")
			owed := carryTestOwed(D, 0)
			newEvents := []EventRecord{
				{Step: 0, EventType: EventTypePluginCall, PluginName: "webhook-ingest", PluginFunc: "await_webhook", PluginInput: "{}", PluginOutput: `{"found":false}`, WaitDeadlineMs: 0},
				{Step: 1, EventType: EventTypeContinueAsNew, NewInput: `{}`, WaitDeadlinesOwed: owed},
			}
			next, err := store.ContinueAsNew(ctx, wf.ID, "worker-1", wf.Generation, "carry-seed", 1, json.RawMessage(`{}`), newEvents, "", nil, 0)
			if err != nil {
				t.Fatalf("ContinueAsNew: %v", err)
			}
			hist, err := store.LoadEventHistory(ctx, next)
			if err != nil {
				t.Fatalf("LoadEventHistory(successor): %v", err)
			}
			if len(hist) != 1 || hist[0].Step != 0 || hist[0].EventType != EventTypeAdminAction {
				t.Fatalf("the successor's history = %+v, want exactly the seed row at step 0", hist)
			}
			waits := carriedWaitsFrom(hist)
			if len(waits) != 1 || waits[0].DeadlineMs != D || waits[0].Function != "await_webhook" {
				t.Fatalf("the seed read back from the store = %+v, want the owed entry with deadline %d", waits, D)
			}
			if err := store.VerifyWorkflowEvents(ctx, next); err != nil {
				t.Fatalf("the successor's chain does not verify: %v", err)
			}
			// The predecessor's own continue_as_new record carries the owed list through the payload round trip.
			pred, err := store.LoadEventHistory(ctx, wf.ID)
			if err != nil || len(pred) != 2 || pred[1].WaitDeadlinesOwed != owed {
				t.Fatalf("predecessor history = %+v err=%v, want the continue_as_new to keep WaitDeadlinesOwed", pred, err)
			}

			// Step 5 (the child-start-first row, T8): the guest's first writers in a seeded successor land at step 1, beside the seed at step 0. The child
			// start is the writer that bypasses recordEvent (children.go), and the write-ahead intent is the other; both write at the session's stepCount,
			// which is 1 once the seed is consumed. Driven here as the store sees them: a child start at step 1 and an event at step 2, over the seed.
			if err := store.DeployWorkflowDef(ctx, &WorkflowDef{Name: "carry-child", Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1}); err != nil {
				t.Fatalf("DeployWorkflowDef(child): %v", err)
			}
			childEvent := EventRecord{Step: 1, EventType: EventTypeChildWorkflow, ChildName: "carry-child", ChildInput: `{}`, ParentWorkflowID: next, ParentClosePolicy: "ABANDON", TimestampMs: time.Now().UnixMilli()}
			if _, err := store.StartChildWorkflowAtomic(ctx, "", next, "carry-child", `{}`, 1, "ABANDON", childEvent, 0); err != nil {
				t.Fatalf("a child start at step 1 over the seed: %v", err)
			}
			if err := store.AppendEventHistory(ctx, next, EventRecord{Step: 2, EventType: EventTypeCall, Service: "svc", Op: "op", Request: `{}`, Response: `{}`, TimestampMs: time.Now().UnixMilli()}); err != nil {
				t.Fatalf("an event at step 2 over the seed: %v", err)
			}
			if h, err := store.LoadEventHistory(ctx, next); err != nil || len(h) != 3 || h[0].EventType != EventTypeAdminAction || h[1].EventType != EventTypeChildWorkflow {
				t.Fatalf("the successor's history after the guest's first writers = %+v err=%v, want [seed, child_workflow, call]", h, err)
			}
			if err := store.VerifyWorkflowEvents(ctx, next); err != nil {
				t.Fatalf("the chain across the seed and the guest's first writers does not verify: %v", err)
			}

			// Step 3: the crash window. The continuation was persisted by an earlier attempt, so it is in the history the worker loaded and
			// not in the segment's new events; the record reaches the seed builder through the context, with no read.
			truncateAll(t, store) // the next claim must be a fresh predecessor, not the ready successor above
			wf = claimedPredecessor(t, store, "carry-crash")
			cont := EventRecord{Step: 0, EventType: EventTypeContinueAsNew, NewInput: `{}`, WaitDeadlinesOwed: owed}
			if err := store.AppendEventHistory(ctx, wf.ID, cont); err != nil {
				t.Fatalf("AppendEventHistory(continuation): %v", err)
			}
			loaded, err := store.LoadEventHistory(ctx, wf.ID)
			if err != nil || len(loaded) != 1 {
				t.Fatalf("loaded %d rows err=%v", len(loaded), err)
			}
			next2, err := store.ContinueAsNew(WithContinuationRecordFrom(ctx, loaded), wf.ID, "worker-1", wf.Generation, "carry-crash", 1, json.RawMessage(`{}`), nil, "", nil, 0)
			if err != nil {
				t.Fatalf("ContinueAsNew (crash window): %v", err)
			}
			if h, _ := store.LoadEventHistory(ctx, next2); carriedWaitsFrom(h) == nil {
				t.Fatalf("the crash-window successor has no seed: %+v", h)
			}

			// Step 4: an explicit continuation owes nothing, and its successor starts with an EMPTY history.
			truncateAll(t, store)
			wf = claimedPredecessor(t, store, "carry-explicit")
			explicit := []EventRecord{{Step: 0, EventType: EventTypeContinueAsNew, NewInput: `{}`}}
			next3, err := store.ContinueAsNew(ctx, wf.ID, "worker-1", wf.Generation, "carry-explicit", 1, json.RawMessage(`{}`), explicit, "", nil, 0)
			if err != nil {
				t.Fatalf("ContinueAsNew (explicit): %v", err)
			}
			if h, _ := store.LoadEventHistory(ctx, next3); len(h) != 0 {
				t.Fatalf("an explicit continuation's successor has %d rows before it ran: %+v", len(h), h)
			}

		})
	}
}

// Step 7 (cleat#5059): a seeded state is filled to the compaction cap and no further, so its seed is never truncated away, and a pass over a state at the cap is
// refused by name and writes nothing. Until cleat#5059 the pass was deferred (cleat#5050) while an entry was undecided and truncated once it was decided.
func TestACompactionOfASeededStateStopsAtTheCapWithTheSeedKept(t *testing.T) {
	const D = int64(1_900_000_000_000)
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			truncateAll(t, store)
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
			defer cancel()

			wf := claimedPredecessor(t, store, "carry-defer")
			const threshold = 10
			n := DefaultMaxCompactedEvents + 20
			pathLen := n + 50 // the wait's claim is not recorded yet
			next, err := store.ContinueAsNew(ctx, wf.ID, "worker-1", wf.Generation, "carry-defer", 1, json.RawMessage(`{}`),
				[]EventRecord{{Step: 0, EventType: EventTypeContinueAsNew, NewInput: `{}`, WaitDeadlinesOwed: carryTestOwed(D, pathLen)}}, "", nil, 0)
			if err != nil {
				t.Fatalf("ContinueAsNew: %v", err)
			}
			rows := chainEventMix(n + 200)
			for i := range rows {
				rows[i].Step++ // step 0 is the seed
			}
			appendRange := func(from, to int) {
				t.Helper()
				for i := from; i < to; i += 500 {
					end := min(i+500, to)
					if err := store.AppendEventHistoryBatch(ctx, next, rows[i:end]); err != nil {
						t.Fatalf("append rows %d..%d: %v", i, end-1, err)
					}
				}
			}
			appendRange(0, n)

			// Pass 1 has n+1-5 rows to remove and room for the cap. It removes the cap's worth.
			if err := CompactWorkflowHistory(ctx, store, next, threshold, nil); err != nil {
				t.Fatalf("the pass over a seeded run: %v", err)
			}
			cs, err := store.LoadCompactionState(ctx, next)
			if err != nil || cs == nil {
				t.Fatalf("no compaction state after the pass: state=%v err=%v", cs, err)
			}
			if truncatedCompactedEvents(cs) != 0 || len(cs.Events) != DefaultMaxCompactedEvents {
				t.Fatalf("the state holds %d events with %d truncated, want %d and none", len(cs.Events), truncatedCompactedEvents(cs), DefaultMaxCompactedEvents)
			}
			if cs.Events[0].Type != eventTypeToCode[EventTypeAdminAction] || !isCarrySeed(EventTypeAdminAction, cs.Events[0].Request) {
				t.Fatalf("the seed is not the state's first event: %+v", cs.Events[0])
			}

			// The run goes on past the cap (the wait has still not claimed). The next pass stops at the cap and changes nothing.
			appendRange(n, n+200)
			before, _ := store.LoadEventHistory(ctx, next)
			err = CompactWorkflowHistory(ctx, store, next, threshold, nil)
			if !errors.Is(err, ErrCompactionAtCap) || !errors.Is(err, ErrCompactionRefused) {
				t.Fatalf("a pass over a state at the cap returned %v, want ErrCompactionAtCap and ErrCompactionRefused", err)
			}
			after, _ := store.LoadEventHistory(ctx, next)
			cs2, _ := store.LoadCompactionState(ctx, next)
			if len(after) != len(before) || len(after) == 0 || after[0].Step != before[0].Step || cs2 == nil || len(cs2.Events) != len(cs.Events) || cs2.CompactedStep != cs.CompactedStep {
				t.Fatalf("a refused pass wrote something: rows %d -> %d, state %+v -> %+v", len(before), len(after), cs.CompactedStep, cs2)
			}
		})
	}
}
