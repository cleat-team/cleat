package engine

// PROTOTYPE tests of design H (cleat#4539 step 2 spike), at the level of one session. NOT MERGED. They use prototype-only symbols and are never copied to develop.

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

const h4539Names = `["__evt:payment"]`

type h4539World struct {
	t       *testing.T
	store   *fakeUpdateStore
	clockMs int64
}

func (w *h4539World) session(hist []EventRecord, replay bool, startMs int64) *execSession {
	pr := NewPluginRegistry()
	counter := &eventClaimCounter{}
	if err := pr.Register("webhook-ingest", "await_webhook", counter.call); err != nil {
		w.t.Fatalf("registering the claim function: %v", err)
	}
	eng := NewEngine(nil, &mockCaller{}, WithPluginRegistry(pr), WithWorkflowID("wf-1"), WithUpdateStore(w.store), WithClock(func() int64 { return w.clockMs }))
	return &execSession{
		engine: eng, workflowID: "wf-1", nowMs: startMs,
		deferrals: map[string]string{}, queryState: map[string]string{},
		isReplay: replay, history: hist,
	}
}

// call runs the resumable loop and returns the packed result and the output text.
func h4539Call(s *execSession, deadlineMs, startAttempt int64) (int64, string) {
	buf := make([]byte, 4096)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	packed := s.WaitForEventResumable(ctx, nil, "webhook-ingest", "await_webhook", "{}", h4539Names, 60_000, deadlineMs, startAttempt, 0, 4096)
	return packed, string(buf[:uint32(uint64(packed)>>40)])
}

func h4539History(t0 int64) []EventRecord {
	c := pluginClaimRecord(0, `{"found":false}`)
	c.TimestampMs = t0
	return []EventRecord{c, {Step: 1, EventType: EventTypeAwaitSignals, SignalNames: h4539Names, TimeoutMs: eventRecheckMs, TimestampMs: t0}}
}

func h4539Pending() *fakeUpdateStore {
	return &fakeUpdateStore{pending: []UpdateRequestInfo{{RequestID: "r1", UpdateName: "bump", Payload: `{}`, PromiseID: "p1"}}}
}

func h4539Decode(t *testing.T, out string) (d, k int64) {
	t.Helper()
	a, b, ok := strings.Cut(out, ",")
	if !ok {
		t.Fatalf("the outcome's output is %q, want \"D,K\"", out)
	}
	d, _ = strconv.ParseInt(a, 10, 64)
	k, _ = strconv.ParseInt(b, 10, 64)
	return d, k
}

// (a) D and K, on a fresh call (check I) and on the replay of the history it left, and on a RESUMED call that passes D back.
func TestCleat4539PrototypeHTheOutcomeCarriesTheSameDeadlineAndAttemptOnReplayAndOnAResumedCall(t *testing.T) {
	t0 := time.Now().UnixMilli()
	w := &h4539World{t: t, store: h4539Pending(), clockMs: t0 + 1000} // inside the slice [t0, t0+6000)
	s := w.session(h4539History(t0), true, t0)
	packed, out := h4539Call(s, 0, 0)
	if byte(packed>>8) != callErrorUpdatePending || byte(packed) != 0 {
		t.Fatalf("the call returned call-error %d, error %d (%q), want callErrorUpdatePending", byte(packed>>8), byte(packed), out)
	}
	d1, k1 := h4539Decode(t, out)
	t.Logf("fresh interruption (check I): D=%d (virtual start %d + 60000), K=%d", d1, t0, k1)

	// The poll the SDK makes next delivers it, marked.
	buf := make([]byte, 1024)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	if _, found := decodeDelivery(t, ctx, buf, s.DurablePollUpdate(ctx, nil, 0, 1024)); !found {
		t.Fatalf("the poll after the interruption delivered nothing; history %v", evTypesOf(s.history))
	}
	if n := len(s.history); n != 3 || s.history[2].EventType != EventTypeUpdateReceived || !s.history[2].UpdateInterruptsWait {
		t.Fatalf("history after the poll %v, want [plugin_call await_signals update_received(marked)]", evTypesOf(s.history))
	}

	// REPLAY of what was written: the store is not read for the decision (it is emptied), and D and K are the same.
	w.store.pending = nil
	r := w.session(append([]EventRecord(nil), s.history...), true, t0)
	packed2, out2 := h4539Call(r, 0, 0)
	if byte(packed2>>8) != callErrorUpdatePending {
		t.Fatalf("the replay returned call-error %d (%q), want callErrorUpdatePending, decided from the history alone", byte(packed2>>8), out2)
	}
	d2, k2 := h4539Decode(t, out2)
	t.Logf("replay (store emptied): D=%d, K=%d", d2, k2)
	if d1 != d2 || k1 != k2 || out != out2 {
		t.Errorf("replay D,K = %q, fresh %q: the outcome must be byte-identical on replay", out2, out)
	}

	// A RESUMED call passes D back: the loop's deadline is D whatever its own clock reads. The session's clock here is 3 s later than the first.
	r2 := w.session(append([]EventRecord(nil), s.history...), true, t0+3000)
	_, out3 := h4539Call(r2, d1, k1)
	d3, _ := h4539Decode(t, out3)
	t.Logf("resumed call, session clock +3000ms, deadlineMs=%d passed in: D=%d", d1, d3)
	if d3 != d1 {
		t.Errorf("the resumed call reports D=%d, want the passed deadline %d unchanged", d3, d1)
	}
}

// (b) ONE decision across the slice deadline: check I fired inside the slice, then the clock crosses the slice's end BEFORE the poll runs. The poll must still deliver.
func TestCleat4539PrototypeHTheDeliveryHonoursTheDecisionEvenIfTheSliceExpiresBetweenTheTwo(t *testing.T) {
	t0 := time.Now().UnixMilli()
	w := &h4539World{t: t, store: h4539Pending(), clockMs: t0 + 1000}
	s := w.session(h4539History(t0), true, t0)
	if packed, out := h4539Call(s, 0, 0); byte(packed>>8) != callErrorUpdatePending {
		t.Fatalf("check I did not fire inside the slice: %d %q", byte(packed>>8), out)
	}
	w.clockMs = t0 + 7000 // past the slice's deadline t0+6000, between the check and the poll
	buf := make([]byte, 1024)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	_, found := decodeDelivery(t, ctx, buf, s.DurablePollUpdate(ctx, nil, 0, 1024))
	last := s.history[len(s.history)-1].EventType
	t.Logf("the clock crossed the slice deadline between check I and the poll: delivered=%v, history %v", found, evTypesOf(s.history))
	if !found || last != EventTypeUpdateReceived {
		t.Errorf("the poll delivered=%v and the history ends in %s: the await row is still unconsumed at the step, and the resumed call's claim would meet it (history %v)", found, last, evTypesOf(s.history))
	}
}

// (c) The open-update gate: an update delivered and not completed is its handler's, and a handler's own WaitForEvent is not interrupted by its own request.
func TestCleat4539PrototypeHAHandlersOwnWaitIsNotInterruptedByItsOwnRequest(t *testing.T) {
	t0 := time.Now().UnixMilli()
	w := &h4539World{t: t, store: h4539Pending(), clockMs: t0}
	s := w.session(nil, false, t0)
	s.noteDelivered("r1") // the request is open: delivered and not completed, and still pending in the store
	packed, out := h4539Call(s, 0, 0)
	t.Logf("with one update open and still pending: result %#x (%q), history %v, suspended %v", packed, out, evTypesOf(s.history), s.suspendErr != nil)
	if byte(packed>>8) == callErrorUpdatePending {
		t.Fatalf("the handler's own wait was interrupted by its own request")
	}
	if packed != callSuspendSentinel || len(s.history) != 2 || s.history[1].EventType != EventTypeAwaitSignals {
		t.Errorf("want the loop's own suspension [plugin_call await_signals] as on develop; got %#x, history %v", packed, evTypesOf(s.history))
	}
}
