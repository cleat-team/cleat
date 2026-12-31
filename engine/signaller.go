package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tetratelabs/wazero/api"
)

// DurableAwaitSignals is a step (cleat#4152, W5): the dispatcher owns where the call is in history, whether it may start new work, and what a
// replay consumes; awaitSignalsStep says what the call is. It used to carry all of that in one 350-line function whose comments were the record of
// nine bugs (cleat#933, #947, #975, #1331, #3378, #4105, #4144, #4153, #4157); each is kept next to the rule it produced, below.
func (s *execSession) DurableAwaitSignals(ctx context.Context, m api.Module, signalNames string, timeoutMs int64, sigNamePtr, sigNameMaxLen, payloadPtr, payloadMaxLen uint32) int64 {
	return s.durableAwaitSignals(ctx, m, signalNames, timeoutMs, sigNamePtr, sigNameMaxLen, payloadPtr, payloadMaxLen, false, 0)
}

// durableAwaitSignals is DurableAwaitSignals with the await's resumable marker set, so a HELD await of a resumable WaitForEvent's slice is also woken by a pending update
// (cleat#4750). Only waitForEventLoop calls it, because only that loop has check F behind the await to take the update an ended hold leaves pending.
//
// It is the ONE method that goes through the dispatcher, and the exported DurableAwaitSignals delegates to it: two methods both calling s.step with awaitSignalsStep would be
// two host stop sites to the stop-site scans (stop_correspondence_guard_test.go hostStopSitesIn), and the second is not a host call any guest can reach. The construction of
// the stepArgs — the wait carry (cleat#4511) and both buffer pairs — lives in awaitSignalsArgs, below, so a delegate cannot drift from it.
func (s *execSession) durableAwaitSignals(ctx context.Context, m api.Module, signalNames string, timeoutMs int64,
	sigNamePtr, sigNameMaxLen, payloadPtr, payloadMaxLen uint32, resumable bool, boundMs int64) int64 {
	carry := s.takeWaitCarry()
	if boundMs > 0 { // cleat#5050: a slice of a rollover-bound WaitForEvent
		carry = boundWaitCarry(carry, signalNames, boundMs)
	}
	return s.step(ctx, m, &awaitSignalsStep, awaitSignalsArgs(signalNames, timeoutMs, sigNamePtr, sigNameMaxLen, payloadPtr, payloadMaxLen, resumable, carry))
}

// resumableMarker is stepArgs.i2 for awaitSignalsStep when its await is a slice of a resumable WaitForEvent (cleat#4750): the wait is then update-aware, and a hold of it also
// reads the update store. It is host-internal plumbing and not a guest-visible argument, so it changes no ABI and no history meaning: awaitSignalsStep's Identity and Role
// read only s1 and i1.
const resumableMarker int64 = 1

// awaitSignalsArgs is the ONE construction of the await's stepArgs, for both entries: the wait carry (cleat#4511) and both buffer pairs are passed once, here, so they cannot
// drift between the public import and the WaitForEvent loop.
func awaitSignalsArgs(signalNames string, timeoutMs int64, sigNamePtr, sigNameMaxLen, payloadPtr, payloadMaxLen uint32, resumable bool, carry *waitCarry) stepArgs {
	args := stepArgs{
		s1: signalNames, i1: timeoutMs, carry: carry,
		// A divergence message goes to the payload buffer, as it always did; the signal's name has its own.
		outPtr: payloadPtr, outMaxLen: payloadMaxLen,
		out2Ptr: sigNamePtr, out2MaxLen: sigNameMaxLen,
	}
	if resumable {
		args.i2 = resumableMarker
	}
	return args
}

// awaitSignalsStep is DurableAwaitSignals. Its history is, per call, one of:
//
//	[signal_received]            a first poll found a delivery: no await record is written for a poll that answered at once
//	[await]                      the await timed out, or was a no-wait poll that found nothing (cleat#4144); also a history that ENDS here
//	[await, signal_received]     the await was recorded, then answered
//
// Identity is what makes the runs separable. The await's names must be the call's, and a delivery's name must be one it asked for: without that
// a delivery recorded for another await was consumed by this one (the misattribution cleat#933 describes), and a run of timed-out awaits could
// not be told apart from the next call's records (validate() requires an Identity for EndsWithoutFinal). That is a TIGHTENING: the old code
// compared nothing. MaxPrefix is 1 because a polling loop that times out records [await, await, ...] with the SAME names each time, which no
// Identity can separate.
//
// A no-wait call (timeout <= 0) whose recorded await is also no-wait is a run of ONE record, so the delivery that follows it belongs to the next
// call and is never paired (cleat#4144: the poll loop's [await, delivery] is two calls). That is the Role's dependence on the call's argument.
var awaitSignalsStep = stepSpec{
	Name:               "await_signals",
	NoDivergenceDetail: "its old message was the shared one: the step and both event types; " + divergenceSweepNote,
	// sigNameLen 48-63, payloadLen 32-47, timedOut 16-31, errCode 0-15: its own layout, not the simple one (see resultLayout)
	Result:           layoutAwaitSignals,
	Effect:           effectEffect,
	Records:          recordsMany,
	Want:             EventTypeSignalReceived,
	EndsWithoutFinal: true,
	MaxPrefix:        1,
	Identity: func(a stepArgs, rec *EventRecord) string {
		asked := parseSignalNames(a.s1)
		switch rec.EventType {
		case EventTypeAwaitSignals:
			if got := parseSignalNames(rec.SignalNames); !sameSignalNames(got, asked) {
				return fmt.Sprintf("signals %v, recorded %v", asked, got)
			}
		case EventTypeSignalReceived:
			for _, n := range asked {
				if n == rec.SignalName {
					return ""
				}
			}
			return fmt.Sprintf("signals %v, recorded a delivery of %q", asked, rec.SignalName)
		}
		return ""
	},
	Role: func(a stepArgs, rec *EventRecord) recordRole {
		switch rec.EventType {
		case EventTypeSignalReceived:
			return roleFinal
		case EventTypeAwaitSignals:
			if a.i1 <= 0 && rec.TimeoutMs <= 0 {
				return roleFinal // a no-wait poll that found nothing: a run of one, the answer is the timeout
			}
			return rolePrefix
		}
		return roleForeign
	},
	DecodeRun: func(c *stepCtx, run []EventRecord) int64 {
		last := run[len(run)-1]
		if last.EventType != EventTypeSignalReceived {
			// An await with nothing after it that answers it: history CONTINUES past it with something that is not a delivery, so the original
			// execution reached that event without receiving a signal, and the await timed out. The store is NOT consulted: an event can only
			// land at the frontier, so there is nowhere to put a delivery that belongs in the middle of a written history (cleat#947: polling
			// here handed the guest a signal the original run never saw and wrote a record that collided with the one already at that step).
			return packAwaitSignalsResult(0, 0, true, 0)
		}
		return awaitDelivery(c, last.SignalName, last.SignalPayload)
	},
	// A history written before cleat#4151 recorded nothing for a no-wait poll that timed out (cleat#1331), so the record at this step is the
	// NEXT call's. A no-wait poll's answer is the timeout, and the record is left for the call it belongs to. A build that has #4151 records every
	// such poll, so it never gets here.
	ForeignFirst: func(a stepArgs) (int64, bool) {
		if a.i1 <= 0 {
			return packAwaitSignalsResult(0, 0, true, 0), true
		}
		return 0, false
	},
	Fresh: func(c *stepCtx) int64 {
		s, ctx := c.s, c.ctx
		names, timeoutMs := c.args.s1, c.args.i1

		// deliverIfWaiting is the ONE read of the signal store an await makes, on the first poll, at the replay frontier and after a wake: it polls
		// the asked names in order, and a delivery found is recorded and THEN consumed (so a crash between them leaves the delivery for the next
		// poll, never a consumed delivery with no record), then written to the guest. A store error is read as nothing found. It is a closure here,
		// and not a function, because every Record call must sit inside a spec's Fresh: that is what the dispatcher's exemption for Record says.
		deliverIfWaiting := func() (int64, bool) {
			if s.engine.signalStore == nil {
				return 0, false
			}
			for _, name := range parseSignalNames(names) {
				d, found, err := s.engine.signalStore.PollSignal(ctx, s.engine.workflowID, name)
				if err == nil && found {
					// The caller recorded on the row at admission (cleat#4514), copied onto the event BEFORE the consume below deletes the row: after
					// that the event is the only durable copy, and a replay reads the caller from it and never from the store. "" writes no key, so an
					// unrecorded delivery keeps the checksum it had before this field existed.
					if s.waitForEventCall {
						// cleat#5108: a WaitForEvent's delivery is a recorded event that counts toward the cap. Counted and never refused: refusing would change which
						// delivery the run answers, and the next claim's cap check stops the run one row later.
						s.eventCount++
					}
					c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeSignalReceived, SignalName: name, SignalPayload: d.Payload, Caller: d.Caller})
					s.consumeDelivered(ctx, name, d)
					return awaitDelivery(c, name, d.Payload), true
				}
			}
			return 0, false
		}

		// A SECOND AWAIT IN A SESSION THAT HAS ALREADY SUSPENDED IS ALSO NEW WORK (cleat#933): a suspending await's result used to be
		// byte-identical to a timeout, the guest ran on, and the next await recorded a second await_signals into a segment that had already ended.
		// Since cleat#3378 the suspending await returns the stop, so this is the backstop for a guest that ignores it, and for the defer drain.
		// Scoped to awaits deliberately: widening it to every call refused the cleanup a workflow registered at a continue-as-new boundary.
		if s.suspendErr != nil && !s.inDeferDrain {
			return callSuspendSentinel
		}

		if len(c.Prefix) > 0 {
			// The history ENDED INSIDE this run: the await was recorded and not answered, and replay has just ended. Replay ends here, and
			// saying so is load-bearing: polling the store and consuming a delivery is new work, and recordEvent persists differently on the
			// two sides of that line (a signal_received recorded with replay still on skipped the checksum chain: cleat#933's
			// "step 2: checksum mismatch").
			if r, ok := deliverIfWaiting(); ok {
				return r
			}
			// Still nothing. The await has NOT resolved, so it must suspend, not report a timeout that has not happened (cleat#933). The
			// deadline comes from the RECORDED await, not from now: deriving it from the clock would push the timeout out on every replay and
			// the await would never expire. A deadline already passed is a genuine timeout. A record with no timestamp, or no timeout, has no
			// usable deadline, and rec.TimestampMs + rec.TimeoutMs would be a few seconds past the epoch, so it would time out instantly.
			rec := c.Prefix[0]
			deadline := rec.TimestampMs + clampGuestMs(rec.TimeoutMs)
			if rec.TimestampMs > 0 && rec.TimeoutMs > 0 && s.engine.realNowMs() >= deadline {
				return packAwaitSignalsResult(0, 0, true, 0)
			}
			if rolloverBoundApplies(c.args.carry, names) && c.args.carry.deadlineMs <= rec.TimestampMs {
				return packAwaitSignalsResult(0, 0, true, 0) // cleat#5050: a bound wait resumed at the frontier past D expires; no park
			}
			req := parkRequest{
				Kind: wakeSignal, Key: names, DeadlineMs: deadline,
				Reason:        fmt.Sprintf("await_signals(%s, %dms) [replayed]", rec.SignalNames, rec.TimeoutMs),
				Until:         time.UnixMilli(deadline),
				Recheck:       signalRecheckFor(s, names),
				RecheckUpdate: updateRecheckFor(s, c.args.i2 == resumableMarker),
			}
			if rec.TimestampMs == 0 || rec.TimeoutMs <= 0 {
				// The deadline above is INVENTED (a record with no timestamp, or no timeout, has none), and it lies at about now. It must not be
				// handed to a wake source: a wait that parks until a deadline of now would time out on the first return, where the old code
				// suspended from now. So it suspends, as it always did, and never asks the source. Reachable once a source exists: the quorum
				// helpers recompute the timeout argument on every iteration (cleat-review3, #4249). Whether such an await should keep suspending
				// into an immediate re-claim is a separate question and is not decided here.
				req.DeadlineMs = s.engine.realNowMs() + clampGuestMs(rec.TimeoutMs)
				req.Until = time.UnixMilli(req.DeadlineMs)
				s.suspendFor(req)
				return s.suspendingAwaitResult()
			}
			return awaitSuspendOrPark(c, deliverIfWaiting, req, packAwaitSignalsResult(0, 0, true, 0))
		}

		// Fresh: the store first, so a delivery that is already waiting is returned and no await is recorded for it.
		if r, ok := deliverIfWaiting(); ok {
			return r
		}
		// A 0ms await has no deadline to expire, so it must not suspend (cleat#1331): a deadline of NOW makes the run immediately re-claimable and
		// it livelocks at about fourteen claims a second. Guarded here as well as in the SDK because this is on the public interface and a guest
		// that computes a sub-millisecond timeout arrives here with 0. It RECORDS the await (cleat#4144, #4153): the constant it returns is the
		// outcome of a look at the store, and a replay that reached this call after a signal arrived would otherwise return the signal where the
		// original returned a timeout. A poll loop therefore records one event per iteration, each counting toward the event cap.
		if timeoutMs <= 0 {
			if s.refuseAtEventCap(c) {
				return s.suspendingAwaitResult()
			}
			c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitSignals, SignalNames: names, TimeoutMs: timeoutMs})
			return packAwaitSignalsResult(0, 0, true, 0)
		}
		// Record the await, then wait: it is written BEFORE the call blocks or suspends, once, and never per iteration of a park.
		//
		// The first wait after an update that interrupted a wait of these names keeps THAT wait's deadline (cleat#4511, waitCarry): the guest called once.
		//
		// cleat#5108: a slice of a WaitForEvent loop counts toward the event cap, and at the cap it is refused as the no-wait await is: the continue-as-new
		// is started (it owes the in-flight deadline, wait_deadline_carry.go) and the stop is returned. A plain timed await is not counted (the deferral in
		// docs/design/replay-step-dispatcher.md), so it never reaches this.
		if s.waitForEventCall && s.refuseAtEventCap(c) {
			return s.suspendingAwaitResult()
		}
		var recTimeoutMs, recStampMs int64
		var carriedUntil time.Time
		var carried, expired bool
		if rolloverBoundApplies(c.args.carry, names) {
			// cleat#5050: a slice of a rollover-bound wait. Floored to the durable clock, and expired with no park at or past D.
			recTimeoutMs, recStampMs, carriedUntil, expired = c.carriedWaitBounded(timeoutMs)
			carried = true
		} else {
			recTimeoutMs, recStampMs, carriedUntil, carried = c.carriedWait(EventTypeAwaitSignals, func(k string) bool { return sameSignalNames(parseSignalNames(k), parseSignalNames(names)) }, timeoutMs)
		}
		if !carried {
			recTimeoutMs, recStampMs = timeoutMs, 0
		}
		c.Record(EventRecord{Step: s.stepCount, EventType: EventTypeAwaitSignals, SignalNames: names, TimeoutMs: recTimeoutMs, TimestampMs: recStampMs})
		if expired {
			// The carried deadline is at or before the stamp this row persists (cleat#5050): the wait is over. No park and no wake past it. The row is the row
			// an expired carry has always recorded (TimeoutMs 1), and a replay already reads [await, next claim] as expired.
			return packAwaitSignalsResult(0, 0, true, 0)
		}
		// AFTER the record, as it always was: recording moves the session's clock to the event's timestamp, and a deadline measured from the clock BEFORE it is
		// earlier by however long it had been since the last event (a held wait then looks too close to hold, a real-guest test said so).
		until := time.UnixMilli(s.nowMs).Add(guestMsDuration(timeoutMs))
		if carried {
			until = carriedUntil
		}
		return awaitSuspendOrPark(c, deliverIfWaiting, parkRequest{
			Kind: wakeSignal, Key: names, DeadlineMs: until.UnixMilli(),
			Reason:        fmt.Sprintf("await_signals(%s, %dms)", names, timeoutMs),
			Until:         until,
			Recheck:       signalRecheckFor(s, names),
			RecheckUpdate: updateRecheckFor(s, c.args.i2 == resumableMarker),
		}, packAwaitSignalsResult(0, 0, true, 0))
	},
}

func init() { registerStepSpec(&awaitSignalsStep) }

// signalRecheckFor is the read a HELD signal wait runs to find its delivery without being woken by anything (parkRequest.Recheck): is a delivery of any asked name waiting? It asks the
// same store, for the same workflow and in the same order as deliverIfWaiting, and PollSignal does not consume, so this changes nothing. It does not record an event or write to the
// guest: after a wake the call's own read, deliverIfWaiting, does that, so the delivery still reaches the guest through the one path replay uses.
//
// Unlike deliverIfWaiting, which reads a store error as "nothing found", this returns it: a hold that cannot tell must end and let the run suspend, because a wait that reads every
// error as "not yet" would hold a run for its whole deadline against a store that is down. A nil store returns nil, which means the wait cannot be held (nothing could wake it).
func signalRecheckFor(s *execSession, names string) func(ctx context.Context) (bool, error) {
	if s.engine.signalStore == nil {
		return nil
	}
	list := parseSignalNames(names)
	workflowID := s.engine.workflowID
	store := s.engine.signalStore
	return func(ctx context.Context) (bool, error) {
		for _, name := range list {
			_, found, err := store.PollSignal(ctx, workflowID, name)
			if err != nil {
				return false, err
			}
			if found {
				return true, nil
			}
		}
		return false, nil
	}
}

// updateRecheckFor is the SECOND read a held resumable WaitForEvent slice's recheck runs when the signal recheck found nothing (cleat#4750): is an update for this
// workflow pending, and not one this execution already completed? It is nil unless the await carries the resumable marker and the engine has an update store, so a
// plain await_signals and a wait that is not a resumable WaitForEvent's slice never read the update store at all.
//
// It is a READ and nothing else: no consume, no record, no guest memory. The claim that follows the ended hold (the loop's check F) does all three, which is why the
// hold can end here without the update being lost or taken twice. It mirrors check F's own gates: an update open in this execution means a wait made inside that
// handler, which is not interrupted by its own request, and a suspended session declines (waitInterruptMayApply).
//
// Unlike pendingUpdatesForInterrupt — which reads a store error as "nothing pending" and logs — this returns the error, so the hold ends as a refusal and the run
// suspends rather than sitting out its whole deadline against a store that is down (the same reason signalRecheckFor returns its error).
func updateRecheckFor(s *execSession, resumable bool) func(ctx context.Context) (bool, error) {
	if !resumable || s.engine.updateStore == nil {
		return nil
	}
	store := s.engine.updateStore
	workflowID := s.engine.workflowID
	return func(ctx context.Context) (bool, error) {
		if len(s.openUpdates) > 0 || s.suspendErr != nil {
			return false, nil
		}
		pending, err := store.GetPendingUpdateRequests(ctx, workflowID)
		if err != nil {
			return false, err
		}
		return len(s.withoutCompletedHere(pending)) > 0, nil
	}
}

// awaitSuspendOrPark is the wait: park if this session may and there is a wake source, else suspend (production today: every wait suspends). timedOut is
// the word the call hands back when the deadline has passed: await_signals and await_promise pack it differently, and the loop is the same.
//
// What a park returns is ADVISORY, exactly as for a durable sleep (cleat#4237): a wake and a deadline both carry no payload, a delivery can land
// with either, and a source can be wrong about the time. So after EVERY return from the source the call polls the store once, through the same read
// the first poll used; it is a timeout only if the engine's real clock agrees the deadline has passed; and a deadline outcome the clock does not
// agree with suspends, so the scheduler's own clock decides when the run wakes. Trusting the outcome returned a timeout without looking, which lost
// a delivery that landed with the deadline (it was then delivered only by suspend and replay) and timed a wait out at once on a source that was early.
// The clock check also gives an empty wake loop an exit that does not depend on the source. The real clock, not the cached one (s.nowMs), because
// the scheduler wakes on real time: the same reasoning as AwaitPromise's deadline.
//
// Baseline is 0: the lost-wakeup window is closed by the wake source's own ordering (it registers, then the call re-polls), so no sequence is
// compared in v1 (WS-cleat-2, #4152).
func awaitSuspendOrPark(c *stepCtx, deliverIfWaiting func() (int64, bool), req parkRequest, timedOut int64) int64 {
	for {
		out := c.s.parkOrSuspend(c.ctx, req)
		if out == parkRefused {
			return c.s.suspendingAwaitResult()
		}
		if r, ok := deliverIfWaiting(); ok {
			return r
		}
		// cleat#4750, trap 1: an update ended the hold. Return the timeout word WITHOUT parking again. The loop goes round, claims, and its check F takes the
		// update (still pending, so it answers at that claim); a re-park here would run the same recheck, find the same pending row, and re-admit the hold in a
		// tight loop until the deadline. A delivery that landed with the update has already won above, exactly as at a real expiry.
		if out == parkWokeUpdate {
			return timedOut
		}
		if c.s.engine.realNowMs() >= req.DeadlineMs {
			return timedOut
		}
		if out == parkDeadline {
			c.s.suspendFor(req)
			return c.s.suspendingAwaitResult()
		}
	}
}

// awaitDelivery writes a delivery's name and payload to the guest. Either write can overflow, and the first non-zero code wins: a caller that
// sees one truncation does not need to know there were two, and reporting success because only the payload was cut would be the defect this
// replaced.
func awaitDelivery(c *stepCtx, name, payload string) int64 {
	written, writtenEC := c.s.writeOut(c.ctx, c.m, c.args.out2Ptr, name, c.args.out2MaxLen)
	payloadWritten, payloadEC := c.s.writeOut(c.ctx, c.m, c.args.outPtr, payload, c.args.outMaxLen)
	return packAwaitSignalsResult(written, payloadWritten, false, uint32(firstNonZero(writtenEC, payloadEC)))
}

func sameSignalNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// suspendingAwaitResult is what an await that has just suspended the run hands
// back to the guest: callSuspendSentinel, which every SDK's await_signals
// binding reads as a stop before decoding any field -- Go panics ErrSuspend,
// Rust returns Err(Suspended), Java throws, Python raises, AssemblyScript sets
// its stop flag (IMPROVEMENT-PLAN 3.202). cleat#3378.
//
// It used to return packAwaitSignalsResult(0, 0, true, 0), on the belief that
// setting suspendErr ended the segment before the guest could observe the
// value. It did not. That word is byte-identical to a genuine timeout, the
// guest ran on down its timeout branch, and the first call there that did not
// check suspendErr executed: a PluginCall delivered a real webhook 5ms into a
// 120s wait, and its plugin_call record then committed every replay to the
// same false timeout. The only call that did stop it was a second await
// (cleat#933's guard below), which is why a loop of awaits looked fine.
//
// EXCEPT INSIDE THE HOST-RUN DEFER DRAIN, for the reason the cleat#933 guard
// exempts it: there the host is running the guest's cleanup itself, and a stop
// raised from inside a defer body would abandon the cleanup after it. The run
// still suspends -- suspendErr is set either way.
func (s *execSession) suspendingAwaitResult() int64 {
	if s.inDeferDrain {
		return packAwaitSignalsResult(0, 0, true, 0)
	}
	return callSuspendSentinel
}

// The paths on which poll_cancellation records nothing, each named once and used both where Fresh announces it (c.RecordsNothing) and in RecordsNothingOn, so the
// reason a path gives and the reason the spec lists cannot differ by a character (the dispatcher accepts only an exact match).
const (
	cancelPollNothingNoStore    = "no signal store: nothing to poll, the guest is told it is not cancelled"
	cancelPollNothingUnreadable = "the cancellation flag could not be read: the guest is told it is not cancelled"
	cancelPollNothingNotYet     = "the workflow is not cancelled"
)

// PollCancellation asks whether this workflow has been cancelled (cleat#4691).
//
// It is a step. A poll that answers TRUE records one cancellation_observed, with the reason the guest was told, BEFORE it answers: the guest branches on the
// answer, and the next segment replays that poll from the record, not from the store. A poll that answers false records nothing, so on replay a record of
// another type at its step means "answered false here originally" (ForeignFirst).
//
// Until cleat#4691 this answered 0 for as long as s.isReplay held, "never cancelled during replay". After a resume that is true until a recording call reaches
// the end of history, so the first poll after a resume, made AT the end of history, missed a cancel that was already in the store. A step at the end of
// history leaves replay and runs fresh, which is what reads the store now. The consequence: a poll at the end of history ends replay even when it answers false.
func (s *execSession) PollCancellation(ctx context.Context, m api.Module, reasonPtr, reasonMaxLen uint32) int64 {
	// 1. Already observed in this execution, fresh (it recorded) or replayed (it consumed the record): answer from state and record nothing, so a
	//    `for !cancelled { poll; sleep }` loop cannot grow history, and a replay reconstructs the flag by consuming the one record.
	if s.cancelObserved {
		return s.writeCancelled(ctx, m, reasonPtr, reasonMaxLen, s.cancelReason)
	}
	// 2. Which poll at this step position this is. A poll that answers false records nothing and neither does Sleep, so a guest loop of poll, sleep, poll, sleep,
	//    poll(true) makes several polls at ONE step position, only the last of which was true. The reset is lazy, here, because stepCount only ever grows inside
	//    a session (every advance is an increment: callintent.go, children.go, lifecycle.go recordEvent, replayer.go advanceReplayStep, stop_at_last_stoppable.go).
	if s.cancelPollAt != s.stepCount {
		s.cancelPollAt, s.cancelPollOrdinal = s.stepCount, 0
	}
	ord := s.cancelPollOrdinal
	s.cancelPollOrdinal++
	// 3. Replay, at THIS type's record but another poll's: an earlier poll at this position answered false on the original run. Answer 0 without consuming the
	//    record and without leaving replay. Like ForeignFirst, a pure function of the history and the counter.
	if s.isReplay && s.stepCount < len(s.history) {
		if rec := s.history[s.stepCount]; rec.EventType == EventTypeCancellationObserved && rec.CancelPollOrdinal != ord {
			return 0
		}
	}
	return s.step(ctx, m, &pollCancellationStep, stepArgs{i1: int64(ord), outPtr: reasonPtr, outMaxLen: reasonMaxLen})
}

// writeCancelled writes the reason into the guest's buffer and packs the answer. The count is the bytes WRITTEN, not len(reason): writeResult truncates to
// reasonMaxLen, and reporting the untruncated length tells the guest to read past what was written (TestPollCancellation_ReportsBytesWrittenNotReasonLength).
func (s *execSession) writeCancelled(ctx context.Context, m api.Module, ptr, maxLen uint32, reason string) int64 {
	written, _ := s.writeResult(ctx, m, ptr, reason, maxLen)
	return int64(uint64(written)<<32 | 1) // cancelled=true
}

// readCancellationLive asks the store and records nothing. A store error answers "not cancelled", as it always has. When it does not answer true, why is the
// reason Fresh gives c.RecordsNothing.
func (s *execSession) readCancellationLive(ctx context.Context) (cancelled bool, reason, why string) {
	if s.engine.signalStore == nil {
		return false, "", cancelPollNothingNoStore
	}
	cancelled, reason, err := s.engine.signalStore.PollCancellation(ctx, s.engine.workflowID)
	if err != nil {
		s.engine.log().WarnContext(ctx, "poll_cancellation: reading the cancellation flag", "workflow_id", s.engine.workflowID, "error", err)
		return false, "", cancelPollNothingUnreadable
	}
	if !cancelled {
		return false, "", cancelPollNothingNotYet
	}
	return true, reason, ""
}

// pollCancellationStep is PollCancellation as a step (cleat#4691), modelled on pollUpdateStep.
//
// It cannot report a divergence: ForeignFirst answers (0, true) for any record that is not a cancellation_observed, and PollCancellation answers a
// cancellation_observed of another ordinal before it calls step, so step never reaches replayDivergenceAt for this spec. That matters because a simple-layout
// divergence is packSimpleResult(1, len), which the guest would read as "cancelled, with this message as the reason" (READ: step_dispatcher.go step).
var pollCancellationStep = stepSpec{
	Name:    "poll_cancellation",
	Result:  layoutSimple,
	Effect:  effectEffect,
	Records: recordsOne,
	Want:    EventTypeCancellationObserved,
	// A poll records a cancellation_observed only when it answers true. The fourth way to answer without recording, "already observed in this execution", is
	// answered before step and never reaches Fresh, so it has no entry here.
	RecordsNothingOn:   []string{cancelPollNothingNoStore, cancelPollNothingUnreadable, cancelPollNothingNotYet},
	NoIdentity:         "a poll names nothing: it asks whether this workflow is cancelled, so there is no field to compare; which poll at a step it was is checked before step (CancelPollOrdinal)",
	NoDivergenceDetail: "it had no divergence message: it was outside the dispatcher and answered 0 in replay; a record of another type at its step is answered 0 WITHOUT advancing and WITHOUT leaving replay (ForeignFirst), so it never reports a divergence; " + divergenceSweepNote,
	// The old poll was refused in no state, and a TRUE answer is recorded in the stop states (a defer segment, a drain, after a shutdown, after a write failure)
	// as register_update_handler is.
	Refuse: neverRefuse,
	// After this execution has suspended, the poll answers the live flag, as the old poll did, and records nothing: step answers AfterSuspend for EVERY non-Pure step
	// once suspendedAlready() holds and never runs Fresh (READ: step_dispatcher.go), so nothing this session does afterwards can be recorded behind this answer,
	// and the next segment asks again at a point the original run reaches fresh. cancelObserved is NOT set: nothing was recorded for a replay to rebuild it from.
	// This is the one TRUE answer given without a record.
	AfterSuspend: func(c *stepCtx) int64 {
		if ok, reason, _ := c.s.readCancellationLive(c.ctx); ok {
			return c.s.writeCancelled(c.ctx, c.m, c.args.outPtr, c.args.outMaxLen, reason)
		}
		return 0
	},
	ForeignFirst: func(stepArgs) (int64, bool) { return 0, true },
	Decode: func(c *stepCtx, rec *EventRecord) int64 {
		c.s.cancelObserved, c.s.cancelReason = true, rec.Response
		return c.s.writeCancelled(c.ctx, c.m, c.args.outPtr, c.args.outMaxLen, rec.Response)
	},
	Fresh: func(c *stepCtx) int64 {
		cancelled, reason, why := c.s.readCancellationLive(c.ctx)
		if !cancelled {
			c.RecordsNothing(why)
			return 0
		}
		// Record BEFORE answering: the guest branches on the answer, so a replay must find it.
		c.Record(EventRecord{Step: c.s.stepCount, EventType: EventTypeCancellationObserved, Response: reason, CancelPollOrdinal: int(c.args.i1)})
		c.s.cancelObserved, c.s.cancelReason = true, reason
		return c.s.writeCancelled(c.ctx, c.m, c.args.outPtr, c.args.outMaxLen, reason)
	},
}

func init() { registerStepSpec(&pollCancellationStep) }

// PollSignal is the guest's non-durable peek: it reports whether a signal is
// waiting and does NOT consume it, so a workflow can poll in a loop without
// draining the queue. Only the await paths consume, and only after recording
// the event that makes the consumption replayable.
// PollSignal is the non-blocking counterpart to DurableAwaitSignals: it answers
// immediately rather than suspending.
//
// It records no event, and does not need to. The rule replay requires is not
// "everything writes an event" -- DurableSleep is deterministic and stores
// nothing -- but "the answer is a function of recorded state". A signal's
// delivered_at is recorded state, and the session's durable clock is too, so
// the answer is derived from the two. That is the same resolution #847 reached
// for PollChild, arrived at independently and for the same reason.
//
// Before this, PollSignal re-queried the store live on every execution, with no
// isReplay check at all, unlike SignalWorkflow immediately below it. So a poll
// that answered "nothing" before a suspension answered "yes, here is the
// payload" after the prefix re-ran -- returning a payload that did not exist
// when that line first executed (#882).
//
// A sweep of all 50 host-call entry points found exactly two reading live state
// without replay handling: PollChild and this. The family is closed, confirmed
// independently from the opposite direction -- enumerate everything that reads
// live state, then ask which are entry points, so a call the first enumeration
// missed still surfaces in the second.
//
// The two sweeps quote different totals because they count different things,
// not because either is wrong: 50 is the host-call entry points HostHandler
// declares, 98 is the methods on *execSession, of which 25 touch a store. If
// you meet both numbers below, that is why.
//
// Also naming the comparison, since the instruction "read the durable-time
// comparison instead" points at a different symbol in each: PollChild compares
// completed_at, this method compares DeliveredAtMs, both against s.nowMs.
//
// WARNING TO WHOEVER RUNS THAT SWEEP NEXT, because it will mislead you:
//
// This method and PollChild have NO isReplay check, no history read and record
// no event -- deliberately, because both derive their answer from durable time
// instead. A scan that looks for replay handling by name (isReplay,
// advanceReplayStep, exitReplay) therefore flags the two calls in this codebase
// that solved the problem most thoroughly, and flags them exactly as it flagged
// them when they were broken.
//
// The output looks identical before and after the fix. Do not conclude from it
// that these were reverted; read the comparison against s.nowMs instead.
//
// Recorded here rather than on the closed issue, because a sweep is written by
// someone reading the code, not the tracker.
//
// THE SAME WARNING FROM THE OTHER SIDE, and the more alarming half.
//
// The first version of that sweep hard-coded five store field names and did not
// include childWfStore. That blind spot was not one method, it was SEVEN -- the
// entire child-workflow surface of execSession: AwaitAnyChild, AwaitChild,
// PollChild, RunDetached, childWorkflowWithVersion, freshAwaitAllChildren and
// resolveChildVersion. Verified by counting.
//
// It still produced the right total, because the total was known independently.
// PollChild was already filed as #847 by the person running the sweep -- so the
// sweep was run against a case already known to be broken, DID NOT REPORT IT,
// and was believed anyway because its answer matched what its author already
// thought.
//
// So: one sweep will flag two calls that are fine, and another can miss seven
// and still look right. Neither failure is visible in the output. Give any such
// scan a case you already know it must find, and check that it finds it.
func (s *execSession) PollSignal(ctx context.Context, m api.Module, signalName string, payloadPtr, payloadMaxLen uint32) int64 {
	if s.engine.signalStore != nil {
		d, found, err := s.engine.signalStore.PollSignal(ctx, s.engine.workflowID, signalName)
		if err == nil && found && s.signalIsVisibleNow(d) {
			written, _ := s.writeResult(ctx, m, payloadPtr, d.Payload, payloadMaxLen)
			flags := uint32(0x0100) // found=true
			return int64(uint64(written)<<32 | uint64(flags))
		}
	}
	return 0 // not found
}

// signalIsVisibleNow reports whether a delivery had already arrived as of this
// session's durable clock.
//
// A signal delivered AFTER that instant was not visible to the original
// execution, so no replay may see it either -- that is the whole of #882.
//
// A zero DeliveredAtMs means the store did not populate it, which no real store
// does: the column is NOT NULL DEFAULT now() in all three schemas, and
// TestEveryPollSignalSelectsDeliveredAt holds them to it. Only a test double
// reaches this, and it is treated as visible so doubles keep behaving as they
// did.
//
// The comparison is not exact and cannot be. delivered_at is written by the
// DATABASE clock (now()), while nowMs derives from the WORKER clock via
// rec.TimestampMs -- measured 40-60ms apart on two machines (#804). A signal
// delivered within that window of the poll may fall on either side. What the
// comparison guarantees is the property that matters: the answer depends only
// on two recorded values, so it is the same on every replay. It is
// deterministic, not precise, and those are different claims.
func (s *execSession) signalIsVisibleNow(d SignalDelivery) bool {
	if d.DeliveredAtMs == 0 {
		return true
	}
	return d.DeliveredAtMs <= s.nowMs
}

// SendSignalAndWait and ReplyToSignal lived here until 2026-09-06 and were
// both INERT (IMPROVEMENT-PLAN 3.220). SendSignalAndWait did the replay check,
// the stop guard and the authorization check, then polled the TARGET's queue
// and suspended -- it never called DeliverSignal, so it waited for a reply to
// a message it had not sent. ReplyToSignal recorded a local
// EventTypeSignalReceived named by the correlation ID and wrote nothing
// anywhere.
//
// Request/reply is now an SDK composite in all five languages: a promise is
// the reply channel and its ID is the correlation ID, so the reply address is
// data rather than protocol -- which is how DBOS and Temporal handle it too,
// neither having a primitive for it.
// The send side's event (cleat#4102). A send and a delivery are both recorded as signal_received, and the await path matches on
// that type alone, so the send carries Service and Op to be told apart from a delivery, and its OUTCOME in Response. The outcome is
// what replay returns to the guest, so it is inside the event checksum (eventRecordToPayload) and survives compaction. Response is
// empty for a send that was delivered, which is also what every send recorded before cleat#4102 holds, so an old history replays
// as the success it was reported as.
const (
	SignalEventService = "signal"
	SignalOpSend       = "send"

	signalOutcomeAuthRequired   = "auth_required"
	signalOutcomeDeliveryFailed = "delivery_failed"
	signalOutcomeNotFound       = "not_found"
	// signalOutcomeNoStore is a send from an engine that has no signal store: nothing could have delivered it (cleat#4135).
	signalOutcomeNoStore = "no_signal_store"
)

// errSignalNoStoreInt is cleat_signal_workflow's code 5: the engine has no signal store, so the send went nowhere (cleat#4135). It is
// 0xFFFFFFFF_00000005 in the encoding errSignalDeliveryFailedInt and errSignalTargetNotFoundInt use (engine/memory.go), and it lives here
// and not beside them because tests/hostcalls cases and its guard cite engine/memory.go lines by number. TERMINAL, unlike 3: a later
// attempt on the same engine cannot succeed, because an engine that has no store never gains one. Only development and debugging
// engines (cleatctl replay and debug, embedded cleat run) and hand-built test engines are in that state; a worker always sets one.
const errSignalNoStoreInt int64 = -4294967291

// signalOutcomeCode is the call's result word for a recorded outcome. An outcome this build does not know is a failure and not a
// success: a history written by a newer engine that added one must not be replayed by this one as "delivered".
func signalOutcomeCode(outcome string) int64 {
	switch outcome {
	case "":
		return 0
	case signalOutcomeAuthRequired:
		return errSignalAuthRequiredInt
	case signalOutcomeNotFound:
		return errSignalTargetNotFoundInt
	case signalOutcomeNoStore:
		return errSignalNoStoreInt
	default:
		return errSignalDeliveryFailedInt
	}
}

// signalSendOutcomeCode reads a replayed signal_received event as the result of a send. An event with no Op is a delivery, or a send
// recorded before cleat#4102, and is the success it always replayed as.
func signalSendOutcomeCode(rec EventRecord) int64 {
	if rec.Service != SignalEventService || rec.Op != SignalOpSend {
		return 0
	}
	return signalOutcomeCode(rec.Response)
}

// deliverSignal hands the signal to the store and classifies what came back. The error text is logged and not recorded: the event
// carries a CLASS, which is all a guest can act on and all that is safe to put in a history an admin can read.
func (s *execSession) deliverSignal(ctx context.Context, targetRunID, signalName, payload string) string {
	store := s.engine.signalStore
	if store == nil {
		// There is nowhere to deliver to, and this used to report success (cleat#4135), so a development run could not tell that its signal went
		// nowhere. Only a FRESH send reaches here: a recorded one replays through Decode and never asks the store, so a replay of a history that
		// holds a send is unchanged. The code is terminal (errSignalNoStoreInt).
		s.engine.log().WarnContext(ctx, "deliver_signal: the engine has no signal store, so the signal was not delivered", "workflow_id", s.workflowID, "tenant_id", s.tenantID)
		return signalOutcomeNoStore
	}
	// A send from a run is keyed by where it sits in that run (signalSendKey), so the replay of a send whose delivery committed and whose event did not is
	// absorbed by the store and not delivered a second time (cleat#4136). A session with no run id (a test engine) has nothing to key on, and a store that
	// cannot absorb a duplicate has nowhere to put the key: both send as they did, at-least-once.
	key := ""
	if _, ok := store.(SignalIdempotencyStore); ok && s.workflowID != "" {
		key = signalSendKey(s.workflowID, s.guestStepAt(s.stepCount), targetRunID, signalName)
	}
	// A run-to-run delivery records the sending run as the caller (docs/design/attested-actor.md, row 4). The store's WithCaller method is the same body as
	// DeliverSignal (the caller is the only difference) and takes the same key, so the outcome classification below is unchanged. A store without the interface, and a session with no
	// run id (a test engine), fall back to a call that records no caller. A duplicate (Replay) is a nil error: the original send succeeded, and that is what the guest is told.
	var err error
	if cs, ok := store.(CallerRecordingStore); ok && s.workflowID != "" {
		_, err = cs.DeliverSignalReceiptWithCaller(ctx, targetRunID, signalName, payload, key, Caller{Subject: "workflow:" + s.workflowID}.Document())
	} else if key != "" {
		_, err = store.(SignalIdempotencyStore).DeliverSignalIdempotent(ctx, targetRunID, signalName, payload, key)
	} else {
		err = store.DeliverSignal(ctx, targetRunID, signalName, payload)
	}
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrWorkflowNotFound):
		// The same outcome for a target that does not exist and one under another tenant (cleat#2218, cleat#2227): the store already
		// returns one error for both, and this keeps it one outcome. Do not log the target's existence either way.
		s.engine.log().WarnContext(ctx, "deliver_signal: target not found", "workflow_id", s.workflowID, "tenant_id", s.tenantID)
		return signalOutcomeNotFound
	case errors.Is(err, ErrWorkflowNotOpen):
		// A target that has SETTLED (cleat#4340): nothing will ever read a signal sent to it, so it is terminal for the sender like a missing one. It reports the existing not-found outcome and not a
		// new one because a new class is a change to the ABI (ABI.md §2.16) and to whatever reads the codes by name, and this one reads as terminal to a guest already; the log line says which it was.
		s.engine.log().WarnContext(ctx, "deliver_signal: target is no longer open", "workflow_id", s.workflowID, "tenant_id", s.tenantID, "error", err)
		return signalOutcomeNotFound
	default:
		s.engine.log().ErrorContext(ctx, "deliver_signal failed", "workflow_id", s.workflowID, "tenant_id", s.tenantID, "error", err)
		return signalOutcomeDeliveryFailed
	}
}

// SignalWorkflow sends a signal to another workflow.
//
// ORDER IS THE CONTRACT. The signal is delivered FIRST and its outcome recorded after, which is the opposite of what this did until
// cleat#4102, and the difference is who loses. Recording first (the old order) meant a store error AND a crash between the two
// steps both lost the signal for good: the event said it was sent, replay returns what the event says, and nothing ever tried
// again. Delivering first means a crash between the two re-delivers on replay, which would be a DUPLICATE and not a loss.
//
// EFFECTIVELY-ONCE on a store that implements SignalIdempotencyStore (every real store does), at-least-once otherwise (cleat#4136). The
// delivery carries signalSendKey, so the replay finds the key the first delivery claimed in the same transaction as the signal and is
// absorbed; the guest is told the send succeeded, which it did. The key is kept for the store's idempotency TTL (720 hours by default),
// so a replay after that and after the sweep that deletes expired keys delivers again; see ABI.md §2.16. A store without the
// interface, and a session with no run id, deliver at-least-once, the stance consumeDelivered takes for the await side.
//
// The outcome is recorded whatever it was, and replay returns the recorded one. Not recording a failure would let the guest see an
// error live, handle it, and carry on, while replay found no event at this step, re-ran the delivery, possibly succeeded, and
// diverged from the history the guest's later events were recorded against.
func (s *execSession) SignalWorkflow(ctx context.Context, m api.Module, targetRunID, signalName, payload string) int64 {
	return s.step(ctx, m, &signalWorkflowStep, stepArgs{s1: targetRunID, s2: signalName, s3: payload})
}

// signalWorkflowStep is SignalWorkflow as a step (cleat#4152, G1b). A fresh signal_workflow is new work: it delivers a signal to another
// workflow, which can wake it and start a run, so the dispatcher refuses it in a defer segment's body, after a refused event write and on
// shutdown, as the call did by hand.
//
// IDENTITY IS NEW. The old replay consumed whatever signal_received record sat at the step, so a send to another target, or of another
// signal, replayed as the send the history recorded and the guest was told it had been delivered. A send now names the target and the
// signal, and a record that names others is a divergence (the target only where the record has one: see the Identity below). A record WITHOUT the cleat#4102 discriminator (Service/Op) is a delivery, or a
// send recorded before that change, and is accepted unchecked, as the promise settlements accept theirs.
var signalWorkflowStep = stepSpec{
	Name:               "signal_workflow",
	NoDivergenceDetail: "it had no divergence message of its own before it moved: no removed message was found for it; " + divergenceSweepNote,
	Result:             layoutSimple,
	Effect:             effectEffect,
	Records:            recordsOne,
	Want:               EventTypeSignalReceived,
	Identity: func(a stepArgs, rec *EventRecord) string {
		if rec.Service != SignalEventService || rec.Op != SignalOpSend {
			return ""
		}
		// The TARGET is compared only when the record carries one. Compaction kept a signal send's name and not its RunID
		// until cleat#4231 (extractCompactionStateFrom now copies RunID too), so a history an older build compacted
		// reads "" there, and comparing it would report a divergence on every replay of a compacted send
		// (TestACompactedHistoryReplaysTheCallsThatCheckAnIdentity measured exactly that, res=0x1 step=0, before this condition). The cost is
		// that on such a history only the signal NAME is checked.
		if rec.SignalName != a.s2 || (rec.RunID != "" && rec.RunID != a.s1) {
			return fmt.Sprintf("signal %q to %q, recorded %q to %q", a.s2, a.s1, rec.SignalName, rec.RunID)
		}
		return ""
	},
	Decode: func(c *stepCtx, rec *EventRecord) int64 { return signalSendOutcomeCode(*rec) },
	Fresh: func(c *stepCtx) int64 {
		s, ctx, targetRunID, signalName, payload := c.s, c.ctx, c.args.s1, c.args.s2, c.args.s3

		outcome := ""
		refused := false
		// Check signal authorization before delivering.
		if s.engine.requireSignalAuth && s.engine.signalAuthCheck != nil {
			if err := s.engine.signalAuthCheck(ctx, targetRunID, s.defName); err != nil {
				s.engine.log().ErrorContext(ctx, "signal_auth failed", "workflow_id", s.workflowID, "tenant_id", s.tenantID, "error", err)
				outcome = signalOutcomeAuthRequired
				refused = true
			}
		}
		if !refused {
			outcome = s.deliverSignal(ctx, targetRunID, signalName, payload)
		}

		// Delivered FIRST, recorded after: see the contract above SignalWorkflow. The spec records through c.Record where the call did.
		c.Record(EventRecord{
			Step:          s.stepCount,
			EventType:     EventTypeSignalReceived,
			Service:       SignalEventService,
			Op:            SignalOpSend,
			Response:      outcome,
			SignalName:    signalName,
			SignalPayload: payload,
			RunID:         targetRunID,
		})
		return signalOutcomeCode(outcome)
	},
}

func init() { registerStepSpec(&signalWorkflowStep) }

// consumeDelivered removes a delivery from this workflow's queue, after the
// signal_received event recording it is durable.
//
// The ORDER is the whole point, and it is the difference between at-least-once
// and at-most-once delivery.
//
// recordEvent persists synchronously (engine/lifecycle.go, "Persist immediately
// so events survive worker crashes"), so by the time this is called the fact
// that the workflow received this payload is on disk. A crash here therefore
// leaves the row present and the event recorded: replay reads the payload out
// of history positionally and never re-polls, so the stale row is at worst
// handed to a LATER await of the same name -- a duplicate. Consuming first and
// crashing before the event was durable would instead lose the signal outright,
// with no record anywhere that it ever arrived.
//
// A failure to consume is logged and swallowed for the same reason. The
// workflow has already been told it received the signal, and there is no
// unwinding that; returning an error here would fail a run that succeeded.
func (s *execSession) consumeDelivered(ctx context.Context, name string, d SignalDelivery) {
	s.consumeDeliveredFrom(ctx, s.engine.workflowID, name, d)
}

func (s *execSession) consumeDeliveredFrom(ctx context.Context, workflowID, name string, d SignalDelivery) {
	if s.engine.signalStore == nil {
		return
	}
	if err := s.engine.signalStore.ConsumeSignal(ctx, workflowID, d.ID); err != nil {
		s.engine.log().ErrorContext(ctx, "consume_signal failed; the delivery may be handed out again",
			"workflow_id", workflowID, "tenant_id", s.tenantID, "signal_name", name, "signal_id", d.ID, "error", err)
	}
}

// firstNonZero returns the first non-zero errCode, or 0.
//
// For host calls that write two values into two guest buffers: either can
// overflow, and the call has failed if either did.
func firstNonZero(codes ...byte) byte {
	for _, c := range codes {
		if c != 0 {
			return c
		}
	}
	return 0
}
