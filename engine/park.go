package engine

import (
	"context"
	"fmt"
	"maps"
	"time"
)

// A wait that cannot be answered yet either SUSPENDS (the run leaves the worker and a later claim replays it) or PARKS (the run stays where it is
// and a wake source resumes it). parkOrSuspend is where that choice is made, and it is the only place a wait sets suspendErr once the waits have
// moved onto it (cleat#4152, W2b; the design is docs/design/replay-step-dispatcher.md, the parking mechanism is WS-cleat-2's).
//
// In this change the choice is always SUSPEND: there is no wake source in production, so every call returns parkRefused after setting exactly the
// suspension the call site used to set inline, and a characterization table (a_sleep_behaves_as_recorded_before_the_park_helper_test.go) shows
// the first caller, DurableSleep, behaves as it did. What this adds is the shape the parking work builds against, with a seam to test it: the
// engine's wakeSource field, which only tests assign until the real one exists.

// wakeKind says what a parked wait is waiting FOR. The values are the label set the parking metrics use, and String() is what they read, so there
// is one name for each and not a second free-text one that could disagree. The zero value is not a kind: a request that forgets to set one is
// invalid and suspends.
type wakeKind int

const (
	wakeTimer wakeKind = iota + 1
	wakeSignal
	wakePromise
	wakeChild
	wakeUpdate
)

func (k wakeKind) String() string {
	switch k {
	case wakeTimer:
		return "sleep"
	case wakeSignal:
		return "signals"
	case wakePromise:
		return "promise"
	case wakeChild:
		return "child"
	case wakeUpdate:
		return "update"
	}
	return fmt.Sprintf("wakeKind(%d)", int(k))
}

// parkOutcome is what a wait learns. The zero value is the safe one: a caller that does not look still suspends.
type parkOutcome int

const (
	// parkRefused: the run was not parked. The suspension has been set; the caller returns its suspend result. Every call returns this today.
	parkRefused parkOutcome = iota
	// For a TIMER (wakeTimer) the outcome is advisory and the CLOCK decides: a caller completes only when the clock says the deadline has passed,
	// and an early wake suspends as a refusal would. A timer has no store to re-poll, and a sleep is served by the clock on replay.
	//
	// parkWoke: something may have changed. The caller RE-POLLS the live store through the same read a replay uses, and the poll may find nothing
	// (a wake for another wait, a batched check that saw another run's sequence move), in which case it parks again with the same deadline and an
	// updated Baseline. The wake carries no payload, so it cannot disagree with the store.
	parkWoke
	// parkDeadline: the deadline passed while parked. The caller takes its timed-out result.
	parkDeadline
	// parkWokeUpdate: the hold ended because a PENDING UPDATE, not the awaited signal, is waiting for a held signal wait that is also watching the update store
	// (parkRequest.RecheckUpdate, cleat#4750). The caller returns the same timed-out word a real expiry returns, so its own loop goes round, claims, and takes the
	// update through the check that runs at its next claim. It MUST NOT re-park on this outcome: the update is still pending, so a re-park would find it again on
	// the next recheck and re-admit the hold in a tight loop until the deadline. This outcome is the one that distinguishes "the store changed" from "the signal
	// arrived", and it is the reason it is not parkWoke.
	parkWokeUpdate
)

// parkRequest is everything a wake source needs to decide when to resume the run, and everything a refusal needs to suspend it.
type parkRequest struct {
	Kind wakeKind
	// Key names what is waited on: the promise id, the child id, the signal-name set. Empty for a timer.
	Key string
	// Baseline is RESERVED and unused in v1: every call passes 0. It was meant to carry what the call's last poll read, so that a wake source
	// could compare after registering and catch a change made in the lost-wakeup window; no store read exposes signal_seq or promise_seq to a call
	// (they are bumped on delivery and snapshotted at claim, in SQL only), and adding one on three dialects was not worth it. The window is closed
	// by ORDERING instead (WS-cleat-2, #4152): the wake source registers on the first Wait and answers parkWoke at once, and the call re-polls
	// through the same live read a replay uses, so anything delivered before the registration is found there. A kind that needs a compared value
	// (the child and update waits are still undecided: W3, W1) may use this field again; until then it is the zero it always was.
	Baseline int64
	// DeadlineMs is the absolute wake time in unix ms, 0 for none. A timer must have one.
	DeadlineMs int64
	// Reason and Until are the suspension a refusal sets, so that each call keeps its own message and wake time exactly as it had them inline.
	Reason string
	Until  time.Time
	// Recheck is, for a wait that a STORE WRITE wakes (wakeSignal or wakePromise), the read that finds the write: has what this call waits for arrived now? It is
	// signalRecheckFor (a delivery of any asked name) for a signal wait and promiseRecheckFor (GetPromise) for a promise, and for a promise a missing row reads "pending" on every
	// store, so an id that does not exist holds until its own deadline, bounded by the window. The resident set runs Recheck once straight after it admits the run, which closes
	// the window between the call's last read and the hold (a write committed in that window is found, not lost), and then every RecheckInterval INSIDE ONE hold. It must be PURE:
	// it must not consume, claim, record an event or advance a promise, because the call's own read after the wake does all of that. An error means "could not tell": the hold ends
	// as a refusal, the run suspends, and a later claim replays it and reads the store itself. A store-driven wait with no Recheck cannot be woken and is refused, never parked.
	// Nil for a timer.
	//
	// It is inside one hold and not a periodic woke because a return from Wait that is not a refusal restarts the run's limits segment (the wall-clock ceiling, the workflow deadline
	// and the fence): a source that returned woke every interval would restart them on every no-op wake and let a looping hold outlive its own ceiling.
	Recheck func(ctx context.Context) (found bool, err error)
	// RecheckUpdate is, for a signal wait that is a SLICE of a resumable WaitForEvent, the second read the same recheck runs when Recheck found no signal: is an
	// update for this workflow pending, and not one this execution already completed? cleat#4750. It ends the hold with parkWokeUpdate rather than parkWoke, because
	// the caller has to take the update on a LATER claim (its loop's check) and must not re-park on a row that is still there.
	//
	// Nil for a plain await_signals and for every wait that is not a resumable WaitForEvent's slice. Its cost is one store read per recheck, and it is a READ: it
	// must not consume, record an event or touch guest memory, because the claim that follows does all three. Like Recheck, an error means "could not tell" and
	// ends the hold as a refusal rather than reading as "no update".
	RecheckUpdate func(ctx context.Context) (found bool, err error)

	// MemoryBytes is the guest's linear-memory size in bytes when this wait's host call was entered (cleat#4426), or 0 when it was not read. It is set only by the five
	// core-module wait wrappers on wasmtime (contextWithGuestMemoryBytes), never by a component dispatcher or by wazero, so a non-zero value also says "this run is a core
	// module", decided by its bytes and not by its declared language. parkOrSuspend fills it from the host call's context; call sites do not set it. Wasm memory never
	// shrinks, so it is the high-water mark up to this park. A held guest is blocked inside the host call and cannot grow while held; each later park builds a new request
	// and reads the size again. Only the memory exported as "memory" is read, and a core module with a second memory reads as 0 here, so it is charged the language table's figure instead.
	MemoryBytes uint64
}

type guestMemoryBytesKey struct{}

// contextWithGuestMemoryBytes records the guest's linear-memory size for parkOrSuspend. Call it ONLY from a core-module wait wrapper
// (TestOnlyTheCoreModuleWaitsCarryTheGuestMemorySize): a component dispatcher's buffer is scratch, and its size must never be charged as the guest's memory.
func contextWithGuestMemoryBytes(ctx context.Context, n uint64) context.Context {
	return context.WithValue(ctx, guestMemoryBytesKey{}, n)
}

// guestMemoryBytesFrom returns the size recorded by contextWithGuestMemoryBytes, or 0 when none was.
func guestMemoryBytesFrom(ctx context.Context) uint64 {
	n, _ := ctx.Value(guestMemoryBytesKey{}).(uint64)
	return n
}

func (r parkRequest) validate() error {
	switch {
	case r.Kind < wakeTimer || r.Kind > wakeUpdate:
		return fmt.Errorf("park request has no valid kind (%d)", int(r.Kind))
	case r.DeadlineMs < 0:
		return fmt.Errorf("park request for %s has a negative deadline (%d)", r.Kind, r.DeadlineMs)
	case r.Kind == wakeTimer && r.DeadlineMs == 0:
		return fmt.Errorf("a %s park request must carry its deadline", r.Kind)
	}
	return nil
}

// wakeSource resumes parked runs. There is none in production yet; the engine's wakeSource field is nil, which means every wait suspends.
type wakeSource interface {
	// Wait blocks until the run should be resumed or its deadline passes, registering BEFORE it compares req.Baseline against the live value, so a
	// change made between the caller's poll and this registration is seen and not lost. Anything other than parkWoke or parkDeadline suspends.
	Wait(ctx context.Context, req parkRequest) parkOutcome
}

// canPark reports whether this session may hold a run in memory instead of suspending it. A refusal is always safe, so this is deliberately the
// conservative reading of "is the worker free to keep waiting here":
//   - not in a defer segment, not after a failed event write, not on a worker that is shutting down: exactly stopBeforeNewWork, so there is one
//     list of those and not a second that could drift from it;
//   - not while draining a segment's defers, because that run is already stopping;
//   - not mid-history. A wait that reaches the END of history is at the frontier and may park, and that includes a sleep, which records nothing
//     and so never calls exitReplay: after a wake, the sleep is the call that reaches the frontier while isReplay is still true.
func (s *execSession) canPark() bool {
	if s.engine == nil || s.engine.wakeSource == nil {
		return false
	}
	if s.stopBeforeNewWork() || s.inDeferDrain {
		return false
	}
	if s.isReplay && s.stepCount < len(s.history) {
		return false
	}
	return true
}

// parkOrSuspend is the one place a wait decides between parking and suspending. It returns parkRefused after setting the suspension from req, or
// parkWoke / parkDeadline from the wake source when the run was parked and has been resumed.
//
// An invalid request suspends anyway and is noted in parkViolations: suspending is the safe failure, and a caller that built a bad request has
// still waited.
func (s *execSession) parkOrSuspend(ctx context.Context, req parkRequest) parkOutcome {
	if err := req.validate(); err != nil {
		s.parkViolations = append(s.parkViolations, err.Error())
		return s.suspendFor(req)
	}
	if s.canPark() {
		// cleat#4426: the size comes from the HOST-CALL ctx, not waitCtx below, which is s.execCtx and does not carry it. req is a by-value copy, so nothing reaches suspendFor.
		if req.MemoryBytes == 0 {
			req.MemoryBytes = guestMemoryBytesFrom(ctx)
		}
		// The EXECUTION's context when the session has one, not the host call's: the latter is context.Background() on every wasmtime path, so waiting
		// on it would hold a run through its own ceiling, a cancel and a terminate (execSession.execCtx).
		waitCtx := ctx
		if s.execCtx != nil {
			waitCtx = s.execCtx
		}
		// Everything a suspension would have written that a hold would not, written BEFORE the hold, or the hold is refused and the run suspends (which writes it).
		if !s.publishForHold(waitCtx) {
			return s.suspendFor(req)
		}
		// cleat#4275: say in the store that this run is held, so its holder's death is noticed at the held window. LAST before the hold, so a refusal above leaves no marker; an error
		// refuses the hold (the run suspends, which is the ordinary path). clearHeld below is its other half.
		if s.engine.markHeld != nil {
			if err := s.engine.markHeld(waitCtx); err != nil {
				s.holdPublishFailures = append(s.holdPublishFailures, "marking the run held failed: "+err.Error())
				return s.suspendFor(req)
			}
		}
		switch out := s.engine.wakeSource.Wait(waitCtx, req); out {
		case parkWoke, parkWokeUpdate, parkDeadline:
			// This is the one place a held run returns to its guest, so it is the one place the claim is revalidated, and no wake source (the timer now, a
			// signal later) can skip it. The store learned of a terminate, a cancel or a reclaim when it happened; this worker would learn of it at its next
			// heartbeat, which may be after the timer fires. A suspended run could not act in that interval, because there would be no claim for it to win, so a
			// held one must not either. Lost, and unknown (the store could not be asked), both suspend: suspending is always safe, and a wrong guess costs one replay.
			// cleat#4275: the marker is cleared BEFORE the claim check, and a clear that fails suspends the run. That ordering is the safety argument of the fast reclaim: a run the guest is
			// about to resume is never marked, so it is never reclaimed at the held window while it executes. A clear refused because the claim moved is the same loss the check reports.
			if clear := s.engine.clearHeld; clear != nil {
				if err := clear(waitCtx); err != nil {
					s.claimCheckFailures = append(s.claimCheckFailures, "clearing the held marker failed: "+err.Error())
					return s.suspendFor(req)
				}
			}
			if check := s.engine.claimCheck; check != nil {
				if err := check(waitCtx); err != nil {
					s.claimCheckFailures = append(s.claimCheckFailures, err.Error())
					return s.suspendFor(req)
				}
			}
			return out
		}
	}
	return s.suspendFor(req)
}

// publishForHold writes, before a run is held, what only a SUSPENSION would otherwise have written, and reports whether the hold may go ahead. A run that is held through a wait does
// not return to the worker, and the worker persists a segment's state only when its execution returns (FinalizeWorkflowSegment, at a suspension or the end), so anything the guest
// set before the wait would be invisible to every client for the whole hold: the AI agent platform scenario's approval wait polls with 2 s sleeps, each held, and the status it sets
// once before the first poll was never visible (cleat#4162).
//
// What a suspension carries, read from the suspending return in Execute: the events recorded this segment, the guest's query state, and its defer table. The events are already
// written step by step unless the engine runs with noPerStepFlush; the defer table is rebuilt from events on a replay; that leaves query state, which is published here, and the
// unflushed events, which are NOT flushed here but REFUSE the hold. Flushing them would write them twice (once now, once by the finalize that appends the segment's events), and I
// would have to show that idempotent on three dialects; a refusal costs one replay and is the cheap error direction. The structural guard
// (TestEverythingASuspensionCarriesIsPublishedAtAHold) ties this function to that return statement, so a field added there must be handled here or exempted with a reason.
//
// Any failure refuses: a refusal is always safe, because the suspension that follows writes it all.
func (s *execSession) publishForHold(ctx context.Context) bool {
	if s.engine != nil && s.engine.noPerStepFlush && len(s.unflushed) > 0 {
		s.holdPublishFailures = append(s.holdPublishFailures, fmt.Sprintf("%d event(s) are unflushed (per-step flush is off), and a hold would keep them in memory across the wait", len(s.unflushed)))
		return false
	}
	if len(s.queryState) == 0 || maps.Equal(s.queryState, s.publishedQueryState) {
		return true
	}
	if s.engine == nil || s.engine.publishState == nil {
		s.holdPublishFailures = append(s.holdPublishFailures, "the run has query state and this handle cannot publish it")
		return false
	}
	// A copy: the guest keeps writing to s.queryState, and the next admission compares against exactly what was written.
	snapshot := maps.Clone(s.queryState)
	if err := s.engine.publishState(ctx, snapshot); err != nil {
		s.holdPublishFailures = append(s.holdPublishFailures, "publishing the query state failed: "+err.Error())
		return false
	}
	s.publishedQueryState = snapshot
	return true
}

// suspendFor is the suspension a refused wait sets.
func (s *execSession) suspendFor(req parkRequest) parkOutcome {
	s.suspendErr = &SuspendError{Reason: req.Reason, Until: req.Until}
	return parkRefused
}
