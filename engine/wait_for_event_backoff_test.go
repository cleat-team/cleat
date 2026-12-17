package engine

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
)

// awaitTimeouts returns the TimeoutMs of every await_signals record, in order.
func awaitTimeouts(hist []EventRecord) []int64 {
	var out []int64
	for _, r := range hist {
		if r.EventType == EventTypeAwaitSignals {
			out = append(out, r.TimeoutMs)
		}
	}
	return out
}

func idleWaitTail(t *testing.T) []EventRecord {
	t.Helper()
	var hist []EventRecord
	elapsed := int64(0)
	for range 8 {
		s, word, _ := idleWaitSegment(t, hist, elapsed, &eventClaimCounter{})
		if word != callSuspendSentinel || s.suspendErr == nil {
			t.Fatalf("wait at +%d ms: result=%d, suspend=%v", elapsed, word, s.suspendErr)
		}
		hist = s.history
		elapsed = s.suspendErr.Until.UnixMilli() - idleWaitStartMs
	}
	want := []int64{6000, 12000, 24000, 48000, 96000, 192000, 300000, 6_522_000}
	if got := awaitTimeouts(hist); !slices.Equal(got, want) || len(hist) != 16 || elapsed != idleWaitTimeoutMs {
		t.Fatalf("awaits=%v records=%d wake=+%d ms, want %v, 16 records and original deadline", got, len(hist), elapsed, want)
	}
	return hist
}

// TestAFreshWaitForEventBacksOffAndItsHistoryStaysBounded verifies that
// an idle wait parks after the ramp and makes one final claim at its deadline.
func TestAFreshWaitForEventBacksOffAndItsHistoryStaysBounded(t *testing.T) {
	tail := idleWaitTail(t)
	for _, found := range []bool{false, true} {
		out := `{"found":false}`
		if found {
			out = `{"found":true,"payload":"PAID"}`
		}
		counter := &eventClaimCounter{outputs: []string{out}}
		s, word, buf := idleWaitSegment(t, slices.Clone(tail), idleWaitTimeoutMs, counter)
		if word == callSuspendSentinel || s.suspendErr != nil || counter.calls != 1 || len(s.history) != 17 {
			t.Fatalf("found=%v: expiry word=%d suspend=%v claims=%d records=%d", found, word, s.suspendErr, counter.calls, len(s.history))
		}
		msg := string(buf[:uint64(word)>>40])
		if found && (byte(word) != 0 || msg != out) {
			t.Errorf("last claim found the event but returned %q, word=%#x", msg, word)
		}
		if !found && (byte(word>>8) == 0 || !strings.Contains(msg, "within 7200000ms")) {
			t.Errorf("last claim missed but returned %q, word=%#x", msg, word)
		}
	}
}

func TestWaitForEventTailSignalReclaimsBeforeExpiry(t *testing.T) {
	tail := idleWaitTail(t)
	for _, found := range []bool{false, true} {
		out := `{"found":false}`
		if found {
			out = `{"found":true,"payload":"paid-nonce"}`
		}
		counter := &eventClaimCounter{outputs: []string{out}}
		delivery := newScriptedSignalStore()
		delivery.queue("__evt:payment", "{}")
		s, word, buf := idleWaitSegment(t, slices.Clone(tail), 1_500_000, counter, WithSignalStore(delivery))
		if counter.calls != 1 || len(s.history) < 18 || s.history[16].EventType != EventTypeSignalReceived {
			t.Fatalf("found=%v: early wake made %d claims and left %d records, want a recorded signal and one claim", found, counter.calls, len(s.history))
		}
		if found {
			if word == callSuspendSentinel || byte(word) != 0 || string(buf[:uint64(word)>>40]) != out {
				t.Fatalf("matching delivery did not return the claim output: word=%#x", word)
			}
		} else if word != callSuspendSentinel || s.suspendErr == nil ||
			s.suspendErr.Until.UnixMilli() != idleWaitStartMs+idleWaitTimeoutMs ||
			s.history[len(s.history)-1].TimeoutMs != 5_700_000 {
			t.Fatalf("spurious wake did not park for the remaining 5700000 ms: word=%#x suspend=%v", word, s.suspendErr)
		}
	}
}

func TestWaitForEventClipsTheRampToAShortBudget(t *testing.T) {
	for _, tc := range []struct {
		budget int64
		want   []int64
	}{
		{0, nil},
		{2000, []int64{2000}},
	} {
		counter := &eventClaimCounter{}
		s := waitForEventSession(t, counter, nil, false)
		// A fixed durable anchor in the future keeps both claims and awaits
		// pinned to the same stamp until the test's budget expires.
		s.nowMs = idleWaitStartMs
		s.engine.nowFn = func() int64 { return idleWaitStartMs }
		buf := make([]byte, 512)
		ctx := contextWithRawMemBuf(context.Background(), buf)
		word := s.WaitForEvent(ctx, nil, "webhook-ingest", "await_webhook", "{}", `["__evt:payment"]`, tc.budget, 0, 400)
		if got := awaitTimeouts(s.history); !slices.Equal(got, tc.want) || counter.calls != 1 || (word == callSuspendSentinel) != (tc.budget > 0) {
			t.Errorf("budget=%d: duration list=%v word=%#x claims=%d, want %v and one claim", tc.budget, got, word, counter.calls, tc.want)
		}
	}
}

// Shift the durable clock floor between the claim and the recorded await.
type tailAwaitStampStore struct {
	awaitProbeStore
	session *execSession
}

func (s *tailAwaitStampStore) PollSignal(context.Context, string, string) (SignalDelivery, bool, error) {
	s.session.nowMs += 5
	return SignalDelivery{}, false, nil
}

func TestWaitForEventVeryLongTailUsesTheSameDurationOnLiveAndReplay(t *testing.T) {
	s := waitForEventSession(t, &eventClaimCounter{}, nil, false)
	s.nowMs = idleWaitStartMs
	s.engine.nowFn = func() int64 { return idleWaitStartMs }
	buf := make([]byte, 512)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	const names = `["__evt:payment"]`
	call := func(s *execSession) int64 {
		return s.WaitForEventResumable(ctx, nil, "webhook-ingest", "await_webhook", "{}", names, math.MaxInt64, 0, 7, 0, 400)
	}
	s.engine.signalStore = &tailAwaitStampStore{session: s}
	wantUntil := idleWaitStartMs + 5 + maxGuestWaitMs
	if word := call(s); word != callSuspendSentinel || s.suspendErr == nil || s.suspendErr.Until.UnixMilli() != wantUntil {
		t.Fatalf("long fresh tail: word=%#x suspend=%v, want wake at %d", word, s.suspendErr, wantUntil)
	}
	counter := &eventClaimCounter{}
	r := waitForEventSession(t, counter, s.history, true)
	r.nowMs = idleWaitStartMs
	r.engine.nowFn = func() int64 { return idleWaitStartMs + 1_500_000 }
	if word := call(r); word != callSuspendSentinel || r.suspendErr == nil || r.suspendErr.Until.UnixMilli() != wantUntil ||
		counter.calls != 0 || len(r.history) != 2 {
		t.Fatalf("long replayed tail: word=%#x suspend=%v claims=%d records=%d", word, r.suspendErr, counter.calls, len(r.history))
	}
}

// The compatibility claim: a history the 6 s code recorded replays under this
// code with no plugin call the history does not answer, and returns the same
// claim. The fixture was written by the code BEFORE this change (see its
// _comment), so this is a replay of what shipped, not of what this code writes.
func loadPre3806History(t *testing.T) (hist []EventRecord, claimed string) {
	t.Helper()
	raw, err := os.ReadFile("testdata/wait_for_event_history_pre3806.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Claimed string        `json:"claimed"`
		History []EventRecord `json:"history"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.History) != 15 {
		t.Fatalf("the fixture has %d records, want 15; it was regenerated or damaged", len(doc.History))
	}
	for _, w := range awaitTimeouts(doc.History) {
		if w != 6000 {
			t.Fatalf("the fixture holds an await of %d ms; it must be a history the 6 s code wrote", w)
		}
	}
	return doc.History, doc.Claimed
}

func TestAHistoryRecordedBeforeTheBackoffReplaysUnchanged(t *testing.T) {
	hist, claimed := loadPre3806History(t)
	counter := &eventClaimCounter{}
	s := waitForEventSession(t, counter, hist, true)

	buf := make([]byte, 512)
	got, ok := callWaitForEvent(s, buf)
	if !ok {
		t.Fatalf("replaying the recorded history failed: %q", string(buf[:64]))
	}
	if got != claimed {
		t.Errorf("replay returned %q, the recording claimed %q", got, claimed)
	}
	if counter.calls != 0 {
		t.Fatalf("replay called the plugin %d time(s); a recorded history answers every claim", counter.calls)
	}
	if s.stepCount != len(hist) {
		t.Errorf("replay consumed %d of %d records", s.stepCount, len(hist))
	}
}

// TestAnInFlightWaitContinuesOnTheNewScheduleFromWhereItWas verifies that
// replay honors the recorded 300 s slice before parking until the original deadline.
func TestAnInFlightWaitContinuesOnTheNewScheduleFromWhereItWas(t *testing.T) {
	// A shipped worker would record another 300 s slice where the new
	// worker first parks for the tail. Construct that old pending frontier.
	var hist []EventRecord
	var elapsed int64
	for _, delay := range []int64{6000, 12_000, 24_000, 48_000, 96_000, 192_000, 300_000, 300_000} {
		stamp := idleWaitStartMs + elapsed
		claim := pluginClaimRecord(len(hist), `{"found":false}`)
		claim.TimestampMs = stamp
		hist = append(hist, claim, EventRecord{Step: len(hist) + 1, EventType: EventTypeAwaitSignals,
			SignalNames: `["__evt:payment"]`, TimestampMs: stamp, TimeoutMs: delay})
		elapsed += delay
	}

	counter := &eventClaimCounter{}
	s, word, _ := idleWaitSegment(t, slices.Clone(hist), elapsed-1, counter)
	if word != callSuspendSentinel || s.suspendErr == nil || s.suspendErr.Until.UnixMilli() != idleWaitStartMs+elapsed ||
		counter.calls != 0 || len(s.history) != len(hist) {
		t.Fatalf("historical slice: word=%#x suspend=%v claims=%d records=%d", word, s.suspendErr, counter.calls, len(s.history))
	}
	counter = &eventClaimCounter{}
	s, word, _ = idleWaitSegment(t, hist, elapsed, counter)
	if word != callSuspendSentinel || s.suspendErr == nil || s.suspendErr.Until.UnixMilli() != idleWaitStartMs+idleWaitTimeoutMs ||
		counter.calls != 1 || len(s.history) != 18 || s.history[17].TimeoutMs != idleWaitTimeoutMs-elapsed {
		t.Fatalf("fresh tail after historical slice: word=%#x suspend=%v claims=%d records=%d", word, s.suspendErr, counter.calls, len(s.history))
	}
}

// An update between the tail claim and await carries the same deadline
// and attempt into a resumed call after the handler has run.
func TestWaitForEventResumesTheTailWithItsOriginalDeadline(t *testing.T) {
	const startAttempt = int64(7)
	now := idleWaitStartMs
	store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
	s := checkISession(t, &now, store, []EventRecord{})
	s.nowMs = now
	callErr, _, out := checkICall(s, idleWaitTimeoutMs, 0, startAttempt)
	if callErr != callErrorUpdatePending {
		t.Fatalf("tail claim returned call-error %d, want update pending", callErr)
	}
	deadline, attempt := checkIParse(t, out)
	if deadline != idleWaitStartMs+idleWaitTimeoutMs || attempt != startAttempt {
		t.Fatalf("interruption carries %d,%d, want the original deadline and attempt", deadline, attempt)
	}
	now += 5000
	r := checkISession(t, &now, &fakeUpdateStore{}, []EventRecord{})
	r.nowMs = now
	checkICall(r, idleWaitTimeoutMs, deadline, attempt)
	aw := awaitRows(r)
	if r.suspendErr == nil || r.suspendErr.Until.UnixMilli() != deadline ||
		len(aw) != 1 || aw[0].TimeoutMs != idleWaitTimeoutMs-5000 {
		t.Fatalf("resumed tail: suspend=%v await rows=%+v, want original deadline %d", r.suspendErr, aw, deadline)
	}
}

func TestWaitForEventCarriedTailUsesThePersistedStamp(t *testing.T) {
	const attempt = 7
	deadline := idleWaitStartMs + idleWaitTimeoutMs
	for _, now := range []int64{idleWaitStartMs + 5, deadline + 5} {
		counter := &eventClaimCounter{}
		s := waitForEventSession(t, counter, nil, false)
		s.nowMs = idleWaitStartMs
		s.engine.nowFn = func() int64 { return now }
		buf := make([]byte, 512)
		ctx := contextWithRawMemBuf(context.Background(), buf)
		word := s.waitForEventLoop(ctx, nil, "webhook-ingest", "await_webhook", "{}",
			waitTestSignals, idleWaitTimeoutMs, deadline, attempt, true, deadline, deadline, 0, 400)
		aw := awaitRows(s)
		if len(aw) != 1 || aw[0].TimestampMs != now {
			t.Fatalf("carried tail rows=%+v, want one await stamped %d", aw, now)
		}
		if now < deadline {
			if word != callSuspendSentinel || s.suspendErr == nil || s.suspendErr.Until.UnixMilli() != deadline ||
				aw[0].TimeoutMs != deadline-now {
				t.Fatalf("carried tail: word=%#x suspend=%v timeout=%d, want wake at %d", word, s.suspendErr, aw[0].TimeoutMs, deadline)
			}
		} else if word == callSuspendSentinel || s.suspendErr != nil || aw[0].TimeoutMs != 1 ||
			!strings.Contains(string(buf[:uint64(word)>>40]), "deadline carried") {
			t.Fatalf("expired carried tail: word=%#x suspend=%v timeout=%d", word, s.suspendErr, aw[0].TimeoutMs)
		}
	}
}
