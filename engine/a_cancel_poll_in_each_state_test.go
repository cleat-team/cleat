package engine

// What the cancel poll (PollCancellation) does today, taken from the code BEFORE it moves onto the step dispatcher (cleat#4691). It is the table the
// move is held to, in the shape of a_set_scope_call_in_each_state_test.go: the same stop states, crossed with the three places a call can arrive.
//
// Written and run on unchanged develop (2607d8ea) first, where all 42 rows were green. The change then flips only the rows it means to flip, and each is renamed
// "(was: ...)" in the same commit; the table above the test says which.

import (
	"context"
	"testing"
	"time"
)

// cancelPollStopStates is the scope test's six stop states, plus one it has no use for: the poll answers after a suspension, and a table that omitted
// the state would not pin what the move does there.
func cancelPollStopStates() []scopeStopState {
	return append(scopeStopStates(), scopeStopState{
		name: "after a suspension",
		mut:  func(s *execSession) { s.suspendErr = &SuspendError{Reason: "waiting for a child"} },
	})
}

// cancelPollSession builds a session in the given state. cancelled: the store says the workflow is cancelled with the reason "stop"; false is no
// store at all, the other path on which the poll answers 0.
func cancelPollSession(st scopeStopState, history []EventRecord, stepCount int, replay, cancelled bool) *execSession {
	opts := []EngineOption{WithWorkflowID("cancel-poll-states")}
	if cancelled {
		opts = append(opts, WithSignalStore(&cancelledSignalStore{reason: "stop"}))
	}
	if st.opts != nil {
		opts = append(opts, st.opts()...)
	}
	s := &execSession{
		engine: NewEngine(nil, nil, opts...), workflowID: "cancel-poll-states", nowMs: time.Now().UnixMilli(),
		deferrals: map[string]string{}, queryState: map[string]string{}, isReplay: replay, history: history, stepCount: stepCount,
	}
	if st.mut != nil {
		st.mut(s)
	}
	return s
}

func cancelPollTwoRecords() []EventRecord {
	return []EventRecord{
		{Step: 0, EventType: EventTypeCreatePromise, PromiseID: "p", PromiseName: "n"},
		{Step: 1, EventType: EventTypeCreatePromise, PromiseID: "q", PromiseName: "m"},
	}
}

// cancelPollObserved is everything one poll leaves behind that a move could change.
type cancelPollObserved struct {
	result    int64
	reason    string
	isReplay  bool
	events    int
	stepCount int
}

func observeCancelPoll(t *testing.T, s *execSession) cancelPollObserved {
	t.Helper()
	const reasonPtr, reasonMax = 512, 64
	buf := make([]byte, 64*1024)
	got := s.PollCancellation(contextWithRawMemBuf(context.Background(), buf), nil, reasonPtr, reasonMax)
	n := int(uint64(got) >> 32)
	if n > reasonMax {
		t.Fatalf("the poll reported %d reason bytes in a %d-byte buffer", n, reasonMax)
	}
	if len(s.stepViolations) != 0 {
		t.Fatalf("a spec reported itself in violation: %v", s.stepViolations)
	}
	return cancelPollObserved{result: got, reason: string(buf[reasonPtr : reasonPtr+n]), isReplay: s.isReplay, events: len(s.history), stepCount: s.stepCount}
}

const cancelledStop = int64(4<<32 | 1)

// TestCancelPollBehavesAsMeasuredInEachState: the poll in every stop state, on each of the three arrivals, with a store that says cancelled and with no store.
//
// This table was written on the OLD code (develop 2607d8ea, 42 rows, all green), where a replay answered 0 whatever the history held, a fresh poll read the store live
// in every state, a suspension included, and recorded nothing. The change flips these rows, and each says what it was in its name:
//
//	fresh, a store saying cancelled, every state but a suspension    records one cancellation_observed (the answer is the same)
//	at the replay frontier, a store saying cancelled                 answers cancelled and leaves replay, recording one event, or none after a suspension
//	at the replay frontier, no store                                 still answers 0, and now leaves replay
//
// Every other row is byte-identical: replayed mid-history (0, in replay, nothing consumed), fresh with no store, and fresh after a suspension (live, unrecorded).
func TestCancelPollBehavesAsMeasuredInEachState(t *testing.T) {
	arrivals := []struct {
		name      string
		replay    bool
		history   []EventRecord
		stepCount int
	}{
		{"fresh", false, nil, 0},
		{"replayed mid-history", true, cancelPollTwoRecords(), 0},
		{"at the replay frontier", true, cancelPollTwoRecords(), 2},
	}
	for _, a := range arrivals {
		for _, st := range cancelPollStopStates() {
			suspended := st.name == "after a suspension"
			for _, cancelled := range []bool{true, false} {
				store := map[bool]string{true: "a store saying cancelled", false: "no store"}[cancelled]
				// What the OLD code did, kept in the name of every row that changed.
				was := ""
				want := cancelPollObserved{isReplay: a.replay, events: len(a.history), stepCount: a.stepCount}
				switch {
				case a.name == "fresh" && cancelled:
					want.result, want.reason = cancelledStop, "stop"
					if !suspended {
						want.events, want.stepCount = 1, 1
						was = " (was: answered the same and recorded nothing)"
					}
				case a.name == "at the replay frontier" && cancelled:
					want.result, want.reason, want.isReplay = cancelledStop, "stop", false
					if !suspended {
						want.events, want.stepCount = 3, 3
					}
					was = " (was: answered 0 and stayed in replay)"
				case a.name == "at the replay frontier":
					want.isReplay = false
					was = " (was: stayed in replay)"
				}
				t.Run(a.name+", "+st.name+", "+store+was, func(t *testing.T) {
					hist := append([]EventRecord(nil), a.history...)
					s := cancelPollSession(st, hist, a.stepCount, a.replay, cancelled)
					if got := observeCancelPoll(t, s); got != want {
						t.Fatalf("got %+v, want %+v", got, want)
					}
					if n := len(s.history); n > len(a.history) && s.history[n-1].EventType != EventTypeCancellationObserved {
						t.Fatalf("the event recorded is %q, want cancellation_observed", s.history[n-1].EventType)
					}
				})
			}
		}
	}
}
