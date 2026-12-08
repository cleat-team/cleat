package engine

// cleat#4691. A cancel poll made after a resume must see the cancel, and the answer it gave must be the answer every later replay gives.
//
// The guest in these tests is a script over a scripted execSession, the way a_set_scope_call_in_each_state_test.go is: the same calls in the same order in
// every segment, with the engine's own session holding the history between them. The store is a mock whose cancelled flag the test switches and whose
// calls it counts.
//
// Every "mutant" named below is a change to the code under test that the test is meant to turn red, run one at a time from a warm cache; the PR body quotes
// each failing line. A comment saying a mutant goes red for a reason is a PREDICTION until the PR body quotes the run.

import (
	"context"
	"testing"
)

// flagStore is a signal store with a cancelled flag the test can switch, and a count of the polls it was asked.
type flagStore struct {
	cancelled bool
	reason    string
	polls     int
	err       error
}

func (f *flagStore) DeliverSignal(context.Context, string, string, string) error { return nil }
func (f *flagStore) PollSignal(context.Context, string, string) (SignalDelivery, bool, error) {
	return SignalDelivery{}, false, nil
}
func (f *flagStore) ConsumeSignal(context.Context, string, int64) error { return nil }
func (f *flagStore) PollCancellation(context.Context, string) (bool, string, error) {
	f.polls++
	return f.cancelled, f.reason, f.err
}

func cancelTestSession(t *testing.T, store SignalStore, history []EventRecord, stepCount int, replay bool) *execSession {
	t.Helper()
	opts := []EngineOption{WithWorkflowID("cancel-poll-replay")}
	if store != nil {
		opts = append(opts, WithSignalStore(store))
	}
	e := NewEngine(nil, nil, opts...)
	e.Metrics = newReplayMetrics(t)
	return &execSession{
		engine: e, workflowID: "cancel-poll-replay", nowMs: 1_700_000_000_000,
		deferrals: map[string]string{}, queryState: map[string]string{}, isReplay: replay, history: history, stepCount: stepCount,
	}
}

const cancelReasonPtr, cancelReasonMax = 512, 64

func cancelCtx() context.Context {
	return contextWithRawMemBuf(context.Background(), make([]byte, 64*1024))
}

// pollOnce is one guest poll, returning the packed answer.
func pollOnce(s *execSession, ctx context.Context) int64 {
	return s.PollCancellation(ctx, nil, cancelReasonPtr, cancelReasonMax)
}

// branchingGuest is the guest of the determinism tests: poll once, then take the cancel branch (a recorded call X that no refusal can touch: the update
// handler registration, which records whatever the cancel flag says) or the other (a durable call Y). Both segments run this same script.
//
// X is not a DurableCall because freshCall refuses a call made while the workflow is cancelled and records nothing for it (READ: durablecalls.go freshCall,
// callRecordsNothingCancelled), which would leave segment 1's history without the record the test is about and let segment 2 agree with it by accident.
func branchingGuest(ctx context.Context, s *execSession) (answer int64, branch string) {
	answer = pollOnce(s, ctx)
	if answer&1 == 1 {
		s.RegisterUpdateHandler(ctx, nil, "x")
		return answer, "cancel"
	}
	s.DurableCall(ctx, nil, "svc", "y", "{}", 1024, 256)
	return answer, "else"
}

func historyTypes(h []EventRecord) []EventType {
	out := make([]EventType, len(h))
	for i := range h {
		out[i] = h[i].EventType
	}
	return out
}

// 5b.1. At the frontier the poll reads the store, records ONE cancellation_observed and leaves replay; mid-history it answers 0 and consumes nothing.
// KNOWN-POSITIVE: on unchanged develop the frontier case answers 0 (the poll answered 0 for as long as isReplay held).
func TestACancelPollAtTheFrontierSeesTheCancelAndMidHistoryDoesNot(t *testing.T) {
	t.Run("at the frontier", func(t *testing.T) {
		store := &flagStore{cancelled: true, reason: "stop"}
		s := cancelTestSession(t, store, cancelPollTwoRecords(), 2, true)
		ctx := cancelCtx()
		if got := pollOnce(s, ctx); got != cancelledStop {
			t.Fatalf("the poll at the end of history answered %#x, want %#x (cancelled, a 4-byte reason)", got, cancelledStop)
		}
		if s.isReplay {
			t.Errorf("the poll at the end of history did not leave replay")
		}
		if len(s.history) != 3 {
			t.Fatalf("want exactly one event recorded after the two replayed, history has %d: %v", len(s.history), historyTypes(s.history))
		}
		if ev := s.history[2]; ev.EventType != EventTypeCancellationObserved || ev.Response != "stop" || ev.CancelPollOrdinal != 0 || ev.Step != 2 {
			t.Errorf("recorded %+v, want a cancellation_observed at step 2 with reason \"stop\" and ordinal 0", ev)
		}
	})
	t.Run("mid-history", func(t *testing.T) {
		store := &flagStore{cancelled: true, reason: "stop"}
		s := cancelTestSession(t, store, cancelPollTwoRecords(), 0, true)
		if got := pollOnce(s, cancelCtx()); got != 0 {
			t.Fatalf("a poll mid-history answered %#x, want 0", got)
		}
		if !s.isReplay || s.stepCount != 0 || len(s.history) != 2 || store.polls != 0 {
			t.Errorf("a poll mid-history changed state: isReplay %v, stepCount %d, %d events, %d store polls; want true, 0, 2, 0",
				s.isReplay, s.stepCount, len(s.history), store.polls)
		}
	})
}

// 5b.2. The determinism test. Segment 1 is fresh and the poll answers true; segment 2 replays that history with the store STILL saying cancelled, and must
// take the same branch with nothing diverging. This is the test the frontier-only fix fails and this design passes.
//
// Mutants, one at a time (PREDICTIONS until the PR body quotes each run):
//
//	(i)   Fresh does not Record. Segment 1's history is [update_handler]: the precondition below goes red, and segment 2 meets update_handler at the poll,
//	      answers 0, calls Y at step 0 against update_handler, and diverges.
//	(ii)  The record is written and never consumed (PollCancellation answers 0 for every cancellation_observed). Segment 2's poll answers 0 and Y meets
//	      the cancellation_observed: a divergence.
//	(iii) The frontier-only fix: the old body with `s.isReplay && s.stepCount < len(s.history)` in place of `s.isReplay`, and no step. History is
//	      [update_handler] as in (i); in segment 2 the poll is mid-history and answers 0, and Y diverges.
func TestACancelPollAfterAResumeAnswersAsItDidBeforeIt(t *testing.T) {
	store := &flagStore{cancelled: true, reason: "stop"}

	// Segment 1: fresh.
	s1 := cancelTestSession(t, store, nil, 0, false)
	ans1, branch1 := branchingGuest(cancelCtx(), s1)
	if branch1 != "cancel" || ans1 != cancelledStop {
		t.Fatalf("segment 1 took the %q branch with answer %#x, want the cancel branch with %#x", branch1, ans1, cancelledStop)
	}
	// The precondition that makes the mutants comparable. Errorf, not Fatalf: segment 2 is built from whatever segment 1 recorded, so a mutant that
	// drops the record shows BOTH reds.
	if got := s1.history; len(got) != 2 || got[0].EventType != EventTypeCancellationObserved || got[0].Response != "stop" || got[0].CancelPollOrdinal != 0 ||
		got[1].EventType != EventTypeUpdateHandler || got[1].UpdateHandlerName != "x" {
		t.Errorf("segment 1's history is %v, want [cancellation_observed (ordinal 0, reason \"stop\"), update_handler \"x\"]", historyTypes(got))
	}

	// Segment 2: a new session replays what segment 1 recorded, with the store still cancelled.
	s2 := cancelTestSession(t, store, append([]EventRecord(nil), s1.history...), 0, true)
	ans2, branch2 := branchingGuest(cancelCtx(), s2)
	if branch2 != "cancel" || ans2 != cancelledStop {
		t.Errorf("segment 2 took the %q branch with answer %#x, want the cancel branch with %#x: the replay answered differently from the run it replays", branch2, ans2, cancelledStop)
	}
	if n := replayFailureCount(t, s2.engine.Metrics); n != 0 {
		t.Errorf("segment 2 reported %d replay divergence(s), want 0", n)
	}
	if s2.stepCount != len(s1.history) {
		t.Errorf("segment 2 consumed %d of %d records", s2.stepCount, len(s1.history))
	}
}

// 5b.3. Two polls at ONE step position, the first false and the second true. A replay must answer the first 0 WITHOUT consuming the record, and hand the
// record to the second. Mutant: drop the ordinal pre-check in PollCancellation, and the first poll answers true (predicted red: "the first poll answered").
// The history is then also run through a compaction round trip, which proves CancelPollOrdinal survives it (the field `cpo`).
func TestTwoCancelPollsAtOneStepPositionReplayAsTheyAnswered(t *testing.T) {
	store := &flagStore{cancelled: false, reason: "stop"}
	s1 := cancelTestSession(t, store, nil, 0, false)
	ctx := cancelCtx()
	if got := pollOnce(s1, ctx); got != 0 {
		t.Fatalf("the first fresh poll answered %#x with the flag not set, want 0", got)
	}
	store.cancelled = true
	if got := pollOnce(s1, ctx); got != cancelledStop {
		t.Fatalf("the second fresh poll answered %#x, want %#x", got, cancelledStop)
	}
	if len(s1.history) != 1 || s1.history[0].CancelPollOrdinal != 1 || s1.history[0].EventType != EventTypeCancellationObserved {
		t.Fatalf("history is %+v, want one cancellation_observed with ordinal 1 (the second poll at step 0)", s1.history)
	}

	replayOf := func(t *testing.T, history []EventRecord) {
		t.Helper()
		// The store says NOT cancelled during the replay: the answers must come from the record and the counter, not from the store.
		s2 := cancelTestSession(t, &flagStore{}, history, 0, true)
		ctx := cancelCtx()
		if got := pollOnce(s2, ctx); got != 0 {
			t.Fatalf("the first poll answered %#x on replay, want 0: it answered false on the original run", got)
		}
		if s2.stepCount != 0 || !s2.isReplay {
			t.Fatalf("the first poll consumed the record or left replay: stepCount %d, isReplay %v", s2.stepCount, s2.isReplay)
		}
		if got := pollOnce(s2, ctx); got != cancelledStop {
			t.Fatalf("the second poll answered %#x on replay, want %#x", got, cancelledStop)
		}
		if s2.stepCount != 1 {
			t.Fatalf("the second poll did not consume the record: stepCount %d", s2.stepCount)
		}
	}
	t.Run("as recorded", func(t *testing.T) { replayOf(t, append([]EventRecord(nil), s1.history...)) })
	t.Run("through a compaction", func(t *testing.T) {
		cs, err := extractCompactionState(s1.history)
		if err != nil {
			t.Fatalf("extractCompactionState: %v", err)
		}
		replayOf(t, buildFullHistoryFromCompaction(nil, cs))
	})
}

// 5b.4. After the first true, later polls record nothing and do not ask the store; a replay rebuilds the flag by consuming the one record.
// Mutant: clear cancelObserved after each answer, so every poll records (predicted red: the history length, 51 against 1).
func TestACancelPollAfterTheFirstTrueRecordsNothingMore(t *testing.T) {
	store := &flagStore{cancelled: true, reason: "stop"}
	s1 := cancelTestSession(t, store, nil, 0, false)
	ctx := cancelCtx()
	for i := 0; i < 51; i++ {
		if got := pollOnce(s1, ctx); got != cancelledStop {
			t.Fatalf("poll %d answered %#x, want %#x", i, got, cancelledStop)
		}
	}
	if len(s1.history) != 1 || store.polls != 1 {
		t.Fatalf("51 polls left %d event(s) and %d store poll(s), want 1 and 1", len(s1.history), store.polls)
	}

	store2 := &flagStore{cancelled: false}
	s2 := cancelTestSession(t, store2, append([]EventRecord(nil), s1.history...), 0, true)
	for i := 0; i < 51; i++ {
		if got := pollOnce(s2, ctx); got != cancelledStop {
			t.Fatalf("replayed poll %d answered %#x, want %#x", i, got, cancelledStop)
		}
	}
	if s2.stepCount != 1 || store2.polls != 0 {
		t.Errorf("the replay left stepCount %d and %d store poll(s), want 1 and 0 (the answers come from the record)", s2.stepCount, store2.polls)
	}
	// Replay stays in replay at the end of history here: the record was the last, and the later polls answered from state, which has no frontier to leave.
	if !s2.isReplay {
		t.Errorf("a poll answered from state left replay")
	}
}

// 5b.6. After a suspension the poll answers the live flag and records nothing, and nothing after it records either: that is what makes an unrecorded TRUE
// answer safe. Pins the decision (AfterSuspend reads live, unrecorded).
// Mutants: (a) AfterSuspend records: the history-length assertion goes red; (b) AfterSuspend is the default callSuspendSentinel: the answer goes red.
func TestACancelPollAfterASuspensionAnswersLiveAndRecordsNothing(t *testing.T) {
	suspended := func(s *execSession) { s.suspendErr = &SuspendError{Reason: "waiting for a child"} }
	t.Run("fresh", func(t *testing.T) {
		store := &flagStore{cancelled: true, reason: "stop"}
		s := cancelTestSession(t, store, nil, 0, false)
		suspended(s)
		ctx := cancelCtx()
		if got := pollOnce(s, ctx); got != cancelledStop {
			t.Fatalf("answered %#x, want %#x (the live flag)", got, cancelledStop)
		}
		if len(s.history) != 0 || s.cancelObserved {
			t.Errorf("recorded %d event(s) and set cancelObserved=%v after a suspension; want neither: nothing was recorded for a replay to rebuild it from", len(s.history), s.cancelObserved)
		}
		// The premise: a neverRefuse call after a suspension does not record either.
		if got := s.RegisterUpdateHandler(ctx, nil, "z"); got != 1 || len(s.history) != 0 {
			t.Errorf("RegisterUpdateHandler after a suspension answered %d and left %d event(s), want 1 and 0", got, len(s.history))
		}
	})
	t.Run("at the replay frontier", func(t *testing.T) {
		store := &flagStore{cancelled: true, reason: "stop"}
		s := cancelTestSession(t, store, cancelPollTwoRecords(), 2, true)
		suspended(s)
		if got := pollOnce(s, cancelCtx()); got != cancelledStop {
			t.Fatalf("answered %#x, want %#x", got, cancelledStop)
		}
		if len(s.history) != 2 || s.isReplay {
			t.Errorf("%d event(s), isReplay %v; want 2 events (nothing recorded) and replay left", len(s.history), s.isReplay)
		}
	})
}
