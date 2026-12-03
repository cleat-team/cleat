package engine

// cleat#4539 part 1, check I at the session level: what the host answers when a resumable wait_for_event call meets a history [plugin_call found:false,
// await_signals] with an update pending. Session level, and not Engine.Execute, because no real guest can hold an update open on demand (the gate), be put into a
// stopping or defer state between its claim and its await within one segment, or have the clock placed between two host calls. The end-to-end rows are in
// an_update_during_a_wait_for_event_waits_for_the_wait_test.go.
//
// Every row that expects the host to DECLINE has a control beside it with the same history and store and nothing that makes it decline, which must answer code 9.
// Without that control a decline could be a harness that cannot see the outcome (CLAUDE.md, "known-positive").

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

const checkIClaimNames = `["__evt:payment"]`

// checkISession replays [claim found:false, await_signals] on a session positioned at the call's start, with one update pending, a clock the test can move
// and the claim function registered. The await row is unexpired at *clock.
func checkISession(t *testing.T, clock *int64, store *fakeUpdateStore, hist []EventRecord, more ...EngineOption) *execSession {
	t.Helper()
	pr := NewPluginRegistry()
	counter := &eventClaimCounter{}
	if err := pr.Register("webhook-ingest", "await_webhook", counter.call); err != nil {
		t.Fatalf("registering the claim function: %v", err)
	}
	if hist == nil {
		hist = []EventRecord{
			pluginClaimRecord(0, `{"found":false}`),
			{Step: 1, EventType: EventTypeAwaitSignals, SignalNames: checkIClaimNames, TimeoutMs: eventRecheckMs, TimestampMs: *clock - 1000},
		}
	}
	more = append(more, WithPluginRegistry(pr), WithSignalStore(&awaitWorld{deliveries: map[string][]SignalDelivery{}}))
	return intSession(t, hist, store, clock, more...)
}

// checkICall makes the resumable call and returns the call-error byte, the error byte and the output.
func checkICall(s *execSession, timeoutMs, deadlineMs, startAttempt int64) (callErr, errCode byte, out string) {
	buf := make([]byte, 4096)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	packed := s.WaitForEventResumable(ctx, nil, "webhook-ingest", "await_webhook", "{}", checkIClaimNames, timeoutMs, deadlineMs, startAttempt, 0, 4096)
	if packed == callSuspendSentinel {
		return 0xFF, 0xFF, "stop"
	}
	return byte(packed >> 8), byte(packed), string(buf[:uint32(uint64(packed)>>40)])
}

func checkIRows(s *execSession) string { return fmt.Sprint(evTypesOf(s.history)) }

const checkIWantRows = "[plugin_call await_signals]"

// A wait made inside an update handler is that handler's own and is not interrupted by its own request.
func TestAWaitInsideAnUpdateHandlerIsNotInterruptedByItsOwnRequest(t *testing.T) {
	clock := intT
	for _, tc := range []struct {
		name      string
		open      map[string]bool
		wantCode9 bool
	}{
		{"control: no update open", nil, true},
		{"one request is open and still pending", map[string]bool{intUpdate.RequestID: true}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
			s := checkISession(t, &clock, store, nil)
			s.openUpdates = tc.open
			callErr, _, out := checkICall(s, 60_000, 0, 0)
			if got := callErr == callErrorUpdatePending; got != tc.wantCode9 {
				t.Errorf("call-error %d (output %q): handed code 9 = %v, want %v", callErr, out, got, tc.wantCode9)
			}
			if (s.waitInterrupt != nil) != tc.wantCode9 {
				t.Errorf("waitInterrupt = %v, want set only when code 9 was handed", s.waitInterrupt)
			}
			if !tc.wantCode9 && checkIRows(s) != checkIWantRows {
				t.Errorf("history is %s, want %s as on develop", checkIRows(s), checkIWantRows)
			}
		})
	}
}

// Check I declines on a stopping worker and in a defer segment: the await that follows is refused on its own, and the update stays pending for the next segment.
func TestCheckIDeclinesOnAStoppingWorkerAndInADeferSegment(t *testing.T) {
	down := make(chan struct{})
	close(down)
	for _, tc := range []struct {
		name      string
		opts      []EngineOption
		wantCode9 bool
	}{
		{"control: neither", nil, true},
		{"the worker is shutting down", []EngineOption{WithShutdownSignal(down)}, false},
		{"a defer segment", []EngineOption{WithDeferPhase()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := intT
			store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
			s := checkISession(t, &clock, store, nil, tc.opts...)
			callErr, _, out := checkICall(s, 60_000, 0, 0)
			if got := callErr == callErrorUpdatePending; got != tc.wantCode9 {
				t.Errorf("call-error %d (output %q): handed code 9 = %v, want %v", callErr, out, got, tc.wantCode9)
			}
			if (s.waitInterrupt != nil) != tc.wantCode9 {
				t.Errorf("waitInterrupt = %v, want set only when code 9 was handed", s.waitInterrupt)
			}
			if !tc.wantCode9 && checkIRows(s) != checkIWantRows {
				t.Errorf("history is %s, want %s", checkIRows(s), checkIWantRows)
			}
		})
	}
}

// The one-decision handoff: check I decided to interrupt, then the clock passes the slice's end BEFORE the SDK's poll runs. The poll delivers anyway, because it
// honours the decision and does not read the clock again.
func TestTheDeliveryHonoursCheckIsDecisionWhenTheSliceEndsBetweenThem(t *testing.T) {
	clock := intT
	store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
	s := checkISession(t, &clock, store, nil)
	if callErr, _, out := checkICall(s, 60_000, 0, 0); callErr != callErrorUpdatePending {
		t.Fatalf("PRECONDITION FAILED: check I did not interrupt (call-error %d, output %q)", callErr, out)
	}
	clock = intT + 10*eventRecheckMs // the slice's end (stamp + 6000) is far behind the clock now
	d, found := intPoll(t, s)
	if !found {
		t.Fatalf("delivered=false: the poll decided again on a clock that had passed the slice's end, instead of honouring check I's decision; history %s", checkIRows(s))
	}
	if d.Name != "bump" {
		t.Errorf("delivered %+v, want the pending update", d)
	}
	if got := fmt.Sprint(evTypesOf(s.history)); got != "[plugin_call await_signals update_received]" {
		t.Errorf("history is %s, want [plugin_call await_signals update_received]: the await row is consumed and the delivery lands after it", got)
	}
	if s.waitInterrupt != nil {
		t.Error("the decision outlived the poll it was made for")
	}
}

func checkIParse(t *testing.T, out string) (d, k int64) {
	t.Helper()
	p := strings.Split(out, ",")
	if len(p) != 2 {
		t.Fatalf("the output %q is not \"D,K\"", out)
	}
	var err error
	if d, err = strconv.ParseInt(p[0], 10, 64); err != nil {
		t.Fatalf("D in %q: %v", out, err)
	}
	if k, err = strconv.ParseInt(p[1], 10, 64); err != nil {
		t.Fatalf("K in %q: %v", out, err)
	}
	return d, k
}

// D and K are the same on the fresh interruption, on its replay with the store EMPTIED, and on a resumed call whose durable clock is later.
func TestTheInterruptionCarriesTheSameDeadlineAndAttemptFreshOnReplayAndOnResume(t *testing.T) {
	const attempt = int64(3)
	clock := intT

	// (a) fresh.
	storeA := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
	sa := checkISession(t, &clock, storeA, nil)
	callErr, _, outA := checkICall(sa, 60_000, 0, attempt)
	if callErr != callErrorUpdatePending {
		t.Fatalf("PRECONDITION FAILED: (a) check I did not interrupt (call-error %d, output %q)", callErr, outA)
	}
	dA, kA := checkIParse(t, outA)
	if kA != attempt {
		t.Errorf("(a) K = %d, want the attempt the call was at (%d)", kA, attempt)
	}

	// (b) replay from the history the delivery left, with an EMPTY store: the decision is the history's.
	hist := append([]EventRecord(nil), sa.history...)
	hist = append(hist, EventRecord{Step: 2, EventType: EventTypeUpdateReceived, UpdateHandlerName: "bump", UpdatePayload: `{"i":0}`, UpdateRequestID: "u3:4:bump0:prom-1", UpdateInterruptsWait: true})
	storeB := &fakeUpdateStore{}
	sb := checkISession(t, &clock, storeB, hist)
	callErr, _, outB := checkICall(sb, 60_000, 0, attempt)
	if callErr != callErrorUpdatePending {
		t.Fatalf("(b) the replay did not answer code 9 from the history (call-error %d, output %q): it read the store, which is empty", callErr, outB)
	}
	if outB != outA {
		t.Errorf("(b) replay D,K = %q, fresh = %q", outB, outA)
	}
	if sb.waitInterrupt != nil {
		t.Error("(b) a replayed decision set waitInterrupt: only a fresh one hands the poll a decision")
	}

	// (c) a resumed call: the SDK passes D back, and the durable clock is later (the delivery took time).
	laterClock := intT + 5000
	storeC := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
	sc := checkISession(t, &laterClock, storeC, nil)
	callErr, _, outC := checkICall(sc, 60_000, dA, kA)
	if callErr != callErrorUpdatePending {
		t.Fatalf("PRECONDITION FAILED: (c) check I did not interrupt (call-error %d, output %q)", callErr, outC)
	}
	if dC, kC := checkIParse(t, outC); dC != dA || kC != kA {
		t.Errorf("(c) resumed D,K = %d,%d, want the passed %d,%d unchanged: a resumed call that recomputes its deadline from the later clock overshoots the original", dC, kC, dA, kA)
	}
}
