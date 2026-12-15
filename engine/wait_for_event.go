package engine

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tetratelabs/wazero/api"
)

// eventWaiter is the narrow interface the cleat_wait_for_event export needs.
// *execSession satisfies it, and it is deliberately NOT folded into
// HostHandler.
//
// HostHandler is implemented by six or more test doubles whose whole purpose is
// to exercise OTHER calls. Adding a method to it makes every one of them grow a
// stub for a call none of them makes -- churn in test files this change has no
// business touching, and a needless collision surface while other streams are
// editing the same package. The compile-time guarantee an interface method
// would buy is a guarantee about test doubles, not about production hosts: the
// only production implementation is execSession. A host that does not implement
// this reports the call as unsupported instead of panicking, which is the
// honest outcome for a double that has no opinion about waiting.
type eventWaiter interface {
	WaitForEvent(ctx context.Context, m api.Module, pluginName, functionName, inputJSON, signalNames string, timeoutMs int64, outPtr, outMaxLen uint32) int64
	// WaitForEventResumable is cleat_wait_for_event_resumable (cleat#4539): the same loop, which may return callErrorUpdatePending to the guest.
	WaitForEventResumable(ctx context.Context, m api.Module, pluginName, functionName, inputJSON, signalNames string, timeoutMs, deadlineMs, startAttempt int64, outPtr, outMaxLen uint32) int64
}

// eventRecheckMs is the FIRST re-claim's wait, and eventRecheckMaxMs is the longest
// any later one waits. Between them the wait doubles each iteration (6 s, 12 s,
// 24 s, ... capped at 300 s): see eventRecheckDelayMs.
//
// The wake is usually the signal the registration itself triggers, so this is
// not the wait's expected duration -- it is how long the loop waits before
// looking again UNPROMPTED. That unprompted look is a safety net, and for one
// case only (cleat#3806): a spurious wake is handled by re-claiming after each
// wake, and the register-versus-publish race is closed inside
// eventtriggers.ClaimOrRegisterAwaiter, which claims a second time after it
// registers. What neither covers is a publish whose INSERT committed and whose
// signalAwaiters then failed: that logs a WARN, keeps the awaiter registered and
// never signals that event again, so only a re-claim can find it -- or, since
// cleat#3835, the event-triggers reconciler, which a worker runs every 30 s and
// which delivers the missing signal for an awaiter whose event has sat unclaimed
// for 15 s.
//
// It was a constant 6 s, and every iteration records a plugin_call and an
// await_signals, so a wait with no event grew its history by about 950 events an
// hour (measured: cleat#3806), roughly 52 hours from the default quota. The cost
// of the doubling is that the WAIT can now take up to eventRecheckMaxMs to notice
// a failed delivery by itself, not 6 s; the reconciler is what keeps that from
// being the delivery's latency.
//
// IT DOES NOT NEED TO BE RECORDED FOR REPLAY: each iteration's wait goes through
// DurableAwaitSignals, which writes its own TimeoutMs into the await_signals
// record, so a replay uses the recorded value and a change here cannot move an
// existing history's deadline. engine/testdata/wait_for_event_history_pre3806.json
// is a history recorded by the 6 s code and replayed by this one.
const (
	eventRecheckMs    = 6000
	eventRecheckMaxMs = 300_000
)

// awaitDivergenceErrCode is the error byte the step dispatcher answers a replay divergence with (reportReplayDivergence packs a literal 1), in every result layout.
// The await's other error bytes are about writing a delivery: callErrorOutputTruncated and callErrorOutputWriteFailed.
const awaitDivergenceErrCode byte = 1

// eventRecheckDelayMs is how long iteration `attempt` (0 for the first) waits
// before re-claiming unprompted: eventRecheckMs doubled `attempt` times, capped at
// eventRecheckMaxMs.
//
// A pure function of the iteration count, because the loop must make the same
// choice on every replay. On a replay of a history written by the 6 s code the
// early iterations are served from the recorded awaits and this value is not
// consulted for them; a fresh iteration after them gets the schedule's value
// for its position (iteration 3 waits 48 s, iteration 6 and later the cap), not
// 6 s restarted.
func eventRecheckDelayMs(attempt int) int64 {
	d := int64(eventRecheckMs)
	for i := 0; i < attempt && d < eventRecheckMaxMs; i++ {
		d *= 2
	}
	if d > eventRecheckMaxMs {
		d = eventRecheckMaxMs
	}
	return d
}

// WaitForEvent blocks until the workflow's claim on an external event
// succeeds, or until the total timeout expires.
//
// # WHAT IT REPLACES, AND WHY THAT IS A PLATFORM JOB
//
// Waiting for an external event used to cost every app author this loop
// (examples/order-lifecycle/order.go): attempt the claim; if it fails, suspend
// on the signal the registration wakes; then attempt the claim again, because
// A WAKE IS NOT PROOF OF A CLAIMABLE EVENT. The invariant that makes the loop
// correct -- a publish's INSERT and its signalAwaiters call are two separate
// steps, so a wake can be spurious -- is a property of THIS mechanism, and
// spelling it in application code means either exporting the internals into
// every app or shipping a workflow that intermittently misses its own event.
// The claim/register/re-claim loop belongs here.
//
// # THE AWAITED FUNCTION IS CLAIM-SHAPED
//
// The primitive is generic over plugins and so cannot know a webhook's
// semantics. It requires the function's JSON output to carry a boolean
// `found`: true returns the output to the caller; false means register and
// wait. await_webhook's AwaitWebhookOutput has that shape, and so does
// eventtriggers.await_event.
//
// A MISSING `found` KEY IS AN ERROR, NOT A NOT-FOUND. Treating a malformed
// output as "no event yet" would loop until the deadline and report a timeout
// for what is really a programming mistake in the plugin -- the same silent
// failure the webhook plugin's own Keys/correlation_key_field guard exists to
// prevent (plugins/webhookingest/host_functions.go). It is reported as a
// failure rather than skipped because a plugin that never answers the
// question would otherwise burn the caller's whole budget in a loop.
//
// REPLAY: NO NEW MECHANISM, AND THE LOOP NEVER CHOOSES
//
// Every attempt routes through s.PluginCall, which IS the fresh/replay
// dispatcher, and every wait routes through s.durableAwaitSignals (DurableAwaitSignals with the resumable marker), whose
// replay arm already reads history positionally. So this loop writes the same
// record sequence the application loop wrote by hand --
//
//	plugin_call, await_signals, signal_received, plugin_call, ...
//
// -- and it does not decide which arm of the plugin path to take: it calls the
// thing that decides. That matters beyond tidiness. The re-invocation policy
// is asked ONLY in replayPluginCall, so a loop that reached the fresh arm
// during replay would make no such decision: it would claim live and get
// found=false where the record says true, diverging at the next step. Here
// there is no path to the fresh arm during replay, because the loop has no
// branch that could take it. await_webhook sets neither Idempotent nor
// SameValueOnReplay, so MayReInvokeOnReplay is false and replay serves the
// RECORDED output (cleat#1318) -- the divergence cannot arise, and the
// "same number of plugin calls on replay" property is enforced by the
// registry rather than by this function being careful.
//
// # THE DEADLINE IS DERIVED FROM THE DURABLE CLOCK, NOT THE WALL CLOCK
//
// deadline is s.nowMs + timeoutMs, and s.nowMs is the session's durable clock,
// so the same computation yields the same deadline on every replay. This is
// the rule DurableAwaitSignals states for its own deadline ("deriving it from
// the current clock would push the timeout further out on every replay and the
// await would never expire"). A real clock read here would be neither
// replayed nor recorded, which is the class of non-determinism `cleat vet`
// exists to catch.
//
// A TIMEOUT IS REPORTED THROUGH THE EXISTING ERROR PATH, deliberately. The
// application loop returned an error on exhaustion, so this does too, and the
// success case is the event in outPtr. That avoids adding a packed result:
// engine/abi_pack_property_test.go asserts the packing regions are free and
// that callSuspendSentinel sits outside them, so a new packed shape is a
// change to a PROPERTY TEST, not a local addition. Reusing
// packDurableCallResult keeps that file untouched.
func (s *execSession) WaitForEvent(ctx context.Context, m api.Module,
	pluginName, functionName, inputJSON, signalNames string, timeoutMs int64,
	outPtr, outMaxLen uint32) int64 {
	// The old export never passes resumable=true, so a guest built before cleat_wait_for_event_resumable existed is never handed callErrorUpdatePending.
	return s.waitForEventCarried(ctx, m, pluginName, functionName, inputJSON, signalNames, timeoutMs, 0, 0, false, outPtr, outMaxLen)
}

// waitForEventLoop is the loop both imports run. resumable says the guest can be handed callErrorUpdatePending (check I, wait_for_event_interrupt.go); deadlineMs and
// startAttempt are a resumed call's carried state, and zero for a first call. boundMs > 0 says the call took a carried deadline (cleat#5050): every await it
// makes is bounded by it. claimStampMs is that carried deadline, written on every claim as the decision a replay reads.
func (s *execSession) waitForEventLoop(ctx context.Context, m api.Module,
	pluginName, functionName, inputJSON, signalNames string, timeoutMs, deadlineMs int64, startAttempt int, resumable bool,
	boundMs, claimStampMs int64, outPtr, outMaxLen uint32) int64 {

	// A fresh WaitForEvent is new work, exactly as a fresh await is: it
	// registers an awaiter and suspends. The guard is on the fresh path only,
	// mirroring DurableAwaitSignals -- during replay the records decide.
	if !s.isReplay && s.stopBeforeNewWork() {
		return callSuspendSentinel
	}
	// NO post-suspension refusal of its own (cleat#4285), on purpose: before its first PluginCall this does nothing but compute a deadline, and every effect it
	// has goes through PluginCall, which refuses once the execution has suspended and answers the stop word this returns unchanged just below. A guard
	// here would be unobservable (removing it changes no answer and no record), which is how one was found unpinned in review.

	// Durable clock, so replay recomputes the same deadline. See the doc above.
	deadline := s.nowMs + timeoutMs
	if deadlineMs != 0 {
		deadline = deadlineMs // a resumed call: the ORIGINAL absolute deadline, unchanged by the interruption
	}

	for attempt := startAttempt; ; attempt++ {
		// ---- 1. attempt the claim, through the recorded plugin path ----
		//
		// s.PluginCall is the dispatcher (fresh vs replay); calling it rather
		// than either arm is what keeps the re-invocation policy in the one
		// place that asks it. The output lands in the caller's own buffer, so
		// the last successful attempt is already where the caller will read it.
		s.claimStampMs = claimStampMs // read by freshPluginCall for THIS claim only (cleat#5050)
		res := s.PluginCall(ctx, m, pluginName, functionName, inputJSON, outPtr, outMaxLen)
		s.claimStampMs = 0
		if res == callSuspendSentinel {
			return res
		}

		written := uint32(uint64(res) >> 40)
		if callErr, errCode := byte((res>>8)&0xFF), byte(res); callErr != 0 || errCode != 0 {
			// The call failed and the message is already in outPtr. Not a wait outcome: surfacing it is what the application loop did with the error it
			// got back. TWO bytes say so, and testing only the call-error byte read the other as success (cleat#4368): a replay divergence answers with
			// call-error 0 and errCode 1, so it was taken for the claim's OUTPUT and reported as "not claim-shaped", the divergence behind a first line
			// that sent the reader to the plugin's output shape. A call that SUCCEEDED has both bytes zero. (An output too big for the guest's buffer sets
			// BOTH, call-error 7 and errCode 7, so it was already a failure here; this is not about it.)
			return res
		}

		// readOutBufString, not readWasmStringValidated(m.Memory(), ...): the
		// wasmtime registration passes m == nil and routes memory through the
		// context, so asking the module for what the plugin call just wrote
		// would panic there. See its doc comment.
		out, ok := readOutBufString(ctx, m, outPtr, written, MaxWasmStringLen)
		if !ok {
			return s.waitForEventFailure(ctx, m, outPtr, outMaxLen,
				fmt.Sprintf("wait_for_event: %s/%s returned an unreadable output (%d bytes)",
					pluginName, functionName, written))
		}

		// What the message may show of `out` (cleat#4321). The call SUCCEEDED, so what it returned is what the awaited function produced, which can be a webhook's
		// payload: named by its size and hash, never printed. (A failure never gets here: its message is the engine's own and went back to the guest above.)
		shownOut := redactedBody(out)
		found, wellFormed := waitForEventClaimFound(out)
		if !wellFormed {
			return s.waitForEventFailure(ctx, m, outPtr, outMaxLen,
				fmt.Sprintf("wait_for_event: %s/%s output has no boolean \"found\" field, so this "+
					"call cannot tell a claimed event from an unclaimed one. The awaited function must be "+
					"claim-shaped -- see WaitForEvent's doc comment. Output was: %s",
					pluginName, functionName, shownOut))
		}
		if found {
			// Claimed. outPtr holds the event, and res carries the length the
			// guest needs.
			return res
		}

		// ---- 2. not claimed: register, then wait to be woken ----
		remaining := deadline - s.nowMs
		if timeoutMs <= 0 || remaining <= 0 {
			return s.waitForEventTimeout(ctx, m, outPtr, outMaxLen, pluginName, functionName, timeoutMs, boundMs != 0)
		}
		waitMs := eventRecheckDelayMs(attempt)
		if remaining < waitMs {
			waitMs = remaining
		}
		// Check I: between the claim that found nothing and the await that registers the wait (cleat#4539).
		if resumable {
			if r := s.waitForEventInterrupt(ctx, m, deadline, int64(attempt), outPtr, outMaxLen); r != 0 {
				return r
			}
		}

		// The wake's own name and payload are not wanted: this loop does not
		// read the wake, it only needs to know the segment may end (the buffer
		// passed is where a divergence message goes, nothing else). The await
		// RECORDS its own timeout, so a replay of this iteration uses the
		// recorded value rather than anything computed here.
		//
		// outPtr serves as BOTH of the await's buffers, a divergence message's and a delivery's (cleat#4368): the claim's output has been read by now and is rewritten
		// by the next claim, so nothing here needs it. Passing none meant a divergence message had nowhere to go, and the wake's own name (13 bytes) overflowed a
		// buffer of none and logged "host call output truncated needed=13 capacity=0" once per replayed wake.
		// durableAwaitSignals, not the public DurableAwaitSignals: `resumable` marks the await as a slice of THIS loop, whose hold may also be ended by a pending
		// update (cleat#4750). The loop's check F is what takes that update at the next claim, so the marker is set here and nowhere else.
		aw := s.durableAwaitSignals(ctx, m, signalNames, waitMs, outPtr, outMaxLen, outPtr, outMaxLen, resumable, boundMs)
		if aw == callSuspendSentinel {
			// DurableAwaitSignals refused the wait outright (a defer segment, or
			// a session that has already suspended) or, since cleat#3378,
			// suspended on it. Propagate the stop unchanged: the guest's
			// suspend check decodes it as a stop.
			return aw
		}
		if byte(aw) == awaitDivergenceErrCode {
			// The await did not answer: a replay divergence, whose message the dispatcher wrote at outPtr (cleat#4368). It was read as "no suspension, no signal",
			// an expired wait, and the loop went round and re-claimed, so a history that no longer matched the workflow was answered by whatever record came next.
			// Return it as the claim's divergence is returned: call-error 0 and the error byte, the message in the buffer. Any OTHER code is the wake's own
			// delivery not fitting the scratch buffer, which this loop does not read.
			return packDurableCallResult(int((uint64(aw)>>32)&0xFFFF), callErrorUnknown, awaitDivergenceErrCode)
		}
		if s.suspendErr != nil {
			// The await suspended the run, so this segment ends here -- and the
			// guest must be TOLD that, not handed a value it reads as success.
			//
			// Returning a decodable zero (responseLen=0, callErrorCode=0,
			// errCode=0) reads as an empty SUCCESSFUL event: the caller runs on
			// with an event that never arrived and records whatever it did with
			// it. That is cleat#933 exactly, in the signaller's own words --
			// "the guest cannot tell the two apart, so it runs on ... the fault
			// is that the history was written" -- and the remedy the signaller
			// already applies to a second await is the same one used here: hand
			// back callSuspendSentinel, which the guest's suspend check reads as
			// a stop. On the wake, replay serves the recorded plugin_call and
			// this loop returns the real event.
			return callSuspendSentinel
		}
		// No suspend and no signal means this iteration's wait genuinely
		// expired, so the condition is re-checked -- which is the whole point
		// of looping on the CONDITION rather than on the wake. The total
		// budget is enforced by `remaining` at the top of the next iteration.
	}
}

// waitForEventClaimFound reports whether a claim-shaped output carries
// found=true, and whether it carries a boolean found field at all.
//
// A POINTER distinguishes the two, and that is the reason for it: an absent
// key and an explicit false both unmarshal to the zero value of a plain bool,
// so a struct with `Found bool` cannot tell a plugin that answered "not yet"
// from one that did not answer the question. See WaitForEvent's doc comment
// for why that distinction is a failure rather than a longer wait.
func waitForEventClaimFound(out string) (found bool, wellFormed bool) {
	var v struct {
		Found *bool `json:"found"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return false, false
	}
	if v.Found == nil {
		return false, false
	}
	return *v.Found, true
}

// waitForEventFailure writes msg into the caller's buffer and reports a failed
// call, the same shape freshPluginCallInternal uses for its own refusals.
func (s *execSession) waitForEventFailure(ctx context.Context, m api.Module, outPtr, outMaxLen uint32, msg string) int64 {
	written, _ := s.writeResult(ctx, m, outPtr, msg, outMaxLen)
	return packDurableCallResult(int(written), callFailureCode, 1)
}

// waitForEventTimeout is the exhaustion path -- what the application loop
// returned when its attempts ran out, and the "or time out" half of the
// contract. It is an error rather than a distinct packed flag; see
// WaitForEvent's doc comment.
func (s *execSession) waitForEventTimeout(ctx context.Context, m api.Module, outPtr, outMaxLen uint32,
	pluginName, functionName string, timeoutMs int64, carried bool) int64 {
	msg := fmt.Sprintf("wait_for_event: no event for %s/%s within %dms", pluginName, functionName, timeoutMs)
	if carried {
		msg += " (deadline carried from the run this one continued)" // cleat#5050
	}
	written, _ := s.writeResult(ctx, m, outPtr, msg, outMaxLen)
	return packDurableCallResult(int(written), callFailureCode, 1)
}
