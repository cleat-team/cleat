package engine

import (
	"context"
	"encoding/json"
	"testing"
)

// cleat#4514 item 6. The caller of an update or a signal is recorded on its request row at admission (the store children), and these tests pin the
// other half: the poll sites copy it onto the history event, BEFORE the handler runs and BEFORE the signal's row is consumed, and a replay reads it
// from the event rather than from the row.
//
// The value used in the real-store arms carries a second key ("obo"), because it is stored and replayed OPAQUELY (design row 8): anything on the
// path that decoded it into a struct and re-marshalled would drop that key or reorder the document, and the byte comparison below would say so.

// pollCallerDoc is the caller document the real-store arms write: {"sub":"x","obo":"y"}.
const pollCallerDoc = `{"sub":"x","obo":"y"}`

// pollCallerPayloadMap decodes an event's stored payload as a map, so a test can assert the KEY is absent rather than only that the field is "".
// The key is the difference the checksum sees: "" writes no "caller" entry, and a substituted "null" would still pass a field-only check.
func pollCallerPayloadMap(t *testing.T, rec EventRecord) map[string]any {
	t.Helper()
	b, err := eventRecordToPayload(rec)
	if err != nil {
		t.Fatalf("eventRecordToPayload(%s): %v", rec.EventType, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("the stored payload %q is not JSON: %v", string(b), err)
	}
	return m
}

// TestPollCallerUpdateRowReachesTheEvent writes an update request through the caller-recording method on each real store, drives the poll that
// delivers it, and asserts the recorded event carries the row's caller verbatim.
func TestPollCallerUpdateRowReachesTheEvent(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			us, ok := store.(UpdateStore)
			if !ok {
				t.Fatalf("%T does not implement UpdateStore", store)
			}
			callerStore, ok := store.(CallerRecordingStore)
			if !ok {
				t.Fatalf("%T does not implement CallerRecordingStore", store)
			}
			ctx := context.Background()
			wfID := newIntentWorkflow(t, ctx, store, "poll-caller-update")
			if _, err := callerStore.CreateUpdateRequestWithCaller(ctx, wfID, "u", `{"n":1}`, "", pollCallerDoc); err != nil {
				t.Fatalf("CreateUpdateRequestWithCaller: %v", err)
			}

			e := NewEngine(nil, &mockCaller{}, WithUpdateStore(us), WithWorkflowID(wfID))
			s := &execSession{engine: e, nowMs: 1000, deferrals: map[string]string{}, queryState: map[string]string{}}
			buf := make([]byte, 1024)
			pctx := ctxWithMem(ctx, buf)
			dl, found := decodeDelivery(t, pctx, buf, s.DurablePollUpdate(pctx, nil, 0, uint32(len(buf))))
			if !found {
				t.Fatal("PRECONDITION FAILED: the pending update was not delivered")
			}
			if dl.Name != "u" {
				t.Fatalf("PRECONDITION FAILED: delivered update %q, want \"u\"", dl.Name)
			}
			if len(s.history) != 1 || s.history[0].EventType != EventTypeUpdateReceived {
				t.Fatalf("PRECONDITION FAILED: the poll recorded %d events, want one update_received", len(s.history))
			}
			if got := s.history[0].Caller; got != pollCallerDoc {
				t.Errorf("update_received caller: recorded %q, the request row held %q.\n\n"+
					"The row's caller is what engine/updater.go's poll site must copy onto the event before the handler runs; without it the "+
					"delivery is recorded as caller-less and the audit trail stops at the request row (cleat#4514).", got, pollCallerDoc)
			}
			if got, ok := pollCallerPayloadMap(t, s.history[0])["caller"]; !ok || got != pollCallerDoc {
				t.Errorf("update_received stored payload caller = %v (present %v), want %q: the caller is inside the checksum payload, so a "+
					"wrong value here is a verification failure on replay, not only an audit gap", got, ok, pollCallerDoc)
			}
		})
	}
}

// TestPollCallerSignalRowReachesTheEvent is the signal half, and it also pins the ordering: the delivery event is recorded and the row is then
// consumed, so after the poll the row is gone and the event is the only durable copy. The replay arm below re-delivers from history with the row
// gone, which is what proves the caller is read from the event.
func TestPollCallerSignalRowReachesTheEvent(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			sigStore, ok := store.(SignalStore)
			if !ok {
				t.Fatalf("%T does not implement SignalStore", store)
			}
			callerStore, ok := store.(CallerRecordingStore)
			if !ok {
				t.Fatalf("%T does not implement CallerRecordingStore", store)
			}
			ctx := context.Background()
			wfID := newIntentWorkflow(t, ctx, store, "poll-caller-signal")
			if _, err := callerStore.DeliverSignalReceiptWithCaller(ctx, wfID, "a", `{"p":1}`, "", pollCallerDoc); err != nil {
				t.Fatalf("DeliverSignalReceiptWithCaller: %v", err)
			}

			eng := NewEngine(nil, nil, WithSignalStore(sigStore), WithWorkflowID(wfID))
			newSession := func(history []EventRecord, replay bool) *execSession {
				return &execSession{
					engine: eng, workflowID: wfID, nowMs: 1000,
					deferrals: map[string]string{}, queryState: map[string]string{},
					isReplay: replay, history: history,
				}
			}
			await := func(s *execSession) string {
				t.Helper()
				buf := make([]byte, 512)
				packed := s.DurableAwaitSignals(contextWithRawMemBuf(ctx, buf), nil, `["a"]`, 60000, 0, 200, 256, 200)
				nameLen := uint32((packed >> 48) & 0xFFFFFFFF)
				if nameLen == 0 || int(nameLen) > len(buf) {
					t.Fatalf("the await returned no signal (packed=%#x); the delivery was not picked up at all", packed)
				}
				return string(buf[:nameLen])
			}

			s := newSession(nil, false)
			if got := await(s); got != "a" {
				t.Fatalf("PRECONDITION FAILED: the fresh await returned %q, want \"a\"", got)
			}
			if len(s.history) != 1 || s.history[0].EventType != EventTypeSignalReceived {
				t.Fatalf("PRECONDITION FAILED: the delivery recorded %d events, want one signal_received", len(s.history))
			}
			if got := s.history[0].Caller; got != pollCallerDoc {
				t.Errorf("signal_received caller: recorded %q, the delivery row held %q.\n\n"+
					"The row is DELETED by the consume that follows the record, so this event is the only durable copy: without the caller "+
					"here the signal's origin is lost for good (cleat#4514).", got, pollCallerDoc)
			}
			if got, ok := pollCallerPayloadMap(t, s.history[0])["caller"]; !ok || got != pollCallerDoc {
				t.Errorf("signal_received stored payload caller = %v (present %v), want %q", got, ok, pollCallerDoc)
			}
			if _, found, err := sigStore.PollSignal(ctx, wfID, "a"); err != nil || found {
				t.Errorf("after the delivery the signal row is still there (found=%v err=%v): the caller assertion above would then not be "+
					"the only copy, and the replay arm below would prove nothing", found, err)
			}

			// Replay with the row gone. If the replay read the row it would find nothing and answer the timeout; it must answer from history,
			// carrying the caller it recorded.
			recorded := append([]EventRecord(nil), s.history...)
			s2 := newSession(recorded, true)
			if got := await(s2); got != "a" {
				t.Fatalf("the replay answered %q with the delivery row gone, want \"a\": a replay must deliver the recorded signal_received, not "+
					"poll the store (the row was consumed by the original run)", got)
			}
			if len(s2.history) != len(recorded) {
				t.Errorf("the replay appended to history (%d events, want %d); a replayed delivery consumes the recorded event", len(s2.history), len(recorded))
			}
			if got := s2.history[0].Caller; got != pollCallerDoc {
				t.Errorf("signal_received caller after replay: %q, want %q -- the replay must reproduce the event it was recorded with", got, pollCallerDoc)
			}
		})
	}
}

// pollCallerSignalStore is the fake the no-caller arm needs: a SignalStore whose one delivery carries no caller. It returns nothing once consumed.
type pollCallerSignalStore struct {
	pending []SignalDelivery
}

func (f *pollCallerSignalStore) DeliverSignal(_ context.Context, _, _, payload string) error {
	f.pending = append(f.pending, SignalDelivery{ID: int64(len(f.pending) + 1), Payload: payload})
	return nil
}

func (f *pollCallerSignalStore) PollSignal(_ context.Context, _, _ string) (SignalDelivery, bool, error) {
	if len(f.pending) == 0 {
		return SignalDelivery{}, false, nil
	}
	return f.pending[0], true, nil
}

func (f *pollCallerSignalStore) ConsumeSignal(_ context.Context, _ string, id int64) error {
	for i, d := range f.pending {
		if d.ID == id {
			f.pending = append(f.pending[:i], f.pending[i+1:]...)
			break
		}
	}
	return nil
}

func (f *pollCallerSignalStore) PollCancellation(_ context.Context, _ string) (bool, string, error) {
	return false, "", nil
}

// TestPollCallerNoCallerWritesNoKey pins the half the checksum depends on: a request written through the PLAIN method (no caller, as every request
// before cleat#4514) produces an event with NO "caller" key at all -- not "caller": null, not "caller": "". The key's absence is what keeps the
// event's checksum exactly what it was before this field existed (pinned by TestEventCallerAbsentKeepsTheChecksumMeasuredBeforeIt).
func TestPollCallerNoCallerWritesNoKey(t *testing.T) {
	t.Run("update", func(t *testing.T) {
		// A plain CreateUpdateRequest leaves Caller "" on the row (the store children test that); this fake is that row.
		store := &fakeUpdateStore{pending: []UpdateRequestInfo{{UpdateName: "add", Payload: `{"n":5}`}}}
		s := newUpdateSession(t, store, nil)
		buf := make([]byte, 1024)
		ctx := ctxWithMem(context.Background(), buf)
		if _, found := decodeDelivery(t, ctx, buf, s.DurablePollUpdate(ctx, nil, 0, uint32(len(buf)))); !found {
			t.Fatal("PRECONDITION FAILED: the pending update was not delivered")
		}
		if len(s.history) != 1 {
			t.Fatalf("PRECONDITION FAILED: recorded %d events, want 1", len(s.history))
		}
		if _, ok := pollCallerPayloadMap(t, s.history[0])["caller"]; ok {
			t.Errorf("update_received payload carries a %q key for a row with no caller; it must carry no key at all, or the event's checksum "+
				"is no longer the one it had before cleat#4514", "caller")
		}
		if s.history[0].Caller != "" {
			t.Errorf("update_received Caller = %q, want \"\"", s.history[0].Caller)
		}
	})

	t.Run("signal", func(t *testing.T) {
		sig := &pollCallerSignalStore{pending: []SignalDelivery{{ID: 1, Payload: `{"p":1}`}}}
		s := newTestExecSession()
		s.engine.signalStore = sig
		s.engine.workflowID = "wf-poll-caller-no-caller"
		s.workflowID = s.engine.workflowID
		buf := make([]byte, 512)
		packed := s.DurableAwaitSignals(contextWithRawMemBuf(context.Background(), buf), nil, `["go"]`, 60000, 0, 200, 256, 256)
		nameLen := uint32((packed >> 48) & 0xFFFFFFFF)
		if nameLen == 0 || string(buf[:nameLen]) != "go" {
			t.Fatalf("PRECONDITION FAILED: the await returned %q, want \"go\"", string(buf[:nameLen]))
		}
		if len(s.history) != 1 {
			t.Fatalf("PRECONDITION FAILED: recorded %d events, want 1", len(s.history))
		}
		if _, ok := pollCallerPayloadMap(t, s.history[0])["caller"]; ok {
			t.Errorf("signal_received payload carries a %q key for a delivery with no caller; it must carry no key at all", "caller")
		}
		if s.history[0].Caller != "" {
			t.Errorf("signal_received Caller = %q, want \"\"", s.history[0].Caller)
		}
	})
}

// pollCallerCountingUpdateStore counts reads of the pending queue, so the replay arm can assert the store was consulted ZERO times rather than only
// that its (contradictory) answer did not win.
type pollCallerCountingUpdateStore struct {
	*fakeUpdateStore
	reads int
}

func (c *pollCallerCountingUpdateStore) GetPendingUpdateRequests(ctx context.Context, wf string) ([]UpdateRequestInfo, error) {
	c.reads++
	return c.fakeUpdateStore.GetPendingUpdateRequests(ctx, wf)
}

// TestPollCallerReplayReadsTheEventNotTheRow puts a DIFFERENT caller in the store than in history. A replay that consulted the row would deliver
// the store's value; one that reads the event reproduces the recorded one, and reads the queue zero times. This is the property that makes the
// caller durable: the request row can be settled or rewritten afterwards and the history still says who made the request.
func TestPollCallerReplayReadsTheEventNotTheRow(t *testing.T) {
	const (
		doc1 = `{"sub":"key:doc1"}`
		doc2 = `{"sub":"key:doc2"}`
	)
	store := &pollCallerCountingUpdateStore{fakeUpdateStore: &fakeUpdateStore{pending: []UpdateRequestInfo{
		{UpdateName: "arrived-later", Payload: `{"n":99}`, Caller: doc2},
	}}}
	history := []EventRecord{{
		Step:              0,
		EventType:         EventTypeUpdateReceived,
		UpdateHandlerName: "add",
		UpdatePayload:     `{"n":5}`,
		UpdateRequestID:   "add\x00prom-1",
		Caller:            doc1,
	}}
	s := newUpdateSession(t, store, history)

	buf := make([]byte, 1024)
	ctx := ctxWithMem(context.Background(), buf)
	d, found := decodeDelivery(t, ctx, buf, s.DurablePollUpdate(ctx, nil, 0, uint32(len(buf))))
	if !found {
		t.Fatal("PRECONDITION FAILED: the replay did not deliver the recorded update")
	}
	if d.Name != "add" {
		t.Fatalf("PRECONDITION FAILED: the replay delivered %q; it is reading the store, not history", d.Name)
	}
	if store.reads != 0 {
		t.Errorf("the replay read the pending queue %d time(s); a replayed delivery comes from history, and reading the row is how a caller "+
			"that was edited after the event would overwrite the recorded one", store.reads)
	}
	if len(s.history) != 1 {
		t.Fatalf("PRECONDITION FAILED: the replay left %d events, want the one recorded", len(s.history))
	}
	if got := s.history[0].Caller; got != doc1 {
		t.Errorf("replayed update_received caller = %q, want %q (the store's row holds %q, so this value could only come from the row)", got, doc1, doc2)
	}
}

// TestPollCallerRunToRunDeliveryNamesTheSendingWorkflow is design row 4's other subject: a delivery from one run to another records
// workflow:<sending run id>. The SEND event itself stays caller-less (a run does not authenticate; eventCallerGoldenSend pins that), and the
// target's delivery event carries the caller the target's row was written with.
func TestPollCallerRunToRunDeliveryNamesTheSendingWorkflow(t *testing.T) {
	for _, backend := range registeredBackends {
		backend := backend
		t.Run(backend.Name(), func(t *testing.T) {
			store, teardown := backend.Setup(t)
			defer teardown()
			sigStore, ok := store.(SignalStore)
			if !ok {
				t.Fatalf("%T does not implement SignalStore", store)
			}
			ctx := context.Background()
			targetRun := newIntentWorkflow(t, ctx, store, "poll-caller-runtorun")
			const senderRun = "poll-caller-sender-run"

			s := newTestExecSession()
			s.engine.signalStore = sigStore
			s.engine.workflowID = senderRun
			s.workflowID = senderRun
			if got := s.SignalWorkflow(ctx, nil, targetRun, "approve", `{"from":"sender"}`); got != 0 {
				t.Fatalf("PRECONDITION FAILED: SignalWorkflow answered %d, want 0", got)
			}
			if len(s.history) != 1 || s.history[0].Op != SignalOpSend {
				t.Fatalf("PRECONDITION FAILED: the send recorded %d events, want one send event", len(s.history))
			}
			if got := s.history[0].Caller; got != "" {
				t.Errorf("the run-to-run SEND event carries caller %q; the send is recorded by the sender and is not a delivery (design row 4, "+
					"pinned caller-less by eventCallerGoldenSend)", got)
			}

			want := `{"sub":"workflow:` + senderRun + `"}`
			d, found, err := sigStore.PollSignal(ctx, targetRun, "approve")
			if err != nil || !found {
				t.Fatalf("PRECONDITION FAILED: the delivered signal is not on the target (found=%v err=%v)", found, err)
			}
			if d.Caller != want {
				t.Errorf("the target's signal row caller = %q, want %q: a run-to-run delivery names the SENDING run (design row 4)", d.Caller, want)
			}

			// The target's own delivery event carries it, which is the durable copy the target replays from.
			s2 := newTestExecSession()
			s2.engine.signalStore = sigStore
			s2.engine.workflowID = targetRun
			s2.workflowID = targetRun
			buf := make([]byte, 512)
			packed := s2.DurableAwaitSignals(contextWithRawMemBuf(ctx, buf), nil, `["approve"]`, 60000, 0, 200, 256, 256)
			nameLen := uint32((packed >> 48) & 0xFFFFFFFF)
			if nameLen == 0 || string(buf[:nameLen]) != "approve" {
				t.Fatalf("PRECONDITION FAILED: the target's await returned %q, want \"approve\"", string(buf[:nameLen]))
			}
			if len(s2.history) != 1 || s2.history[0].EventType != EventTypeSignalReceived {
				t.Fatalf("PRECONDITION FAILED: the target recorded %d events, want one signal_received", len(s2.history))
			}
			if got := s2.history[0].Caller; got != want {
				t.Errorf("the target's signal_received caller = %q, want %q: the run-to-run caller recorded at admission must reach the "+
					"delivery event, or a replay loses it once the row is consumed", got, want)
			}
		})
	}
}
