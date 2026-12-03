package engine

// PROTOTYPE of design H (cleat#4539 step 2 spike). NOT MERGED. See docs/design/wait-for-event-update-delivery-spike.md on the spike's pull request.
//
// Two checks, both only for a resumable call and only when no update is open in this execution:
//
//	I (inside a slice): the claim answered found:false, and the await row that follows is the LAST row, unanswered and unexpired. The loop returns
//	  callErrorUpdatePending WITHOUT consuming the await row; the SDK's poll then lands on that wait row and pollOverWait delivers it, marked.
//	F (at the frontier): the claim is fresh and an update is pending. The loop returns before recording an await; the SDK's poll is a plain fresh poll.
//
// On replay the decision is read from the history, never from the store: F is "the claim is followed by an update_received", I is "the claim is followed by
// an await_signals which is followed by an update_received marked UpdateInterruptsWait".

import (
	"context"
	"strconv"

	"github.com/tetratelabs/wazero/api"
)

// waitInterruptDecision is what check I decided, handed to pollOverWait so the delivery does not re-decide on a clock, a stop flag or a store that moved
// between the two.
type waitInterruptDecision struct {
	step    int
	pending []UpdateRequestInfo
}

// interruptForUpdate reports whether the loop must return callErrorUpdatePending now, and the packed result when it must.
func (s *execSession) interruptForUpdate(ctx context.Context, m api.Module, deadline int64, attempt int, outPtr, outMaxLen uint32) (int64, bool) {
	if len(s.openUpdates) != 0 || s.engine.updateStore == nil || s.suspendErr != nil {
		return 0, false
	}
	pack := func() (int64, bool) {
		// "D,K": the absolute durable deadline and the attempt to resume at, as decimal text the generated guest adapter parses without a JSON decoder.
		written, _ := s.writeResult(ctx, m, outPtr, strconv.FormatInt(deadline, 10)+","+strconv.Itoa(attempt+1), outMaxLen)
		return packDurableCallResult(int(written), callErrorUpdatePending, 0), true
	}
	nxt := s.nextVisible(s.stepCount)
	if nxt < len(s.history) {
		// REPLAY: decided from the history, the store is not read.
		rec := &s.history[nxt]
		if rec.EventType == EventTypeUpdateReceived { // F
			return pack()
		}
		if rec.EventType == EventTypeAwaitSignals { // I
			if nn := s.nextVisible(nxt + 1); nn < len(s.history) {
				if n := &s.history[nn]; n.EventType == EventTypeUpdateReceived && n.UpdateInterruptsWait {
					return pack()
				}
			} else if unansweredWaitRow(rec, s.engine.realNowMs()) { // I, fresh: the await row is the last row, unanswered and unexpired
				stopped := s.stopBeforeNewWork()
				if stopped {
					return 0, false
				}
				pending, ok := s.pendingUpdatesForInterrupt(ctx)
				if !ok {
					return 0, false
				}
				s.waitInterrupt = &waitInterruptDecision{step: s.stepCount, pending: pending}
				return pack()
			}
		}
		return 0, false
	}
	// FRONTIER (F): the claim just recorded is the last row. A fresh refusal applies (a defer segment, a stopping worker).
	stopped := s.stopBeforeNewWork()
	if stopped {
		return 0, false
	}
	pending, ok := s.pendingUpdatesForInterrupt(ctx)
	if !ok {
		return 0, false
	}
	_ = pending
	return pack()
}

// pendingUpdatesForInterrupt reads the store for the pending requests this execution has not already completed.
func (s *execSession) pendingUpdatesForInterrupt(ctx context.Context) ([]UpdateRequestInfo, bool) {
	pending, err := s.engine.updateStore.GetPendingUpdateRequests(ctx, s.engine.workflowID)
	if err != nil {
		s.engine.log().ErrorContext(ctx, "wait_for_event: reading pending update requests", "workflow_id", s.engine.workflowID, "error", err)
		return nil, false
	}
	pending = s.withoutCompletedHere(pending)
	return pending, len(pending) > 0
}
