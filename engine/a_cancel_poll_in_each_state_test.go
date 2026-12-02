package engine

// What the cancel poll (PollCancellation) does today, taken from the code BEFORE it moves onto the step dispatcher (cleat#4691). It is the table the
// move is held to, in the shape of a_set_scope_call_in_each_state_test.go: the same stop states, crossed with the three places a call can arrive.
//
// Written and run on unchanged develop (2607d8ea) first. Every row below states what READ of signaller.go's PollCancellation predicts for the OLD code
// and what the run printed; the change then flips only the rows it means to flip, and each is renamed "(was: ...)" in the same commit.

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
// OLD code, READ (signaller.go PollCancellation): replay answers 0 and does nothing else, whatever the history holds or the state is; a fresh poll
// reads the store live in EVERY state, a suspension included, and records nothing; no store is 0.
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
			for _, cancelled := range []bool{true, false} {
				store := map[bool]string{true: "a store saying cancelled", false: "no store"}[cancelled]
				t.Run(a.name+", "+st.name+", "+store, func(t *testing.T) {
					hist := append([]EventRecord(nil), a.history...)
					s := cancelPollSession(st, hist, a.stepCount, a.replay, cancelled)
					want := cancelPollObserved{isReplay: a.replay, events: len(hist), stepCount: a.stepCount}
					if !a.replay && cancelled {
						want.result, want.reason = cancelledStop, "stop"
					}
					if got := observeCancelPoll(t, s); got != want {
						t.Fatalf("got %+v, want %+v", got, want)
					}
				})
			}
		}
	}
}
