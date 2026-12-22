package engine

import "context"

// stoppableFirstEvents are the event types that BEGIN a guest host call the engine can refuse with a stop, and so the
// events a replay-after-kill can stop at (cleat#4079).
//
// Only the FIRST event of a call is listed. A call that takes two events (await_signals, then signal_received) or
// several (call_attempt_failed, then call) must not be cut between them: the guest's replay of that call expects all of
// them, so a stop placed at the second would leave the session mid-call.
//
// Sleep is absent because it records no event (see DurableSleep).
//
// WHICH events are listed is not a judgement call: TestEveryHostStopSiteIsClassifiedForTheStoppableSet derives it. An event
// is a stop point only if BOTH hold: a host site refuses the call that records it, and the component world gives a guest a
// way to RECEIVE that refusal (a WIT function with a typed outcome, stopSurfaces[site].wit). The second is what keeps
// delete_cron out until cleat#5176 (its WIT function returned nothing, so a guest never saw the host's refusal); it is typed now and
// stays out on set_scope's reason, a stop point needing the cleat#5170 recipe (stopSiteNotStoppable).
//
// That test cannot tell a legitimate reason from a STALE one, though, and cleat#5170 measured the blind spot: CreatePromise sat
// in stopSiteNotStoppable with the reason "its WIT function returns a plain string" for as long as that was false, and every stop
// guard passed with it there. Changing what a reason names therefore means re-reading the entry by hand; nothing reddens.
//
// A stop point at an event the guest cannot be stopped at is the unsafe error. Leaving an event out is the safe one: the stop
// lands at an earlier event, and what trails it is recorded and skipped rather than replayed.
//
// Absent on purpose, each with its reason in that test: set_query_state (no refusing site); set_scope (the host refuses it in a
// segment, cleat#4091, and its component WIT function returns result<string, call-failure> since cleat#5145, so a component guest can
// be told to stop at it; it is left out because widening the stop points needs the cleat#5170 recipe, a stop point plus a pre-upgrade
// operator query, cleat#4285);
// delete_cron (typed since cleat#5176, left out as set_scope is), update_completed (no typed outcome in the component world; resolve_promise, reject_promise
// and signal_workflow ARE stop points but only by Service and Op, see stoppableByOp); update_received (the same event type records
// an update's DELIVERY, which no call of the guest refuses); await_promise, which only reads, so a cleanup has no effect of it to
// see. await_child, await_all_children and continue_as_new were listed here before that test existed and have no refusing site,
// so they are not. create_promise WAS absent for the same reason as set_scope; it became a stop point when cleat#5170 typed
// durable-create-promise as result<string, call-failure>.
var stoppableFirstEvents = map[EventType]bool{
	EventTypeCall:                  true,
	EventTypeAwaitSignals:          true,
	EventTypeChildWorkflow:         true,
	EventTypePluginCall:            true,
	EventTypeRunDetached:           true,
	EventTypeSideEffect:            true,
	EventTypeDurableSend:           true,
	EventTypeDefer:                 true,
	EventTypeFetch:                 true,
	EventTypeAcquireLock:           true,
	EventTypeScheduleCron:          true,
	EventTypeDurableScheduleInvoke: true,
	EventTypeCreatePromise:         true,
}

// stoppableByOp lists the event types that are a stop point only when the event's Service and Op say it was the EFFECT and not a
// read or a delivery that shares the type:
//
//   - promise_resolved and promise_rejected are recorded both by resolve_promise and reject_promise (effects) and by await_promise
//     (a read of an already-settled promise), with the same fields otherwise. A stop at the read would let a promise that is
//     already settled return normally and the guest run on inside the segment.
//   - signal_received is recorded both by signal_workflow (an effect: another run is woken, or told it cannot be) and by the
//     DELIVERY of a signal an await_signals was waiting for, which no call of the guest refuses (cleat#4102).
//
// Events recorded before the discriminator existed have no Op and are not stop points, which is the safe direction. The Service is
// part of the key because an Op is only meaningful within one: "resolve" under another service is not a settlement.
var stoppableByOp = map[EventType]stoppableOps{
	EventTypePromiseResolved: {service: PromiseEventService, ops: map[string]bool{PromiseOpResolve: true}},
	EventTypePromiseRejected: {service: PromiseEventService, ops: map[string]bool{PromiseOpReject: true}},
	EventTypeSignalReceived:  {service: SignalEventService, ops: map[string]bool{SignalOpSend: true}},
}

// stoppableOps is the Service an event type's effect records under, and the Ops of that Service that are the effect.
type stoppableOps struct {
	service string
	ops     map[string]bool
}

// isStoppableEvent reports whether rec is the first event of a call a defer segment can stop at.
//
// Whether the Service and Op it reads are in the event checksum differs by event type, and it is worth saying why. For a promise
// settlement they are NOT: eventRecordToPayload hashes the promise_id and the result or error only (the Service/Op formula in
// computeEventChecksum is the fallback for a payload that fails to encode, not the normal path). Replay never reads that Op, so
// editing it cannot change what a replayed guest sees, only where a killed run's segment stops, and the worst outcome is the safe
// one: an earlier stop, skipping an effect. Changing it needs write access to the event store, which can rewrite any row anyway.
// For a signal send they ARE (cleat#4102): replay returns the recorded outcome to the guest, so the outcome and the Op that makes
// the row a send are in the payload. A discriminator whose value a replay RETURNS to the guest is the case that needs to be there.
func isStoppableEvent(rec EventRecord) bool {
	if stoppableFirstEvents[rec.EventType] {
		return true
	}
	so, ok := stoppableByOp[rec.EventType]
	return ok && rec.Service == so.service && so.ops[rec.Op]
}

// lastStoppableIndex returns the index in history of the first event of the last guest call the engine can stop at, or -1
// when there is none.
//
// Events written by a defer drain (InDeferPhase) or by a defer segment (InDeferSegment) are not the body's and are never a
// stop point. A call that retried is
// reported at its first attempt, so the stop lands before the whole call and not between its attempts.
//
// Why the LAST stoppable event. The guest was killed somewhere after it. Everything after it that the history records is
// effect-free or unguarded, so replaying only as far as it, and stopping there, performs every effect the original run
// performed. Between that event and the point where the guest was killed, nothing outside the guest could tell this
// replay from a kill that landed during that call. cleat-review's design review on cleat#4079.
func lastStoppableIndex(history []EventRecord) int {
	for i := len(history) - 1; i >= 0; i-- {
		rec := history[i]
		if rec.InDeferPhase || rec.InDeferSegment || !isStoppableEvent(rec) {
			continue
		}
		for i > 0 && history[i-1].EventType == EventTypeCallAttemptFailed {
			i--
		}
		return i
	}
	return -1
}

// fastForwardToStop leaves replay at the stop point: every remaining event, the stop event itself and any that trail it,
// is skipped without being replayed, and the session is no longer replaying. The guest's next host call is the stop
// event's call; it now takes its FRESH path, where stopBeforeNewWork refuses it with a stop and records nothing.
//
// The checksum chain and the virtual clock advance over each skipped event exactly as advanceReplayStep does for a
// consumed one. Skipping them without that would chain the segment's own first event from the wrong predecessor, which
// verification reports as a checksum mismatch, and the segment's events would then be appended after history rows they
// do not chain from.
//
// The skipped events stay in the history, and the segment's events are recorded after them: stepCount is len(history).
func (s *execSession) fastForwardToStop() {
	for s.stepCount < len(s.history) {
		rec := s.history[s.stepCount]
		s.stepCount++
		if rec.TimestampMs > 0 {
			s.nowMs = rec.TimestampMs
		}
		s.lastChecksum = s.chainAnchor.next(rec, s.lastChecksum)
	}
	s.exitReplay()
	s.stopIdx = -1
}

// armStopAtLastStoppable decides, once, where this session stops. It is a no-op unless the engine was asked to stop at
// the last stoppable event, is running a defer segment over a non-empty history, and the guest is a COMPONENT: a core module
// drains its defers in place after a kill, and a core-module segment stops at its frontier as it always has.
func (s *execSession) armStopAtLastStoppable(_ context.Context, isComponent bool) {
	s.stopIdx = -1
	if !isComponent || s.engine == nil || !s.engine.stopAtLastStoppable || !s.engine.deferPhase || !s.isReplay {
		return
	}
	s.stopArmed = true
	s.stopIdx = lastStoppableIndex(s.history)
	if s.stopIdx == 0 {
		// Nothing precedes the stop event, so no consumed event will trigger the fast-forward.
		s.fastForwardToStop()
	}
}
