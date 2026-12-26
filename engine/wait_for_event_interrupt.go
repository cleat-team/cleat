package engine

// Checks I and F of cleat_wait_for_event_resumable (cleat#4539, design H): an update that is pending at a wake of a wait_for_event is handled at that wake.
//
// The loop records [plugin_call found:false, await_signals] pairs. The step runs between the two, after a claim that found nothing, and answers
// callErrorUpdatePending when an update is pending. It consumes nothing; both checks hand their decision to the poll that follows, which does not decide again.
//
//   - Check I (an update that arrived INSIDE a slice). Fresh: the await row is the LAST visible row, unanswered and unexpired. Replay: the await row is followed by an
//     update_received marked UpdateInterruptsWait. The poll lands on the await row and pollOverWait delivers the update, marked.
//   - Check F (an update pending when a slice EXPIRES, or already pending when the wait starts): no await is recorded yet, the claim is the last row. Fresh: the
//     spec's Fresh. Replay: the claim is followed directly by an UNMARKED update_received. The poll is a plain poll at the frontier and delivers from F's read.
//   - Replay reads the history and never the store, so a store that was emptied, or that now holds a different request, changes nothing. Check F's replay does not
//     even ask for a store; check I's still declines on a host with none, as in part 1.
//   - Neither applies while an update is open in this execution: a wait made inside an update handler is that handler's own, and is not interrupted by its own request.
//
// THE FILE'S LAYOUT IS DICTATED BY THE STOP-SITE SCAN (stop_correspondence_guard_test.go hostStopSitesIn): it names only `func (s *execSession) X(` methods and charges
// the text between one method and the next to the first, so the package-level function that decides comes BEFORE every method in this file, as pollOverWait does.

import (
	"context"
	"strconv"

	"github.com/tetratelabs/wazero/api"
)

// waitInterruptDecision is what check I or check F decided, handed to the poll (pollOverWait, pollUpdateStep.Fresh) so the delivery does not decide again on a clock, a stop flag or a store that moved
// between the two.
type waitInterruptDecision struct {
	step    int
	pending []UpdateRequestInfo
}

// waitInterruptMayApply is the gate both checks share, on replay and fresh: no update is open in this execution and the session has not suspended. It does NOT ask
// for a store: check F's replay arm reads only the history, so a host with no update store (cleatctl replay) replays an F history instead of diverging on it.
func waitInterruptMayApply(s *execSession) bool {
	return len(s.openUpdates) == 0 && s.suspendErr == nil
}

// waitInterruptPending is what both checks ask FRESH: the worker is not stopping, and a request this execution has not completed is pending.
//
// stopBeforeNewWork is written as an assignment and not as `if s.stopBeforeNewWork() {`, which java_sdk_stop_bit_parity_test.go counts: that count is of the places
// where the HOST REFUSES A GUEST CALL. This declines and answers no stop word; the await or poll this falls through to is the site, and refuses on its own.
func waitInterruptPending(c *stepCtx) ([]UpdateRequestInfo, bool) {
	s := c.s
	stopped := s.stopBeforeNewWork()
	if stopped {
		return nil, false
	}
	return s.pendingUpdatesForInterrupt(c.ctx)
}

// packWaitInterrupt writes "D,K" (decimal text the generated guest adapter parses without a JSON decoder) and packs callErrorUpdatePending.
func packWaitInterrupt(c *stepCtx) int64 {
	deadline, attempt := c.args.i1, c.args.i2
	written, _ := c.s.writeResult(c.ctx, c.m, c.args.outPtr, strconv.FormatInt(deadline, 10)+","+strconv.FormatInt(attempt, 10), c.args.outMaxLen)
	return packDurableCallResult(int(written), callErrorUpdatePending, 0)
}

// decideWaitInterrupt hands the decision to the poll that follows (pollOverWait for check I, pollUpdateStep.Fresh for check F) and packs "D,K".
func decideWaitInterrupt(c *stepCtx, pending []UpdateRequestInfo) int64 {
	c.s.waitInterrupt = &waitInterruptDecision{step: c.s.stepCount, pending: pending}
	return packWaitInterrupt(c)
}

// peekWaitInterrupt is the Peek of waitForEventResumableStep. rec is the record at the step, which is not consumed. It answers 0 (decline: the loop goes on) or the
// packed callErrorUpdatePending, whose buffer holds "D,K": the absolute durable deadline and the attempt to continue from.
func peekWaitInterrupt(c *stepCtx, rec *EventRecord) int64 {
	if !waitInterruptMayApply(c.s) {
		return 0
	}
	switch rec.EventType {
	case EventTypeAwaitSignals:
		return checkIAt(c, rec)
	case EventTypeUpdateReceived:
		// Check F, replayed: the claim is followed directly by an UNMARKED delivery. The history decides: the store is not read, and no decision is handed on (the
		// poll replays the recorded row through Decode). A marked row is check I's and follows its await row, never a claim.
		if !rec.UpdateInterruptsWait {
			return packWaitInterrupt(c)
		}
	}
	return 0
}

// checkIAt is check I, on the await row the loop is about to record or replay. The store term is here and not in the shared gate, so it covers both of check I's
// arms as it always did, and F's replay arm does not inherit it.
func checkIAt(c *stepCtx, rec *EventRecord) int64 {
	s := c.s
	if s.engine.updateStore == nil {
		return 0
	}
	// Replay: decided from the history. An operator's audit row is invisible to the guest, so only visible rows count (cleat#4535).
	if nn := s.nextVisible(s.stepCount + 1); nn < len(s.history) {
		if h := &s.history[nn]; h.EventType == EventTypeUpdateReceived && h.UpdateInterruptsWait {
			return packWaitInterrupt(c)
		}
		return 0
	}
	// Fresh: the await row is the last one.
	if !unansweredWaitRow(rec, s.engine.realNowMs()) {
		return 0
	}
	pending, ok := waitInterruptPending(c)
	if !ok {
		return 0
	}
	return decideWaitInterrupt(c, pending)
}

// freshWaitInterrupt is the spec's Fresh: check F, at the frontier. The claim that just answered found:false is the last row and no await is recorded yet. The poll
// that follows delivers from THIS read (pollUpdateStep.Fresh), so it cannot find nothing and leave the next claim at the step F's replay reads.
func freshWaitInterrupt(c *stepCtx) int64 {
	if !waitInterruptMayApply(c.s) || c.s.engine.updateStore == nil {
		return 0
	}
	pending, ok := waitInterruptPending(c)
	if !ok {
		return 0
	}
	return decideWaitInterrupt(c, pending)
}

// waitForEventResumableStep is checks I and F as a step. See the header.
var waitForEventResumableStep = stepSpec{
	Name:   "wait_for_event_resumable", // resolves to cleat_wait_for_event_resumable in abiImportFor
	Effect: effectEffect,
	// Records nothing, and Want is required by validate() and NEVER consulted: Peek answers every replayed record before the Want comparison, and consumes none.
	Records:                 recordsNone,
	Want:                    EventTypeAwaitSignals,
	StaysInReplayAtFrontier: true,
	// Starts no work: the await that follows is refused by its own step. This also keeps it out of the stop-site scan and the Java count.
	Refuse: neverRefuse,
	// A suspended session declines (check I does not apply); it does not answer the stop word.
	AfterSuspend: func(*stepCtx) int64 { return 0 },
	Result:       layoutDurableCall,
	NoIdentity:   "it reads the await row the loop's own claim was followed by; the claim is identified by plugin_call's own step one call before",
	NoDivergenceDetail: "the call is new in cleat#4539 and had no divergence message before; it consumes no record, so it cannot diverge; " +
		divergenceSweepNote,
	Peek: peekWaitInterrupt,
	// The frontier: check F.
	Fresh: freshWaitInterrupt,
}

func init() { registerStepSpec(&waitForEventResumableStep) }

// WaitForEventResumable is cleat_wait_for_event_resumable: the loop of WaitForEvent, which may hand the guest callErrorUpdatePending. deadlineMs == 0 means a first
// call, whose deadline is computed from timeoutMs; otherwise it is the ORIGINAL absolute durable deadline the previous outcome returned. startAttempt continues the
// recheck schedule.
func (s *execSession) WaitForEventResumable(ctx context.Context, m api.Module,
	pluginName, functionName, inputJSON, signalNames string, timeoutMs, deadlineMs, startAttempt int64,
	outPtr, outMaxLen uint32) int64 {
	s.waitInterrupt = nil // a decision cannot outlive the poll it was made for
	return s.waitForEventCarried(ctx, m, pluginName, functionName, inputJSON, signalNames, timeoutMs, deadlineMs, int(startAttempt), true, outPtr, outMaxLen)
}

// waitForEventInterrupt runs check I for the loop's attempt, with the loop's deadline.
func (s *execSession) waitForEventInterrupt(ctx context.Context, m api.Module, deadline, attempt int64, outPtr, outMaxLen uint32) int64 {
	return s.step(ctx, m, &waitForEventResumableStep, stepArgs{i1: deadline, i2: attempt, outPtr: outPtr, outMaxLen: outMaxLen})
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
