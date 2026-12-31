package engine

import (
	"context"
	"testing"
)

// cleat#4135: signal_workflow from an engine with no signal store recorded the send and reported success while delivering nothing, so a
// development run (cleatctl replay and debug, embedded cleat run) could not find out its signal went nowhere. A FRESH send is now an
// error, code 5. A RECORDED send replays through Decode and never asks for a store, so a history that holds one replays as it always did.

func TestAFreshSignalSendFromAnEngineWithNoStoreIsRefusedAndRecorded(t *testing.T) {
	s := newTestExecSession()
	if s.engine.signalStore != nil {
		t.Fatalf("premise: the unit engine has a signal store (%T)", s.engine.signalStore)
	}
	got := s.SignalWorkflow(context.Background(), nil, "target-run-123", "my-signal", `{"x":1}`)
	if got != errSignalNoStoreInt {
		t.Fatalf("result = %#x, want errSignalNoStoreInt: the guest must be told its signal went nowhere", uint64(got))
	}
	// The constant is the int64 reading of 0xFFFFFFFF_00000005, as codes 3 and 4 are of ...03 and ...04. A var, because the constant does not fit uint64.
	code := errSignalNoStoreInt
	if uint64(code) != 0xFFFFFFFF_00000005 {
		t.Fatalf("errSignalNoStoreInt = %#x, want 0xFFFFFFFF00000005 (ABI.md §2.16 code 5)", uint64(code))
	}
	if len(s.history) != 1 {
		t.Fatalf("%d events recorded, want 1", len(s.history))
	}
	ev := lastEvent(t, s)
	if ev.EventType != EventTypeSignalReceived || ev.Service != SignalEventService || ev.Op != SignalOpSend || ev.Response != signalOutcomeNoStore {
		t.Fatalf("recorded %s %s/%s outcome %q, want signal_received signal/send %q", ev.EventType, ev.Service, ev.Op, ev.Response, signalOutcomeNoStore)
	}
	if ev.Response != "no_signal_store" {
		t.Fatalf("the recorded outcome is %q: it is written into histories and read by older engines, so its spelling is part of the format", ev.Response)
	}

	// The record replays as the same refusal on an engine that still has no store.
	r := newTestExecSession()
	r.isReplay = true
	r.history = []EventRecord{ev}
	if got := r.SignalWorkflow(context.Background(), nil, "target-run-123", "my-signal", `{"x":1}`); got != errSignalNoStoreInt {
		t.Fatalf("replayed result = %#x, want errSignalNoStoreInt", uint64(got))
	}
}

// What a recorded send replays as is unchanged by the refusal: a delivered one and one recorded before cleat#4102 are both success, with no store.
func TestARecordedSignalSendReplaysWithNoStoreAsItAlwaysDid(t *testing.T) {
	send := func(outcome string) EventRecord {
		return EventRecord{Step: 0, EventType: EventTypeSignalReceived, Service: SignalEventService, Op: SignalOpSend, Response: outcome,
			SignalName: "my-signal", SignalPayload: `{}`, RunID: "target-run-123"}
	}
	for _, c := range []struct {
		name string
		rec  EventRecord
		want int64
	}{
		{"a recorded delivered send", send(""), 0},
		{"a send recorded before cleat#4102 (no Op)", EventRecord{Step: 0, EventType: EventTypeSignalReceived, SignalName: "my-signal", RunID: "target-run-123"}, 0},
		{"a recorded store refusal", send(signalOutcomeDeliveryFailed), errSignalDeliveryFailedInt},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newTestExecSession()
			s.isReplay = true
			s.history = []EventRecord{c.rec}
			if got := s.SignalWorkflow(context.Background(), nil, "target-run-123", "my-signal", `{}`); got != c.want {
				t.Fatalf("replayed result = %d, want %d", got, c.want)
			}
			if len(s.history) != 1 {
				t.Fatalf("a replay added events: %d, want 1", len(s.history))
			}
		})
	}
}
