package engine

// cleat#4539 part 2, check F at the session level: an update pending when a slice of a resumable wait_for_event EXPIRES, before the loop records its next await.
// Session level, as check_i_interrupts_a_wait_for_event_test.go is, because no real guest can be put into a stopping or defer state between its claim and its
// await, or be handed a store whose second read differs. The end-to-end rows are in check_f_interrupts_a_wait_for_event_end_to_end_test.go.
//
// Replays stop at the completion (P = H[:3]) and never replay a trailing fresh await_signals: this test's clock is the fixed intT and a fresh await would be read
// against it, and at an unexpired trailing await check I's FRESH arm reads the store and correctly delivers another pending request, which would make "never
// delivered" false for a good reason. What follows P is asserted on the WRITTEN history only.
//
// Every row that expects the host to DECLINE has a control beside it with the same history and store that must answer code 9 (the known-positive).

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// checkFChain is the stored checksum chain of h: computeEventChecksum over each row and its predecessor's checksum.
func checkFChain(h []EventRecord) []string {
	prev, out := "", make([]string, len(h))
	for i, r := range h {
		prev = computeEventChecksum(r, prev)
		out[i] = prev
	}
	return out
}

// fHist is the claim that found nothing, replayed, so the call reaches the frontier with no await recorded.
func fHist() []EventRecord { return []EventRecord{pluginClaimRecord(0, `{"found":false}`)} }

// scriptedReadsStore answers the first read as the embedded store does and every later one with then().
type scriptedReadsStore struct {
	*fakeUpdateStore
	reads int
	then  func() ([]UpdateRequestInfo, error)
}

func (s *scriptedReadsStore) GetPendingUpdateRequests(ctx context.Context, wf string) ([]UpdateRequestInfo, error) {
	s.reads++
	if s.reads > 1 {
		return s.then()
	}
	return s.fakeUpdateStore.GetPendingUpdateRequests(ctx, wf)
}

func TestCheckFInterruptsAtTheFrontierBeforeTheAwaitIsRecorded(t *testing.T) {
	for _, attempt := range []int64{0, 3} {
		t.Run(fmt.Sprintf("attempt %d", attempt), func(t *testing.T) {
			clock := intT
			store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
			s := checkISession(t, &clock, store, fHist())
			callErr, errCode, out := checkICall(s, 60_000, 0, attempt)
			if callErr != callErrorUpdatePending || errCode != 0 {
				t.Fatalf("call-error %d err %d (output %q): handed code 9 = false, want true", callErr, errCode, out)
			}
			d, k := checkIParse(t, out)
			if d != intT+60_000 || k != attempt {
				t.Errorf("D,K = %d,%d, want %d,%d", d, k, intT+60_000, attempt)
			}
			if got := fmt.Sprint(evTypesOf(s.history)); got != "[plugin_call]" {
				t.Errorf("history is %s, want [plugin_call]: F answers before any await is recorded", got)
			}
			if s.waitInterrupt == nil || s.waitInterrupt.step != len(s.history) {
				t.Errorf("waitInterrupt = %+v, want a decision at the frontier step %d", s.waitInterrupt, len(s.history))
			}
			del, found := intPoll(t, s)
			if !found || del.Name != "bump" {
				t.Fatalf("the poll delivered %+v found=%v, want bump", del, found)
			}
			if got := fmt.Sprint(evTypesOf(s.history)); got != "[plugin_call update_received]" {
				t.Errorf("history is %s, want [plugin_call update_received]", got)
			}
			if s.history[1].UpdateInterruptsWait {
				t.Error("F's delivery is marked as interrupting a wait: only check I's is")
			}
			if s.waitInterrupt != nil {
				t.Error("the decision outlived the poll it was made for")
			}
		})
	}
	t.Run("control: nothing pending records the await", func(t *testing.T) {
		clock := intT
		s := checkISession(t, &clock, &fakeUpdateStore{}, fHist())
		callErr, _, out := checkICall(s, 60_000, 0, 0)
		if callErr == callErrorUpdatePending {
			t.Fatalf("handed code 9 with nothing pending (output %q)", out)
		}
		if got := fmt.Sprint(evTypesOf(s.history)); got != checkIWantRows {
			t.Errorf("history is %s, want %s", got, checkIWantRows)
		}
	})
}

// Check F declines where check I does, through the same helpers.
func TestCheckFDeclinesWhereCheckIDeclines(t *testing.T) {
	down := make(chan struct{})
	close(down)
	for _, tc := range []struct {
		name      string
		open      map[string]bool
		opts      []EngineOption
		wantCode9 bool
	}{
		{"control: neither", nil, nil, true},
		{"an update is open in this execution", map[string]bool{intUpdate.RequestID: true}, nil, false},
		{"the worker is shutting down", nil, []EngineOption{WithShutdownSignal(down)}, false},
		{"a defer segment", nil, []EngineOption{WithDeferPhase()}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := intT
			store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
			s := checkISession(t, &clock, store, fHist(), tc.opts...)
			s.openUpdates = tc.open
			callErr, _, out := checkICall(s, 60_000, 0, 0)
			if got := callErr == callErrorUpdatePending; got != tc.wantCode9 {
				t.Errorf("call-error %d (output %q): handed code 9 = %v, want %v", callErr, out, got, tc.wantCode9)
			}
			if (s.waitInterrupt != nil) != tc.wantCode9 {
				t.Errorf("waitInterrupt = %v, want set only when code 9 was handed", s.waitInterrupt)
			}
		})
	}
}

// The old import is never handed code 9, whatever is pending.
func TestTheOldImportIsNotHandedCheckF(t *testing.T) {
	clock := intT
	store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
	s := checkISession(t, &clock, store, fHist())
	buf := make([]byte, 4096)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	packed := s.WaitForEvent(ctx, nil, "webhook-ingest", "await_webhook", "{}", checkIClaimNames, 60_000, 0, 4096)
	if byte(packed>>8) == callErrorUpdatePending {
		t.Fatal("the old import was handed code 9")
	}
	if got := fmt.Sprint(evTypesOf(s.history)); got != checkIWantRows {
		t.Errorf("history is %s, want %s", got, checkIWantRows)
	}
	s2 := checkISession(t, &clock, store, fHist())
	if callErr, _, _ := checkICall(s2, 60_000, 0, 0); callErr != callErrorUpdatePending {
		t.Errorf("control: the resumable import gave call-error %d, want code 9", callErr)
	}
}

// writeFHistory runs check F fresh, the poll, the completion and the resumed call, and returns the written history and the first call's output.
func writeFHistory(t *testing.T) (hist []EventRecord, firstOut string) {
	t.Helper()
	clock := intT
	store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
	s := checkISession(t, &clock, store, fHist())
	callErr, _, out := checkICall(s, 60_000, 0, 0)
	if callErr != callErrorUpdatePending {
		t.Fatalf("PRECONDITION FAILED: check F did not interrupt (call-error %d, output %q)", callErr, out)
	}
	d, k := checkIParse(t, out)
	del, found := intPoll(t, s)
	if !found {
		t.Fatal("PRECONDITION FAILED: the poll delivered nothing")
	}
	if r := s.DurableCompleteUpdate(context.Background(), nil, del.RequestID, `"ok"`, ""); r != 0 {
		t.Fatalf("PRECONDITION FAILED: completing the update returned %d", r)
	}
	if callErr, _, out2 := checkICall(s, 60_000, d, k); callErr == callErrorUpdatePending {
		t.Fatalf("PRECONDITION FAILED: the resumed call interrupted again (%q)", out2)
	}
	if got := fmt.Sprint(evTypesOf(s.history)); got != "[plugin_call update_received update_completed plugin_call await_signals]" {
		t.Fatalf("PRECONDITION FAILED: written history is %s", got)
	}
	return append([]EventRecord(nil), s.history...), out
}

// replayP replays P = H[:3] (the claim, the delivery, the completion) with exactly the calls that consume it, in a session over store.
func replayP(t *testing.T, h []EventRecord, store *fakeUpdateStore, noStore bool) (s *execSession, out string, del updateDelivery, found bool) {
	t.Helper()
	clock := intT
	s = checkISession(t, &clock, store, h[:3])
	if noStore {
		s.engine.updateStore = nil
	}
	var callErr byte
	callErr, _, out = checkICall(s, 60_000, 0, 0)
	if callErr != callErrorUpdatePending {
		t.Errorf("the replay did not answer code 9 (call-error %d, output %q): it read the store or declined", callErr, out)
		return s, out, del, false
	}
	if s.waitInterrupt != nil {
		t.Error("a replayed decision set waitInterrupt: only a fresh one hands the poll a decision")
	}
	del, found = intPoll(t, s)
	if found {
		s.DurableCompleteUpdate(context.Background(), nil, del.RequestID, `"ok"`, "")
	}
	return s, out, del, found
}

func checkReplayClean(t *testing.T, s *execSession, p []EventRecord) {
	t.Helper()
	if got := fmt.Sprint(evTypesOf(s.history)); got != fmt.Sprint(evTypesOf(p)) {
		t.Errorf("history grew or changed on replay: %s, want %s", got, fmt.Sprint(evTypesOf(p)))
	}
	if s.stepCount != len(p) {
		t.Errorf("stepCount = %d, want %d", s.stepCount, len(p))
	}
	if want := checkFChain(p)[len(p)-1]; s.lastChecksum != want {
		t.Errorf("lastChecksum = %q, want the stored chain's %q", s.lastChecksum, want)
	}
}

func TestCheckFIsReplayedFromTheHistoryNotTheStore(t *testing.T) {
	h, outA := writeFHistory(t)
	if h[2].EventType != EventTypeUpdateCompleted || h[3].EventType != EventTypePluginCall || h[4].EventType != EventTypeAwaitSignals {
		t.Fatalf("PRECONDITION FAILED: unexpected history shape %v", evTypesOf(h))
	}
	for _, tc := range []struct {
		name  string
		store *fakeUpdateStore
	}{
		{"the store is empty", &fakeUpdateStore{}},
		{"the store holds a different request", &fakeUpdateStore{pending: []UpdateRequestInfo{{UpdateName: "other", Payload: `{"n":9}`, PromiseID: "prom-9"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, outB, del, found := replayP(t, h, tc.store, false)
			if outB != outA {
				t.Errorf("replay D,K = %q, fresh = %q", outB, outA)
			}
			if !found || del.Name != "bump" {
				t.Errorf("the replayed poll delivered %+v found=%v, want the recorded bump", del, found)
			}
			if strings.Contains(fmt.Sprint(s.history), "replay divergence") {
				t.Error("a replay divergence was recorded")
			}
			checkReplayClean(t, s, h[:3])
		})
	}
}

// F's decision is handed to the poll, which delivers from F's read: a second read that finds nothing or fails cannot leave the next claim at the step F's replay reads.
func TestCheckFHandsItsDecisionToThePoll(t *testing.T) {
	for _, tc := range []struct {
		name string
		then func() ([]UpdateRequestInfo, error)
	}{
		{"the second read finds nothing", func() ([]UpdateRequestInfo, error) { return nil, nil }},
		{"the second read fails", func() ([]UpdateRequestInfo, error) { return nil, fmt.Errorf("store unavailable") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := intT
			store := &scriptedReadsStore{fakeUpdateStore: &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}, then: tc.then}
			s := checkISession(t, &clock, store.fakeUpdateStore, fHist(), WithUpdateStore(store))
			callErr, _, out := checkICall(s, 60_000, 0, 0)
			if callErr != callErrorUpdatePending || store.reads != 1 {
				t.Fatalf("call-error %d reads %d (output %q), want code 9 after one read", callErr, store.reads, out)
			}
			del, found := intPoll(t, s)
			if !found {
				t.Fatalf("delivered=false: the poll read the store again instead of honouring check F's decision; history %s", checkIRows(s))
			}
			if store.reads != 1 || del.Name != "bump" {
				t.Errorf("reads %d, delivered %+v", store.reads, del)
			}
			if got := fmt.Sprint(evTypesOf(s.history)); got != "[plugin_call update_received]" {
				t.Errorf("history is %s", got)
			}
			// Follow the SDK, then replay what was written with an empty store.
			s.DurableCompleteUpdate(context.Background(), nil, del.RequestID, `"ok"`, "")
			d, k := checkIParse(t, out)
			store.then = func() ([]UpdateRequestInfo, error) { return nil, nil }
			checkICall(s, 60_000, d, k)
			h := append([]EventRecord(nil), s.history...)
			if len(h) < 3 {
				t.Fatalf("written history too short: %s", checkIRows(s))
			}
			rs, _, _, rfound := replayP(t, h, &fakeUpdateStore{}, false)
			if !rfound {
				t.Error("the replay did not deliver")
			}
			checkReplayClean(t, rs, h[:3])
		})
	}
}

// Part 1's interrupted history (check I) replays the same with a store holding only another request, and with the store emptied.
func TestCheckIIsReplayedTheSameWithADifferentRequestInTheStore(t *testing.T) {
	clock := intT
	sa := checkISession(t, &clock, &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}, nil)
	callErr, _, outA := checkICall(sa, 60_000, 0, 0)
	if callErr != callErrorUpdatePending {
		t.Fatalf("PRECONDITION FAILED: check I did not interrupt (%d)", callErr)
	}
	del, found := intPoll(t, sa)
	if !found {
		t.Fatal("PRECONDITION FAILED: nothing delivered")
	}
	sa.DurableCompleteUpdate(context.Background(), nil, del.RequestID, `"ok"`, "")
	h := append([]EventRecord(nil), sa.history...)
	if got := fmt.Sprint(evTypesOf(h)); got != "[plugin_call await_signals update_received update_completed]" || !h[2].UpdateInterruptsWait {
		t.Fatalf("PRECONDITION FAILED: history %s", got)
	}
	for _, tc := range []struct {
		name  string
		store *fakeUpdateStore
	}{
		{"a different request", &fakeUpdateStore{pending: []UpdateRequestInfo{{UpdateName: "other", Payload: `{"n":9}`, PromiseID: "prom-9"}}}},
		{"the store is empty", &fakeUpdateStore{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := checkISession(t, &clock, tc.store, h)
			callErr, _, outB := checkICall(s, 60_000, 0, 0)
			if callErr != callErrorUpdatePending {
				t.Fatalf("the replay did not answer code 9 (call-error %d, output %q)", callErr, outB)
			}
			if outB != outA {
				t.Errorf("replay D,K = %q, fresh = %q", outB, outA)
			}
			d, f := intPoll(t, s)
			if !f || d.Name != "bump" {
				t.Errorf("the replayed poll delivered %+v found=%v, want bump", d, f)
			}
			s.DurableCompleteUpdate(context.Background(), nil, d.RequestID, `"ok"`, "")
			checkReplayClean(t, s, h)
		})
	}
}

// A host with no update store (cleatctl replay sets none) replays an F history. Check I's history is replayed on such a host too: row 8 `I`, MEASURED 2026-12-03, is that it does NOT
// replay: checkIAt declines with no store, and the call ends in a replay divergence at step 2. The `I` subtest pins that measurement; it is a limit, not a goal.
func TestAnInterruptedWaitForEventIsReplayedOnAHostWithNoUpdateStore(t *testing.T) {
	h, outA := writeFHistory(t)
	t.Run("F", func(t *testing.T) {
		s, outB, del, found := replayP(t, h, nil, true)
		if outB != outA || !found || del.Name != "bump" {
			t.Errorf("D,K %q (want %q), delivered %+v found=%v", outB, outA, del, found)
		}
		checkReplayClean(t, s, h[:3])
	})
	t.Run("I", func(t *testing.T) {
		clock := intT
		sa := checkISession(t, &clock, &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}, nil)
		callErr, _, _ := checkICall(sa, 60_000, 0, 0)
		if callErr != callErrorUpdatePending {
			t.Fatalf("PRECONDITION FAILED: check I did not interrupt (%d)", callErr)
		}
		del, found := intPoll(t, sa)
		if !found {
			t.Fatal("PRECONDITION FAILED: nothing delivered")
		}
		sa.DurableCompleteUpdate(context.Background(), nil, del.RequestID, `"ok"`, "")
		h := append([]EventRecord(nil), sa.history...)
		s := checkISession(t, &clock, &fakeUpdateStore{}, h)
		s.engine.updateStore = nil
		callErr, errCode, out := checkICall(s, 60_000, 0, 0)
		t.Logf("MEASURED 2026-12-03: check I history on a host with no update store: callErr=%d errCode=%d out=%q rows=%s", callErr, errCode, out, checkIRows(s))
		if callErr == callErrorUpdatePending || errCode == 0 || !strings.Contains(out, "replay divergence at step 2: expected plugin_call, got update_received") {
			t.Errorf("check I on a host with no update store no longer diverges at step 2 (callErr %d, errCode %d, out %q): update ABI.md, which says it does", callErr, errCode, out)
		}
	})
}
