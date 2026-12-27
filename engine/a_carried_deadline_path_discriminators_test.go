package engine

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
)

// cleat#5050 review round 1: the path digest must separate two prefixes that differ only in a recorded RESULT that compaction preserves (a Fetch response,
// a SideEffect value, a lock outcome), because a guest can branch on it and reach two distinct waits with identical claim arguments at the same index.

// waitPathDigest is the digest of a path with no run id (self ""): a send to the run's own id would project as external here, not "self".
func waitPathDigest(records []EventRecord) string { return waitPathDigestFor(records, "") }

func pathTakeAt(t *testing.T, owedPrefix, successorPrefix []EventRecord) (taken bool) {
	t.Helper()
	return pathTakeAtRuns(t, "", "", owedPrefix, successorPrefix)
}

// pathTakeAtRuns is pathTakeAt for runs with their own ids (a continuation gives the successor a new one).
func pathTakeAtRuns(t *testing.T, owedSelf, succSelf string, owedPrefix, successorPrefix []EventRecord) (taken bool) {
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
	e.PathLen, e.PathSHA256 = visible, waitPathDigestFor(owedPrefix, owedSelf)
	hist := append([]EventRecord{waitTestSeed(t, e)}, successorPrefix...)
	s := seededWaitSession(t, &eventClaimCounter{}, &clock, hist)
	s.stepCount = len(hist) // the frontier is past the recorded prefix
	s.workflowID = succSelf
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

// cleat#5066: the path digest keeps WHOM a signal_workflow send signalled. The send's RunID is its target; it is not minted by the guest's own path, so
// without it a guest could send the same signal and payload to either of two pre-existing runs, get the same outcome, and enter a different wait site on
// each with identical claim arguments, which makes the second wait take a deadline the first run owed. A run this path minted itself (a child, a detached
// run) has a fresh id on every execution, so it is projected as the record that minted it instead.

func sendTo(target string) EventRecord {
	return EventRecord{Step: 1, EventType: EventTypeSignalReceived, Service: SignalEventService, Op: SignalOpSend, SignalName: "go", SignalPayload: "p", Response: "delivered", RunID: target}
}

func childStart(runID string) EventRecord {
	return EventRecord{Step: 1, EventType: EventTypeChildWorkflow, ChildName: "worker", ChildInput: `{}`, RunID: runID}
}

func detachedStart(runID string) EventRecord {
	return EventRecord{Step: 1, EventType: EventTypeRunDetached, DetachedName: "worker", DetachedInput: `{}`, DetachedRunID: runID}
}

func TestACarriedDeadlineFollowsTheRunASignalSendTargeted(t *testing.T) {
	for _, tc := range []struct {
		name       string
		owed, succ []EventRecord
		wantTaken  bool
	}{
		{"D1 the same external target is the same path", []EventRecord{sendTo("run-aaaa")}, []EventRecord{sendTo("run-aaaa")}, true},
		// Equal length, same signal, same payload, same outcome: only the target separates the two.
		{"D2 a different external target is a different path", []EventRecord{sendTo("run-aaaa")}, []EventRecord{sendTo("run-bbbb")}, false},
		// A fresh child id on the successor's execution is the same logical target, whatever its raw index (the seed shifts it).
		{"D3 a send to the child this path started is the same path under a fresh id",
			[]EventRecord{childStart("c-0001"), sendTo("c-0001")}, []EventRecord{childStart("c-0002"), sendTo("c-0002")}, true},
		// A send to an external run that happens to carry the id the predecessor's child had is not a send to the successor's own child.
		{"D4 a send to an external run is not a send to the child this path started",
			[]EventRecord{childStart("c-0001"), sendTo("c-0001")}, []EventRecord{childStart("c-0002"), sendTo("c-0001")}, false},
		{"D5 a send to the detached run this path started is the same path under a fresh id",
			[]EventRecord{detachedStart("d-1"), sendTo("d-1")}, []EventRecord{detachedStart("d-2"), sendTo("d-2")}, true},
		{"D7 a send to the second of two children is not a send to the first",
			[]EventRecord{childStart("c-0001"), childStart("c-0002"), sendTo("c-0001")}, []EventRecord{childStart("c-0003"), childStart("c-0004"), sendTo("c-0004")}, false},
		{"D8 a send recorded before the child it names was minted targets an external run",
			[]EventRecord{sendTo("c-0001"), childStart("c-0001")}, []EventRecord{sendTo("c-0002"), childStart("c-0002")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pathTakeAt(t, tc.owed, tc.succ); got != tc.wantTaken {
				t.Fatalf("taken = %v, want %v", got, tc.wantTaken)
			}
		})
	}
}

// D9: a guest that signals ITSELF sends to a different id on every continuation (the successor is a new run). It is the same logical send, so the deadline is
// taken; a send to any other run is not. D9b is the known residual (cleat#4340 delivers that send to
// the successor itself; the session knows only its own id).
func TestACarriedDeadlineSurvivesARunSignallingItself(t *testing.T) {
	for _, tc := range []struct {
		name       string
		owed, succ []EventRecord
		wantTaken  bool
	}{
		{"D9a each run signals its own id: the same path", []EventRecord{sendTo("run-pred")}, []EventRecord{sendTo("run-succ")}, true},
		{"D9b KNOWN RESIDUAL: a send to an earlier run of the chain projects as external, so the deadline is not taken", []EventRecord{sendTo("run-pred")}, []EventRecord{sendTo("run-pred")}, false},
		{"D9c a third run in the self send's place: a different path", []EventRecord{sendTo("run-aaaa")}, []EventRecord{sendTo("run-succ")}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := pathTakeAtRuns(t, "run-pred", "run-succ", tc.owed, tc.succ); got != tc.wantTaken {
				t.Fatalf("taken = %v, want %v", got, tc.wantTaken)
			}
		})
	}
}

// D6: a path with no signal send projects exactly as it did before targets were projected, so the digest every in-flight predecessor already wrote into a seed
// still matches. The literal was computed on the tree BEFORE the change (develop at f35cb5698) over this exact history, not from the new code.
func TestAPathWithNoSignalSendKeepsItsDigest(t *testing.T) {
	hist := []EventRecord{
		{Step: 0, EventType: EventTypeFetch, FetchMethod: "GET", FetchURL: "https://x/route", FetchResponse: `{"route":"a"}`},
		{Step: 1, EventType: EventTypeSideEffect, SideEffectResult: "7"},
		childStart("c-0001"),
		{Step: 3, EventType: EventTypeAwaitChild, RunID: "c-0001", Response: `{"ok":true}`},
		{Step: 4, EventType: EventTypeSignalReceived, SignalName: "go", SignalPayload: "p", Caller: "someone"},
		detachedStart("d-1"),
		{Step: 6, EventType: EventTypeCall, Service: "svc", Op: "op", Request: `{"a":1}`, Response: `{"b":2}`},
	}
	const want = "0f7bd4cfa261d72d31ec254f067fb30d89488e00b46e979d601b3f50169c63a9"
	if got := waitPathDigest(hist); got != want {
		t.Fatalf("the digest of a send-free path = %s, want %s (computed at base)", got, want)
	}
}

// T8+: the child-first successor also runs the wait. The wait's recorded claim carries the carried deadline's stamp, so a replay decides from the record and
// not from the seed (T8 above pins where the child start lands; this pins that the claim after it is stamped, and that the wait is reached "along the same
// path" although the child's run id on this execution is not the one the predecessor minted).
func TestAChildFirstSuccessorsWaitClaimCarriesTheStamp(t *testing.T) {
	const D = int64(1_900_000_000_000)
	var clock atomic.Int64
	clock.Store(D)
	store := &recordingChildStore{}
	// The predecessor owed the wait after the same child start under ITS child id: the record is taken from a real start on a scratch session, then renamed.
	probe := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, waitTestEntry(D))})
	probe.engine.childWfStore = &recordingChildStore{}
	buf := make([]byte, 256)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	if res := probe.ChildWorkflowWithOptions(ctx, nil, "carry-child", `{}`, 1, 0, "ABANDON", 0, 128); byte(res) != 0 {
		t.Fatalf("ChildWorkflow failed: %d", res)
	}
	owedChild := probe.history[len(probe.history)-1]
	if owedChild.EventType != EventTypeChildWorkflow {
		t.Fatalf("the probe's last record is %s, want child_workflow", owedChild.EventType)
	}
	owedChild.RunID = "predecessor-child"
	owed := []EventRecord{owedChild, sendTo("predecessor-child")}
	e := waitTestEntry(D)
	e.PathLen, e.PathSHA256 = 2, waitPathDigest(owed)

	s := seededWaitSession(t, &eventClaimCounter{}, &clock, []EventRecord{waitTestSeed(t, e)})
	s.engine.childWfStore = store
	if res := s.ChildWorkflowWithOptions(ctx, nil, "carry-child", `{}`, 1, 0, "ABANDON", 0, 128); byte(res) != 0 {
		t.Fatalf("ChildWorkflow failed: %d", res)
	}
	// The successor signals the child it just started (a fresh id), then waits. Reached after two visible records along the same logical path.
	s.history = append(s.history, sendTo("child-run-1"))
	s.history[len(s.history)-1].Step = s.stepCount
	s.stepCount++
	msg, failed := waitOnce(s, 900_000)
	if !failed || !strings.Contains(msg, "deadline carried") {
		t.Fatalf("the wait after a child start and a send to it: failed=%v msg=%q, want a timeout at the carried deadline", failed, msg)
	}
	var claim *EventRecord
	for i := range s.history {
		if s.history[i].EventType == EventTypePluginCall {
			claim = &s.history[i]
		}
	}
	if claim == nil || claim.WaitDeadlineMs != D {
		t.Fatalf("the wait's claim = %+v, want WaitDeadlineMs %d", claim, D)
	}
}
