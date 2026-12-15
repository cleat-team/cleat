package engine

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
)

// cleat#5050 review round 1: the path digest must separate two prefixes that differ only in a recorded RESULT that compaction preserves (a Fetch response,
// a SideEffect value, a lock outcome), because a guest can branch on it and reach two distinct waits with identical claim arguments at the same index.

func pathTakeAt(t *testing.T, owedPrefix, successorPrefix []EventRecord) (taken bool) {
	t.Helper()
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D - 1000)
	e := waitTestEntry(D)
	visible := 0
	for i := range owedPrefix {
		if !isOperatorAuditRow(&owedPrefix[i]) {
			visible++
		}
	}
	e.PathLen, e.PathSHA256 = visible, waitPathDigest(owedPrefix)
	hist := append([]EventRecord{waitTestSeed(t, e)}, successorPrefix...)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, hist)
	s.stepCount = len(hist) // the frontier is past the recorded prefix
	w := s.beginWaitForEvent("webhook-ingest", "await_webhook", "{}", waitTestSignals, 900_000, 0)
	return w.bounded
}

func TestACarriedDeadlineIsNotTakenAfterADifferentRecordedResult(t *testing.T) {
	fetch := func(resp string) []EventRecord {
		return []EventRecord{{Step: 1, EventType: EventTypeFetch, FetchMethod: "GET", FetchURL: "https://x/route", FetchResponse: resp}}
	}
	side := func(v string) []EventRecord {
		return []EventRecord{{Step: 1, EventType: EventTypeSideEffect, SideEffectResult: v}}
	}
	lock := func(n int) []EventRecord {
		return []EventRecord{{Step: 1, EventType: EventTypeAcquireLock, LockKey: "k", LockAcquired: n}}
	}
	chunk := func(data string) []EventRecord {
		return []EventRecord{{Step: 1, EventType: EventTypePluginCallStreamChunk, PluginName: "llm", PluginFunc: "stream", PluginOutput: data, StreamChunkIndex: 0, StreamData: true}}
	}
	send := func(req string) []EventRecord {
		return []EventRecord{{Step: 1, EventType: EventTypeDurableSend, Service: "svc", Op: "op", Request: req}}
	}
	for _, tc := range []struct {
		name       string
		owed, succ []EventRecord
		wantTaken  bool
	}{
		{"the same fetch result is the same path", fetch(`{"route":"a"}`), fetch(`{"route":"a"}`), true},
		{"a different fetch result is a different path", fetch(`{"route":"a"}`), fetch(`{"route":"b"}`), false},
		{"the same side effect is the same path", side("1"), side("1"), true},
		{"a different side effect is a different path", side("1"), side("2"), false},
		{"a different lock outcome is a different path", lock(1), lock(0), false},
		{"the same stream chunk is the same path", chunk("route-a"), chunk("route-a"), true},
		{"a different stream chunk is a different path", chunk("route-a"), chunk("route-b"), false},
		{"the same durable send is the same path", send("p1"), send("p1"), true},
		{"a different durable send payload is a different path", send("p1"), send("p2"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pathTakeAt(t, tc.owed, tc.succ); got != tc.wantTaken {
				t.Fatalf("taken = %v, want %v", got, tc.wantTaken)
			}
		})
	}
}

// The unchanged-below-the-cap row, unseeded: a wait whose own window ends before the cap neither continues the run as new nor owes anything, and it
// records no carried stamp.
func TestAShortUnseededWaitOwesNothingAndRecordsNoStamp(t *testing.T) {
	var clock atomic.Int64
	clock.Store(1_000_000)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, nil)
	waitOnce(s, 50)
	if s.autoContinueAsNewTriggered {
		t.Fatal("a wait below the event cap triggered a continuation")
	}
	for _, r := range s.history {
		if r.EventType == EventTypeContinueAsNew || r.WaitDeadlineMs != 0 {
			t.Fatalf("an unseeded short wait recorded %+v", r)
		}
	}

	// Then take it through expiry. An UNSEEDED session whose own window (50 ms) passes between the claim that found nothing and the next iteration times out
	// at that window, with no carried-deadline wording and no continuation.
	var clock2 atomic.Int64
	clock2.Store(1_000_000)
	counter := &eventClaimCounter{}
	e := seededWaitSession(t, counter, &clock2, nil)
	counter.onCall = func(int) { e.nowMs += 60 }
	msg, failed := waitOnce(e, 50)
	if !failed || !strings.Contains(msg, "no event for") {
		t.Fatalf("the short wait after its window: failed=%v msg=%q, want a timeout", failed, msg)
	}
	if strings.Contains(msg, "deadline carried") {
		t.Fatalf("an unseeded wait reported a carried deadline: %q", msg)
	}
	if e.autoContinueAsNewTriggered {
		t.Fatal("the expired short wait triggered a continuation")
	}
}

// T8 support: once the seed is consumed the session's frontier is step 1, which is where the child-start-first row writes.
func TestASeededSuccessorsFrontierIsStepOne(t *testing.T) {
	var clock atomic.Int64
	clock.Store(1_000_000)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(1_900_000_000_000))})
	if s.stepCount != 1 {
		t.Fatalf("stepCount after the seed = %d, want 1", s.stepCount)
	}
}

// recordingChildStore answers only StartChildWorkflowAtomic, and records the step the engine puts on the child_workflow event. Any other method on the
// embedded nil interface panics, which is a failure here rather than a silent pass.
type recordingChildStore struct {
	ChildWorkflowStore
	steps []int
}

func (r *recordingChildStore) StartChildWorkflowAtomic(_ context.Context, _, _, _, _ string, _ int, _ string, ev EventRecord, _ int) (string, error) {
	r.steps = append(r.steps, ev.Step)
	return "child-run-1", nil
}

// T8, through the production entry point: the real ChildWorkflow on a seeded successor's session writes the child_workflow event at step 1, beside the seed
// at step 0. (Session level: no wasmtime guest drives it; a carry whose path includes the child start is covered by the digest rows, not here.)
func TestAChildStartOnASeededSuccessorLandsAtStepOne(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D - 1000)
	store := &recordingChildStore{}
	e := waitTestEntry(D)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, e)})
	s.engine.childWfStore = store
	buf := make([]byte, 256)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	res := s.ChildWorkflowWithOptions(ctx, nil, "carry-child", `{}`, 1, 0, "ABANDON", 0, 128)
	if byte(res) != 0 {
		t.Fatalf("ChildWorkflow failed: %d", res)
	}
	if len(store.steps) != 1 || store.steps[0] != 1 {
		t.Fatalf("the child_workflow event was written at steps %v, want [1] (the seed holds step 0)", store.steps)
	}
	if s.stepCount != 2 {
		t.Fatalf("stepCount after the child start = %d, want 2", s.stepCount)
	}
}
