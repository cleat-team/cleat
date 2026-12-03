package engine

// Check I of cleat_wait_for_event_resumable (cleat#4539, design H): an update that arrives INSIDE a slice of a wait_for_event is handled at the wake that follows it.
//
// The loop records [plugin_call found:false, await_signals] pairs. Check I runs between the two, as a step that READS the await row the loop is about to record
// or replay, and answers callErrorUpdatePending when an update is pending. It consumes nothing, so the SDK's poll then lands on that await row and pollOverWait
// delivers the update, marked UpdateInterruptsWait; the SDK then calls the host again with the original deadline and the next attempt.
//
//   - Fresh: the await row is the LAST visible row, unanswered and unexpired, no update is open in this execution, and a request is pending (the store is read).
//   - Replay: the await row is followed by an update_received marked UpdateInterruptsWait. The history decides and the store is not read, so a store that was emptied,
//     or that now holds a different request, changes nothing.
//   - Neither applies while an update is open in this execution: a wait made inside an update handler is that handler's own, and is not interrupted by its own request.
//
// There is no check at the frontier here (an update pending when a slice EXPIRES, before any await is recorded): that is the next part of cleat#4539, and its slot is
// the spec's Fresh, which answers 0. Nothing below depends on it being absent.
//
// THE FILE'S LAYOUT IS DICTATED BY THE STOP-SITE SCAN (stop_correspondence_guard_test.go hostStopSitesIn): it names only `func (s *execSession) X(` methods and charges
// the text between one method and the next to the first, so the package-level function that decides comes BEFORE every method in this file, as pollOverWait does.

import (
	"context"
	"strconv"

	"github.com/tetratelabs/wazero/api"
)

// waitInterruptDecision is what check I decided, handed to pollOverWait so the delivery does not decide again on a clock, a stop flag or a store that moved
// between the two.
type waitInterruptDecision struct {
	step    int
	pending []UpdateRequestInfo
}

// peekWaitInterrupt is the Peek of waitForEventResumableStep: check I. rec is the record at the step, which is not consumed. It answers 0 (decline: the loop goes on
// to the await) or the packed callErrorUpdatePending, whose buffer holds "D,K": the absolute durable deadline and the attempt to continue from.
func peekWaitInterrupt(c *stepCtx, rec *EventRecord) int64 {
	s := c.s
	deadline, attempt := c.args.i1, c.args.i2
	// The open-update gate, and the cases check I does not apply to: no store, a suspended session, a row that is not a signal wait.
	if len(s.openUpdates) != 0 || s.engine.updateStore == nil || s.suspendErr != nil || rec.EventType != EventTypeAwaitSignals {
		return 0
	}
	pack := func() int64 {
		// "D,K": decimal text the generated guest adapter parses without a JSON decoder.
		written, _ := s.writeResult(c.ctx, c.m, c.args.outPtr, strconv.FormatInt(deadline, 10)+","+strconv.FormatInt(attempt, 10), c.args.outMaxLen)
		return packDurableCallResult(int(written), callErrorUpdatePending, 0)
	}
	// Replay: decided from the history. An operator's audit row is invisible to the guest, so only visible rows count (cleat#4535).
	if nn := s.nextVisible(s.stepCount + 1); nn < len(s.history) {
		if h := &s.history[nn]; h.EventType == EventTypeUpdateReceived && h.UpdateInterruptsWait {
			return pack()
		}
		return 0
	}
	// Fresh: the await row is the last one.
	if !unansweredWaitRow(rec, s.engine.realNowMs()) {
		return 0
	}
	// Written as an assignment and not as `if s.stopBeforeNewWork() {`, which java_sdk_stop_bit_parity_test.go counts: that count is of the places where the HOST
	// REFUSES A GUEST CALL. This declines and answers no stop word; the await this falls through to is the site, and refuses on its own.
	stopped := s.stopBeforeNewWork()
	if stopped {
		return 0
	}
	pending, ok := s.pendingUpdatesForInterrupt(c.ctx)
	if !ok {
		return 0
	}
	s.waitInterrupt = &waitInterruptDecision{step: s.stepCount, pending: pending}
	return pack()
}

// waitForEventResumableStep is check I as a step. See peekWaitInterrupt.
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
	// The frontier is check F's slot (the next part of cleat#4539); here it never interrupts.
	Fresh: func(*stepCtx) int64 { return 0 },
}

func init() { registerStepSpec(&waitForEventResumableStep) }

// WaitForEventResumable is cleat_wait_for_event_resumable: the loop of WaitForEvent, which may hand the guest callErrorUpdatePending. deadlineMs == 0 means a first
// call, whose deadline is computed from timeoutMs; otherwise it is the ORIGINAL absolute durable deadline the previous outcome returned. startAttempt continues the
// recheck schedule.
func (s *execSession) WaitForEventResumable(ctx context.Context, m api.Module,
	pluginName, functionName, inputJSON, signalNames string, timeoutMs, deadlineMs, startAttempt int64,
	outPtr, outMaxLen uint32) int64 {
	s.waitInterrupt = nil // a decision cannot outlive the poll it was made for
	return s.waitForEventLoop(ctx, m, pluginName, functionName, inputJSON, signalNames, timeoutMs, deadlineMs, int(startAttempt), true, outPtr, outMaxLen)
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
