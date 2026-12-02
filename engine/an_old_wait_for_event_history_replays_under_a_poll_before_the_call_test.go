package engine

import (
	"context"
	"testing"
)

// cleat#4539 step 1: the Go SDK now polls for updates BEFORE it calls WaitForEvent. A history written by the old SDK has no poll there: it holds the claim, the
// await, and an update delivered at the NEXT dispatch point. These tests replay that history under the new call order and show the new poll lands on the claim
// row, answers a clean nothing, and consumes nothing, so every later answer is the one the old code gave.
//
// The sessions here are built by hand over a fake store and a counting claim function; no worker and no real guest ran (UNMEASURED).

func claimRegistry(t *testing.T, counter *eventClaimCounter) *PluginRegistry {
	t.Helper()
	pr := NewPluginRegistry()
	if err := pr.Register("webhook-ingest", "await_webhook", counter.call); err != nil {
		t.Fatalf("registering the claim function: %v", err)
	}
	_, policy, _, ok := pr.Lookup("webhook-ingest", "await_webhook")
	if !ok {
		t.Fatal("the function did not register")
	}
	if policy.MayReInvokeOnReplay() {
		t.Fatal("this test is vacuous with a re-invocable function: replay would legitimately call it")
	}
	return pr
}

// rawPoll is intPoll without the decode: a replay divergence is error code 1 with the found flag clear, and decodeDelivery reads only the flag, so it cannot tell
// a divergence from "nothing found".
func rawPoll(t *testing.T, s *execSession) (int64, []byte) {
	t.Helper()
	buf := make([]byte, 1024)
	ctx := ctxWithMem(context.Background(), buf)
	return s.DurablePollUpdate(ctx, nil, 0, uint32(len(buf))), buf
}

func oldShapeHistory() []EventRecord {
	h := recordedClaimSequence()
	return append(h, EventRecord{
		Step: 4, EventType: EventTypeUpdateReceived,
		UpdateHandlerName: "bump", UpdatePayload: `{"i":0}`, UpdateRequestID: "bump\x00prom-1",
	})
}

func oldShapeSession(t *testing.T, counter *eventClaimCounter) *execSession {
	t.Helper()
	clock := intT
	store := &fakeUpdateStore{pending: []UpdateRequestInfo{{UpdateName: "arrived-later", Payload: `{"n":99}`, PromiseID: "prom-2"}}}
	return intSession(t, oldShapeHistory(), store, &clock, WithPluginRegistry(claimRegistry(t, counter)))
}

type oldShapeOutcome struct {
	waitOut            string
	calls              int
	delivered          updateDelivery
	found              bool
	stepCount, histLen int
	isReplay           bool
}

func finishOldShapeWait(t *testing.T, s *execSession, counter *eventClaimCounter) oldShapeOutcome {
	t.Helper()
	out, ok := callWaitForEvent(s, make([]byte, 512))
	if !ok {
		t.Fatalf("the replayed WaitForEvent reported a failure")
	}
	d, found := intPoll(t, s)
	return oldShapeOutcome{out, counter.calls, d, found, s.stepCount, len(s.history), s.isReplay}
}

func TestAnOldWaitForEventHistoryReplaysUnderAPollBeforeTheCall(t *testing.T) {
	// old arm: the call, then the next dispatch point.
	oldCounter := &eventClaimCounter{}
	old := finishOldShapeWait(t, oldShapeSession(t, oldCounter), oldCounter)

	// new arm: the new poll first. T2a reads it raw.
	newCounter := &eventClaimCounter{}
	s := oldShapeSession(t, newCounter)
	packed, buf := rawPoll(t, s)
	if packed != 0 {
		t.Fatalf("the new poll before WaitForEvent did not answer a clean nothing on an old-shape history: packed=%#x code=%d out=%q",
			packed, byte(packed), string(buf[:uint32(uint64(packed)>>32)]))
	}
	if s.stepCount != 0 || !s.isReplay || len(s.history) != len(oldShapeHistory()) {
		t.Fatalf("the new poll moved the session: stepCount=%d isReplay=%v len(history)=%d, want 0, true, %d", s.stepCount, s.isReplay, len(s.history), len(oldShapeHistory()))
	}
	nw := finishOldShapeWait(t, s, newCounter)

	if old.waitOut != `{"found":true,"payload":"PAID"}` || nw.waitOut != old.waitOut {
		t.Errorf("WaitForEvent output: old %q, new %q, want the recorded PAID in both", old.waitOut, nw.waitOut)
	}
	if old.calls != 0 || nw.calls != 0 {
		t.Errorf("live claim calls: old %d, new %d, want 0 in both", old.calls, nw.calls)
	}
	for name, o := range map[string]oldShapeOutcome{"old": old, "new": nw} {
		if !o.found || o.delivered.Name != "bump" || o.delivered.Payload != `{"i":0}` {
			t.Errorf("%s arm: the final poll delivered %+v (found=%v), want the recorded bump/{\"i\":0}, not the store's arrived-later", name, o.delivered, o.found)
		}
	}
	if old.stepCount != nw.stepCount || old.histLen != nw.histLen || old.isReplay != nw.isReplay {
		t.Errorf("the arms diverged: old %+v, new %+v", old, nw)
	}
}

// T2c: a fresh run with nothing pending records nothing at the new poll, so a run that polls before WaitForEvent writes the same rows as one that does not.
// The two arms run the same fresh WaitForEvent (the claim answers found=true at once) and differ only in the poll in front of it.
func TestAFreshPollBeforeWaitForEventWithNothingPendingRecordsNothing(t *testing.T) {
	run := func(poll bool) ([]EventRecord, string) {
		counter := &eventClaimCounter{outputs: []string{`{"found":true,"payload":"PAID"}`}}
		clock := intT
		s := intSession(t, nil, &fakeUpdateStore{}, &clock, WithPluginRegistry(claimRegistry(t, counter)))
		if poll {
			if _, found := intPoll(t, s); found {
				t.Fatal("a poll with nothing pending reported a delivery")
			}
			if len(s.history) != 0 {
				t.Fatalf("the poll recorded %d row(s) with nothing pending: %v", len(s.history), evTypesOf(s.history))
			}
		}
		out, ok := callWaitForEvent(s, make([]byte, 512))
		if !ok {
			t.Fatal("WaitForEvent reported a failure")
		}
		if counter.calls != 1 {
			t.Fatalf("%d live claim calls, want 1", counter.calls)
		}
		return s.history, out
	}
	without, outWithout := run(false)
	with, outWith := run(true)
	if outWith != outWithout || outWith != `{"found":true,"payload":"PAID"}` {
		t.Errorf("WaitForEvent output: with poll %q, without %q, want the claimed PAID in both", outWith, outWithout)
	}
	if len(without) == 0 {
		t.Fatal("the no-poll arm recorded nothing: the comparison is vacuous")
	}
	a, b := evTypesOf(with), evTypesOf(without)
	if len(a) != len(b) {
		t.Fatalf("a poll before WaitForEvent changed the rows written: with %v, without %v", a, b)
	}
	for i := range a {
		if a[i] != b[i] || with[i].Step != without[i].Step {
			t.Errorf("row %d differs: with poll %v step %d, without %v step %d", i, a[i], with[i].Step, b[i], without[i].Step)
		}
	}
}
