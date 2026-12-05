package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/tetratelabs/wazero/api"
)

// Workflow updates: a request/reply call into a running workflow that can both
// change its state and return a value to the caller.
//
// # Why delivery is an event and not just a table read
//
// workflow_update_requests is the queue -- it gives arrival and crash
// survival. It does not give determinism. Replay re-executes the guest from
// the top and matches each host call against history[stepCount] in order, so
// for a handler that mutates workflow state to be reproduced, the delivery has
// to happen at the same PROGRAM POSITION on every run. That is what
// EventTypeUpdateReceived records.
//
// The constraint is hard rather than stylistic: recordEvent APPENDS
// (`s.history = append(s.history, rec)`), so an event can only ever land at the
// frontier. There is no way to insert a delivery in the middle of an existing
// history, which is why an update cannot be dispatched at, say, handler
// registration time -- on every segment after the first, registration is
// replayed from deep inside history that is already written.
//
// So the guest polls at fixed program positions (the SDK does this before each
// suspension, and exposes DispatchUpdates for authors who want more), and:
//
//   - replaying: return history[stepCount] if it is an update_received, else
//     report nothing found. The table is NOT consulted -- a request that
//     arrived later must not be delivered at an earlier step.
//   - fresh: read the table, record update_received, return it.
//
// This is DurableAwaitSignals' shape, for the same reason.
//
// # The handler re-runs on every replay, and that is the point
//
// The durable facts are the handler's input and its output, not its
// execution. Re-running it is what rebuilds the state it mutated. Durable
// calls the handler itself makes append between the received and completed
// events and replay in order like any others.

// updateDelivery is the JSON envelope cleat_poll_update writes into the guest's
// buffer. One buffer rather than three out-params: three lengths plus a found
// flag do not fit an i64 result alongside each other, and every SDK already has
// a JSON decoder because the ABI is JSON-carrying throughout.
type updateDelivery struct {
	Name    string `json:"name"`
	Payload string `json:"payload"`
	// RequestID here is the composite KEY from updateRequestKey, not the
	// request_id COLUMN cleat#1416 added -- the two are different things
	// wearing one name, and this comment is the only place that says so.
	//
	// The key packs the update name, the row's request_id and the promise id
	// into one opaque string, because the guest hands back exactly what it was
	// given and the host needs all three to settle the request. No SDK parses
	// it; splitUpdateRequestKey is the only reader. Renaming the JSON field
	// would be an ABI change across five SDKs for a clarification, which is why
	// this is a comment.
	RequestID string `json:"request_id"`
	// Caller is who sent this update, as the JSON document the history event
	// carries (cleat#4514). It is RAW JSON embedded verbatim, not a string:
	// history stores the document's TEXT (engine/types.go, EventRecord.Caller)
	// and a guest reads the object here without unquoting it twice.
	//
	// LAST, deliberately. The Rust SDK finds a field by searching the envelope
	// text for `"<key>":` (crates/cleat-sdk/src/updates.rs, json_string_field),
	// so a caller document that itself contains `"name":` or `"request_id":`
	// could only be read as those fields if it came first.
	//
	// Absent when the update has no caller, so such an update's envelope is
	// byte-identical to the one this host wrote before the field existed.
	Caller json.RawMessage `json:"caller,omitempty"`
}

// DurablePollUpdate delivers the next pending update request, or reports that
// there is none.
//
// The result is packed like PollSignal's: bytes written in the high 32 bits,
// flags in the low 32, with 0x0100 meaning found. A guest that gets found=false
// must not call DurableCompleteUpdate.
func (s *execSession) DurablePollUpdate(ctx context.Context, m api.Module, outPtr, outMaxLen uint32) int64 {
	return s.step(ctx, m, &pollUpdateStep, stepArgs{outPtr: outPtr, outMaxLen: outMaxLen})
}

// pollUpdateStep is DurablePollUpdate as a step (cleat#4152, W1), and it carries three things the old code did that a naive move would change:
//
//   - A record that is ANOTHER call's at this step means no update was delivered here on the original run: it answers "nothing found" WITHOUT consuming the record and
//     WITHOUT leaving replay (ForeignFirst, which a single-record step may now use). The guest polls at every suspension and most polls find nothing, so a divergence, or
//     leaving replay, at the first one would be wrong.
//   - With no update store it answers 0 BEFORE any refusal, so the refusal (Refuse) and the after-suspension answer (AfterSuspend) both ask for a store first: a poll
//     with nothing to poll is not newly refused by a move.
//   - It records ONLY when it finds a request; every other path answers 0 and records nothing (RecordsNothing), which is what lets a guest that polls on every wake not
//     grow its history.
//
// It has no identity: a poll names nothing, it asks for whatever is next, so there is no field a replay could compare.
// The three paths on which poll_update records nothing, each named once and used both where Fresh announces it (c.RecordsNothing) and in RecordsNothingOn, so the
// reason a path gives and the reason the spec lists cannot differ by a character (the dispatcher accepts only an exact match).
const (
	pollNothingNoStore    = "no update store: nothing to poll"
	pollNothingUnreadable = "the pending requests could not be read: the guest is told nothing was found"
	pollNothingPending    = "no update is pending"
)

var pollUpdateStep = stepSpec{
	Name:    "poll_update",
	Result:  layoutSimple,
	Effect:  effectEffect,
	Records: recordsOne,
	Want:    EventTypeUpdateReceived,
	// A poll records an update_received only when it finds one: with no store, with a store it cannot read, and with nothing pending it answers and records nothing.
	RecordsNothingOn:   []string{pollNothingNoStore, pollNothingUnreadable, pollNothingPending},
	NoIdentity:         "a poll names nothing: it asks for whatever update is next, so there is no field to compare",
	NoDivergenceDetail: "it had no divergence message: a record of another type at its step was answered with nothing found, WITHOUT advancing and WITHOUT leaving replay, so there was never a message to lose; " + divergenceSweepNote,
	// A fresh delivery is new work: it runs guest code that can start calls, children and timers. A defer segment exists to run a terminated workflow's cleanup, not to
	// service new requests (the same reasoning as DurableAwaitSignals and IMPROVEMENT-PLAN 3.84). Not asked when there is no store: that answered 0 first.
	Refuse: func(s *execSession) bool { return s.engine.updateStore != nil && s.stopBeforeNewWork() },
	AfterSuspend: func(c *stepCtx) int64 {
		if c.s.engine.updateStore == nil {
			return 0
		}
		return callSuspendSentinel
	},
	ForeignFirst: func(stepArgs) (int64, bool) { return 0, true },
	// A wait that suspended the run is the last row of history and an update arrived during it: deliver across that row (cleat#4511, an_update_interrupts_a_wait.go).
	OverWait: pollOverWait,
	Decode: func(c *stepCtx, rec *EventRecord) int64 {
		// Every replayed delivery opens its update, as the original run's did (cleat#4511, noteDelivered).
		c.s.noteDelivered(rec.UpdateRequestID)
		// A replayed delivery that interrupted a wait: rebuild the deadline its wait carried, which the original run noted when it recorded this record.
		if c.overWait != nil {
			c.s.noteInterruptedWait(c.overWait, rec.UpdateRequestID)
		}
		return c.s.writeUpdateDelivery(c.ctx, c.m, c.args.outPtr, c.args.outMaxLen, updateDelivery{
			Name:      rec.UpdateHandlerName,
			Payload:   rec.UpdatePayload,
			RequestID: rec.UpdateRequestID,
			// From the EVENT, never the request row (design row 8): the row may
			// have been edited or settled since, and a replay must hand the guest
			// what the original run's guest saw.
			Caller: c.s.callerField(c.ctx, rec.Caller),
		})
	},
	Fresh: func(c *stepCtx) int64 {
		s, ctx := c.s, c.ctx
		if s.engine.updateStore == nil {
			c.RecordsNothing(pollNothingNoStore)
			return 0
		}
		// A delivery across a wait (OverWait) has already read the store, and delivers from that read: a second one could answer differently.
		pending := c.pending
		if c.overWait == nil {
			if d := s.waitInterrupt; d != nil && d.step == s.stepCount {
				// Check F decided at this step (cleat#4539, wait_for_event_interrupt.go): deliver from its read. A second read could come back empty or fail, record
				// nothing, and leave the next claim at the step F's replay reads, which would then diverge.
				s.waitInterrupt = nil
				pending = d.pending
			} else {
				var err error
				pending, err = s.engine.updateStore.GetPendingUpdateRequests(ctx, s.engine.workflowID)
				if err != nil {
					s.engine.log().ErrorContext(ctx, "poll_update: reading pending update requests",
						"workflow_id", s.engine.workflowID, "error", err)
					c.RecordsNothing(pollNothingUnreadable)
					return 0
				}
			}
		}
		if len(pending) == 0 {
			c.RecordsNothing(pollNothingPending)
			return 0
		}
		// A request this execution has already completed is never offered again, whatever the store holds (cleat#4611).
		pending = s.withoutCompletedHere(pending)
		if len(pending) == 0 {
			c.RecordsNothing(pollNothingPending)
			return 0
		}
		upd := pending[0]

		// Record BEFORE the guest runs the handler, and before anything settles.
		// A crash after this point leaves the event in history and the row still
		// pending, so the next replay finds the delivery here and never re-reads
		// the table -- at-least-once delivery with idempotent replay. Recording
		// after would lose the update entirely on a crash, and the caller would
		// wait forever on a promise nothing settles.
		c.Record(EventRecord{
			Step:              s.stepCount,
			EventType:         EventTypeUpdateReceived,
			UpdateHandlerName: upd.UpdateName,
			UpdatePayload:     upd.Payload,
			UpdateRequestID:   updateRequestKey(upd),
			// The caller recorded on the request row at admission (cleat#4514), copied onto the event BEFORE the handler runs and before the row is
			// settled, so a replay reads it from history. Left exactly as the row gives it: "" writes no key, so the event keeps the checksum it had
			// before this field existed.
			Caller: upd.Caller,
			// Marked when this delivery crossed the wait row the run had suspended in, so a replay can tell it from a poll that found an update after a wait
			// that timed out (cleat#4511).
			UpdateInterruptsWait: c.overWait != nil,
		})
		s.noteDelivered(updateRequestKey(upd))
		if c.overWait != nil {
			s.noteInterruptedWait(c.overWait, updateRequestKey(upd))
		}

		return s.writeUpdateDelivery(ctx, c.m, c.args.outPtr, c.args.outMaxLen, updateDelivery{
			Name:      upd.UpdateName,
			Payload:   upd.Payload,
			RequestID: updateRequestKey(upd),
			// The same text recorded on the event just above (cleat#4514), so a
			// replay and the original run carry the same value.
			Caller: s.callerField(ctx, upd.Caller),
		})
	},
}

func init() { registerStepSpec(&pollUpdateStep) }

// DurableCompleteUpdate records the handler's outcome and settles the caller's
// promise.
//
// errMsg being non-empty is what distinguishes a rejection from a result; a
// handler that returns an empty string and no error completes successfully with
// an empty result, which is a legitimate outcome and not a missing one.
func (s *execSession) DurableCompleteUpdate(ctx context.Context, m api.Module, requestID, result, errMsg string) int64 {
	// The first wait after this completion may take the deadline of the wait this update interrupted (cleat#4511, waitCarry). Released here, on a replay as on the
	// original run, because this call is on both.
	s.releaseWaitCarry(requestID)
	return s.step(ctx, m, &completeUpdateStep, stepArgs{s1: requestID, s2: result, s3: errMsg})
}

// completeUpdateStep is DurableCompleteUpdate as a step. It refuses like any call that starts new work (stopBeforeNewWork) and answers the stop word after a suspension, as
// the old code did. A fresh completion records update_completed and settles the caller's promise only once that record is durable (cleat#4662): the outcome used to be settled
// whatever the write did, so a caller could be told "resolved" for a completion the history did not hold. A write that failed stops this execution instead, and whatever persists
// the event settles it from the record on the replay (settleReplayedCompletion, through Reinvoke). Decode touches nothing, which is what the dispatcher requires of it, and answers 0
// for a completion nothing re-invokes. Re-settling a promise from a replay was once said to report not-found (#818); it REWROTE the promise
// (TestAReplayedUpdateCompletionDoesNotRewriteItsPromise measures it), and since cleat#4662 it changes nothing (the promise UPDATEs carry `status = 'pending'`). A result that is
// not a JSON document is recorded as the failure it is, and a settle that fails FAILS the update with the store's reason instead of leaving it pending (writeUpdateOutcome,
// cleat#4611); a store that is missing answers success, as it always did.
var completeUpdateStep = stepSpec{
	Name:    "complete_update",
	Result:  layoutSimple,
	Effect:  effectEffect,
	Records: recordsOne,
	Want:    EventTypeUpdateCompleted,
	// Two paths record nothing (completeUpdateNothingReplayed, below, is the second). Fence lost: the run's claim moved to another worker while its state was being published, so this execution settles nothing and is stopped; the new
	// owner replays the request (cleat#4546).
	RecordsNothingOn:   []string{completeUpdateNothingFenceLost, completeUpdateNothingReplayed},
	NoIdentity:         "the old code consumed any update_completed record at the step without comparing the request id; comparing it is a tightening, and a separate ruling (cleat#4152 W1)",
	NoDivergenceDetail: "its old message was the shared one: the step and both event types; " + divergenceSweepNote,
	Decode:             func(*stepCtx, *EventRecord) int64 { return 0 },
	// A replayed completion settles its request from the record when the request is still pending (cleat#4662). Decode stays pure; the settle is Fresh's work, because Fresh is where
	// the dispatcher's refusals apply. A stopping or suspended session answers false and takes Decode, so a replay is never cut short by a refusal. The record is stashed on the
	// session, not on the step context, so the dispatcher is not touched.
	Reinvoke: func(c *stepCtx, rec *EventRecord) bool {
		s := c.s
		if s.engine.updateStore == nil || s.stopBeforeNewWork() || s.suspendedAlready() {
			return false
		}
		cp := *rec
		s.reinvokedCompletion = &cp
		return true
	},
	Fresh: func(c *stepCtx) int64 {
		s, ctx := c.s, c.ctx
		if c.Reinvoking() {
			return s.settleReplayedCompletion(c)
		}
		requestID, result, errMsg := c.args.s1, c.args.s2, c.args.s3
		name, rowID, promiseID := splitUpdateRequestKey(requestID)
		if rowID == "" {
			// A key written before cleat#1416, replayed across the upgrade. The
			// migrations backfilled request_id from update_name, so the name
			// addresses exactly the row this key was written for.
			rowID = name
		}

		// A result that is not a JSON document fails the update HERE, with a message that names the rule, rather than reaching a store whose column refuses it in its own words
		// (PostgreSQL's jsonb, MySQL's and SQL Server's CHECK constraints each say it differently). The recorded outcome is the failed one, so a replay finds what the
		// original run found (cleat#4611).
		if errMsg == "" && result != "" && !json.Valid([]byte(result)) {
			errMsg = notJSONUpdateResult(result)
			result = ""
		}

		// The handler's published state is stored BEFORE the outcome is recorded and the promise settled, so a caller that sees the promise settle reads that state (cleat#4546).
		// It is before the record, not after, so that when it cannot be stored the outcome recorded is the failure that is settled: the history and the promise agree.
		if perr := s.publishQueryStateBeforeSettling(ctx); perr != nil {
			if errors.Is(perr, ErrFenceLost) {
				// Another worker owns the run now. Settling would answer a caller for a run this execution no longer holds, and the new owner replays the request.
				c.RecordsNothing(completeUpdateNothingFenceLost)
				s.suspendErr = &SuspendError{Reason: "fence lost while publishing the query state of an update's outcome", Until: time.Now().Add(eventWriteRetryAfter)}
				return callSuspendSentinel
			}
			s.engine.log().ErrorContext(ctx, "complete_update: publishing the run's query state before settling the update",
				"workflow_id", s.engine.workflowID, "update_name", name, "error", perr)
			errMsg = "the update ran but its outcome could not be stored: the run's published query state could not be updated and is still the previous one: " +
				truncateRunes(perr.Error(), maxUpdateReasonRunes)
			result = ""
		}

		persistence := c.Record(EventRecord{
			Step:              s.stepCount,
			EventType:         EventTypeUpdateCompleted,
			UpdateHandlerName: name,
			UpdateRequestID:   requestID,
			UpdateResponse:    result,
			UpdateError:       errMsg,
		})
		// Whatever the store does next, this execution does not offer this request to the guest again.
		s.noteCompletedHere(requestID)

		if s.engine.updateStore == nil {
			return 0
		}
		// eventNotAttempted settles, as the code always did: there is no database (nothing can become durable), or per-step flush is off (the operator chose segment-end durability for
		// every event, and a settle held for a segment end this step cannot observe would never come), and a replay never reaches here (Reinvoking returned above).
		//
		// The outcome used to be settled here whatever the write did, so a caller could be told "resolved" for a completion the history did not hold (cleat#4662). A write that failed
		// stops this execution instead: the event is in the session's history, the segment-end write persists it, and the replay settles the request from the record
		// (settleReplayedCompletion). A run that ends with the request still pending rejects it (the worker's terminal sweep, failStrandedUpdates).
		//
		// One exception: a run that is ending in a continue-as-new. The worker appends this session's new events, this one among them, in the transaction that ends the run and creates
		// the next, with no quota check, and nothing replays the old run afterwards, so a settle held here would never come. That path settles at once, as it always did.
		if persistence == eventFlushFailed && !s.suspendedForContinueAsNew() {
			// A refused write that is not a lost fence has already set the 5 s suspension operators alert on (stopAfterFailedEventWrite). This reason is set only when nothing else set one:
			// a lost fence (stopAfterFailedEventWrite is not called for it), or a quota refusal whose continuation did not arm. It is not a second, competing suspension.
			if s.suspendErr == nil {
				s.suspendErr = &SuspendError{Reason: "the completion of an update could not be written; it is settled once it is", Until: time.Now().Add(eventWriteRetryAfter)}
			}
			return callSuspendSentinel
		}
		return s.writeUpdateOutcome(ctx, name, rowID, promiseID, result, errMsg)
	},
}

// completeUpdateNothingReplayed is the reason complete_update records nothing when it settles a replayed completion.
const completeUpdateNothingReplayed = "a replayed completion settles its request from the record when the request is still pending; the event is already in history, so nothing is recorded"

// settleReplayedCompletion settles the request a replayed update_completed record names, when that request is still pending, from the RECORDED outcome (cleat#4662). It answers 0, which
// is what Decode answers, so the replayed guest sees what it always saw.
//
// Why a replay settles at all: the promise is settled only after the completion is durable, so a completion whose write failed and was persisted later (by the segment-end write) was
// never settled by the run that recorded it. Without this the request would stay pending and be delivered a second time. The settle is from the record and never from the replayed
// handler's answer (c.args): the handler may return something else on a replay, and the history is the truth. The record names the request, not the guest's argument: complete_update
// compares no identity (NoIdentity), so a record that belongs to another request settles the request IT names, and the guest's own request stays pending and is delivered or rejected
// later.
//
// A request that is no longer pending was settled by the original run: nothing is written. The pending set is read once per execution, and only a successful read is cached; a read
// that fails settles anyway, because the promise UPDATEs are guarded and a repeat is a no-op (ErrPromiseAlreadySettled, SettleUpdateOutcome). It is keyed by the request row id, not
// by updateRequestKey. A request settled here is dropped from the cached set, so a second completion of the same row in an old history does not settle it again.
//
// A settle that fails is logged and leaves the request pending; it is deliberately NOT writeUpdateOutcome, which would REJECT the caller's promise, contradicting a history that records
// the update as completed. The cost: a store that refuses the settle permanently refuses it again on every later replay, and the caller is not answered until the run ends, when the
// terminal sweep rejects the request. writeUpdateOutcome's reason for failing an update (a pending request is redelivered and its handler re-run in a loop, cleat#4611) does not apply,
// because this execution notes the request as completed.
//
// The query state is not published first, as the fresh path does: mid-replay the session's state is older than the state stored at the last segment end.
//
// The request is noted under BOTH its recorded key and the `u3:` key of its row, because withoutCompletedHere compares updateRequestKey, and a record written before cleat#1416 carries
// another form. The fresh path notes only the key the guest passed, which has the same mismatch for a legacy key; that is not changed here.
func (s *execSession) settleReplayedCompletion(c *stepCtx) int64 {
	rec := s.reinvokedCompletion
	s.reinvokedCompletion = nil
	c.RecordsNothing(completeUpdateNothingReplayed)
	if rec == nil {
		return 0
	}
	ctx := c.ctx
	name, rowID, promiseID := splitUpdateRequestKey(rec.UpdateRequestID)
	if rowID == "" {
		rowID = name
	}
	s.noteCompletedHere(rec.UpdateRequestID)
	s.noteCompletedHere(updateRequestKey(UpdateRequestInfo{UpdateName: name, RequestID: rowID, PromiseID: promiseID}))

	pending, ok := s.pendingRowIDs(ctx)
	if ok && !pending[rowID] {
		return 0
	}
	if err := s.settleUpdate(ctx, rowID, promiseID, rec.UpdateResponse, rec.UpdateError); err != nil {
		s.engine.log().ErrorContext(ctx, "complete_update: settling a replayed completion from its record",
			"workflow_id", s.engine.workflowID, "update_name", name, "promise_id", promiseID, "error", err)
		return 0
	}
	if ok {
		pending[rowID] = false
	}
	return 0
}

// pendingRowIDs is the set of request-row ids the store lists as pending, read once per execution. ok is false when the read failed, which is not cached.
func (s *execSession) pendingRowIDs(ctx context.Context) (map[string]bool, bool) {
	if s.pendingRowsLoaded {
		return s.pendingRowSet, true
	}
	list, err := s.engine.updateStore.GetPendingUpdateRequests(ctx, s.engine.workflowID)
	if err != nil {
		s.engine.log().ErrorContext(ctx, "complete_update: reading the pending update requests of a replayed completion",
			"workflow_id", s.engine.workflowID, "error", err)
		return nil, false
	}
	set := make(map[string]bool, len(list))
	for _, p := range list {
		set[p.RequestID] = true
	}
	s.pendingRowSet, s.pendingRowsLoaded = set, true
	return set, true
}

// completeUpdateNothingFenceLost is the reason complete_update records nothing when publishing the query state found the run's claim gone.
const completeUpdateNothingFenceLost = "the run's claim moved to another worker while its query state was being published: nothing is recorded or settled, and this execution stops"

// publishQueryStateBeforeSettling writes the session's query state to the store, WITHOUT ending the segment, when it differs from what this execution last wrote (cleat#4546).
//
// An update's promise is settled in the middle of a segment, but the state its handler published is stored when the segment ends, so a caller that read the run the moment its
// promise resolved read the previous state (measured: 10 of 10 reads with two updates in one wake, 6 of 10 with one). Publishing here, before the promise is settled, makes
// "the promise resolved" imply "the state its handler set is stored". Nothing is written when nothing changed since the last write, so an update whose handler sets no state
// costs nothing, and a run with no publisher (an engine embedded as a library) behaves as it always did.
//
// The write is retried on a transient store error exactly as the settling write is: the handler has already run and must not run again. A lost claim (ErrFenceLost) is
// returned as it is; the caller treats it as "settle nothing".
func (s *execSession) publishQueryStateBeforeSettling(ctx context.Context) error {
	if s.engine == nil || s.engine.publishState == nil || s.engine.updateStore == nil {
		return nil
	}
	s.mu.Lock()
	if len(s.queryState) == 0 || maps.Equal(s.queryState, s.publishedQueryState) {
		s.mu.Unlock()
		return nil
	}
	// A copy: the guest keeps writing to s.queryState, and the next comparison is against exactly what was written.
	snapshot := maps.Clone(s.queryState)
	s.mu.Unlock()
	if err := retryTransientStoreWrite(ctx, func() error { return s.engine.publishState(ctx, snapshot) }); err != nil {
		return err
	}
	s.publishedQueryState = snapshot
	return nil
}

// maxUpdateReasonRunes bounds the text of a failure message that quotes a result or a store's error.
const maxUpdateReasonRunes = 200

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// notJSONUpdateResult is the message a caller gets for a handler result that is not a JSON document. It names the rule and quotes what it got.
func notJSONUpdateResult(result string) string {
	return fmt.Sprintf("an update handler's result must be a JSON document; got %q", truncateRunes(result, maxUpdateReasonRunes))
}

// updateOutcomeBackoff are the waits between attempts to write an update's outcome: len+1 attempts. A transient store error (a deadlock, a serialization failure, a dropped
// connection) is retried on the WRITE, never on the handler, which has already run and must not run again (cleat#4611). A variable so the tests do not sleep.
var updateOutcomeBackoff = []time.Duration{25 * time.Millisecond, 100 * time.Millisecond}

// retryTransientStoreWrite runs write, and again after each backoff while it fails with an error isTransientStoreError recognises. Anything else is returned at once.
func retryTransientStoreWrite(ctx context.Context, write func() error) error {
	err := write()
	for _, wait := range updateOutcomeBackoff {
		if err == nil || !isTransientStoreError(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(wait):
		}
		err = write()
	}
	return err
}

// settleUpdate stores one outcome: the request row and the caller's promise. With a store that can (UpdateOutcomeStore) it is ONE transaction, so the two cannot disagree; with any
// other the row is written first, then the promise, each retried, and a promise that cannot be settled after the row was written leaves the two disagreeing (the caller reads the
// promise, so the failure below rejects it). A request with no promise has nobody waiting, so only the row is written.
func (s *execSession) settleUpdate(ctx context.Context, rowID, promiseID, result, errMsg string) error {
	st := s.engine.updateStore
	wf := s.engine.workflowID
	if o, ok := st.(UpdateOutcomeStore); ok {
		err := retryTransientStoreWrite(ctx, func() error { return o.SettleUpdateOutcome(ctx, wf, rowID, promiseID, result, errMsg) })
		if !errors.Is(err, errNoCombinedOutcome) {
			return err
		}
	}
	if err := retryTransientStoreWrite(ctx, func() error { return st.CompleteUpdateRequest(ctx, wf, rowID, result, errMsg) }); err != nil {
		return err
	}
	if promiseID == "" {
		return nil
	}
	err := retryTransientStoreWrite(ctx, func() error {
		if errMsg != "" {
			return st.RejectPromise(ctx, promiseID, errMsg)
		}
		// An empty result is an outcome, not a missing one (the update feature's own rule, pinned by TestAFailedUpdateRejectsRatherThanResolving): the request row takes it as NULL,
		// but a promise's result is a JSON column and cannot take "", which used to leave the caller's promise pending forever. The caller is answered with the JSON text null.
		return st.ResolvePromise(ctx, promiseID, promiseValueForResult(result))
	})
	// A promise that was settled already keeps its first outcome (cleat#4662), and a repeat of an update's settle (a replay that ran this step fresh) is not a failure of the
	// update: failing it would reject nothing (the promise is settled) and answer the guest 1. The combined store answers nil in this case for the same reason.
	if errors.Is(err, ErrPromiseAlreadySettled) {
		return nil
	}
	return err
}

// writeUpdateOutcome stores an update's outcome and settles the caller's promise, and answers the guest.
//
// A write that fails does NOT leave the update pending. The request stays pending in the store, the poll finds it again and runs its handler again, once per loop, with the caller
// never answered (cleat#4611, measured: about 88 handler runs a second on PostgreSQL for a handler that returned plain text, the promise pending throughout). So the update is FAILED
// instead, with the store's reason: the request completed with an error and the promise rejected, both text columns, so the second write cannot meet the constraint the first did.
// A transient store error is first retried (settleUpdate), so a deadlock does not reject an update whose handler succeeded.
//
// What the guest is told: 0 when the update was settled, as a result or as that failure (the outcome IS recorded, and a replay, which answers 0 for every recorded completion, matches
// the original run); a non-zero errCode only when even the failure could not be written, which is the store being down. A Python guest raises on a non-zero answer, so that run's
// segment fails and retries later, which is the right outcome for a store that is down.
func (s *execSession) writeUpdateOutcome(ctx context.Context, name, rowID, promiseID, result, errMsg string) int64 {
	log := s.engine.log()
	err := s.settleUpdate(ctx, rowID, promiseID, result, errMsg)
	if err == nil {
		return 0
	}
	log.ErrorContext(ctx, "complete_update: storing the outcome",
		"workflow_id", s.engine.workflowID, "update_name", name, "promise_id", promiseID, "error", err)

	failure := "the update ran but its outcome could not be stored: " + truncateRunes(err.Error(), maxUpdateReasonRunes)
	if ferr := s.settleUpdate(ctx, rowID, promiseID, "", failure); ferr != nil {
		log.ErrorContext(ctx, "complete_update: failing the update after its outcome could not be stored",
			"workflow_id", s.engine.workflowID, "update_name", name, "promise_id", promiseID, "error", ferr)
		return packSimpleResult(1)
	}
	return 0
}

// noteCompletedHere records that this execution completed the request, and withoutCompletedHere removes those from a poll's candidates.
func (s *execSession) noteCompletedHere(requestID string) {
	if s.completedUpdates == nil {
		s.completedUpdates = map[string]bool{}
	}
	s.completedUpdates[requestID] = true
}

func (s *execSession) withoutCompletedHere(pending []UpdateRequestInfo) []UpdateRequestInfo {
	if len(s.completedUpdates) == 0 {
		return pending
	}
	kept := make([]UpdateRequestInfo, 0, len(pending))
	for _, p := range pending {
		if s.completedUpdates[updateRequestKey(p)] {
			s.engine.log().WarnContext(context.Background(), "poll_update: a pending request this execution already completed is not offered again; its outcome was not stored",
				"workflow_id", s.engine.workflowID, "update_name", p.UpdateName, "request_id", p.RequestID)
			continue
		}
		kept = append(kept, p)
	}
	return kept
}

func init() { registerStepSpec(&completeUpdateStep) }

// callerField is the envelope's caller value for a stored caller document. ""
// and "null" (no caller) and a text that is not valid JSON all yield nil, which
// omits the key. The last case matters: Caller is an unvalidated string on
// UpdateRequestInfo and EventRecord, and json.Marshal of a json.RawMessage that
// is not valid JSON fails the WHOLE envelope -- writeUpdateDelivery would then
// log and return 0, the guest would be told "nothing found", and the update
// would never be delivered. Dropping a document we cannot embed keeps the
// delivery.
//
// It returns the same JSON VALUE the event carries, not necessarily the same
// bytes: encoding/json validates and compacts a Marshaler's output, so
// insignificant whitespace in the stored text is gone from the envelope.
//
// It does NOT check that the document is an object: the envelope carries what
// the event carries, and both SDK accessors report a non-object as "no caller"
// (cleat.UpdateCaller, cleat_sdk.host_calls.update_caller), so the two agree
// about "is there one" whatever reaches them.
func (s *execSession) callerField(ctx context.Context, text string) json.RawMessage {
	// TrimSpace so a stored ` null ` is no caller too, matching Python's
	// json.loads, which reads a JSON null as None whatever surrounds it.
	if text == "" || strings.TrimSpace(text) == "null" {
		return nil
	}
	if !json.Valid([]byte(text)) {
		if s.engine != nil {
			s.engine.log().WarnContext(ctx,
				"poll_update: dropping a caller document that is not valid JSON",
				"workflow_id", s.engine.workflowID, "caller_len", len(text))
		}
		return nil
	}
	return json.RawMessage(text)
}

func (s *execSession) writeUpdateDelivery(ctx context.Context, m api.Module, outPtr, outMaxLen uint32, d updateDelivery) int64 {
	b, err := json.Marshal(d)
	if err != nil {
		// Unreachable for three strings, but a silent truncation here would
		// hand the guest a half-written envelope it would then parse.
		s.engine.log().ErrorContext(ctx, "poll_update: encoding the delivery envelope",
			"workflow_id", s.engine.workflowID, "error", err)
		return 0
	}
	written, _ := s.writeResult(ctx, m, outPtr, string(b), outMaxLen)
	return int64(uint64(written)<<32 | uint64(updateFoundFlag))
}

// updateFoundFlag mirrors PollSignal's found bit so the two calls unpack the
// same way in every SDK.
const updateFoundFlag = uint32(0x0100)

// updateRequestKey identifies a request to the guest and back.
//
// workflow_update_requests has no single-column identifier the store exposes:
// CompleteUpdateRequest is keyed by (workflow_id, update_name) and the promise
// is keyed by promise_id, so the guest has to hand both back. They travel as
// one opaque string because the guest must not have to know the shape -- it
// receives this and returns it unchanged.
//
// # Length-prefixed, because there is no safe separator
//
// This joined the halves with a literal NUL until IMPROVEMENT-PLAN 3.247, and
// the key is recorded as UpdateRequestID on the update_received event, which
// store_events.go puts in `event_history.payload` -- JSONB on PostgreSQL. A NUL
// is legal in a JSON string and PostgreSQL refuses it anyway:
//
//	pq: unsupported Unicode escape sequence (22P05)
//
// so finalizing the segment failed for EVERY update that reached a dispatch
// point. The harmful part was the ordering: runUpdate settles the caller's
// promise before the segment finalizes, so the caller was told `resolved` and
// then the workflow failed and the handler's state was discarded (#914).
//
// Measured 2026-09-07, and it is dialect-divergent -- which is why the fix is
// not "pick a different control character":
//
//	postgres   ERROR: unsupported Unicode escape sequence (22P05)
//	mysql      accepted, stored as \u0000
//	mssql      accepted, ISJSON() = 1
//
// **No separator is safe**, because UpdateName is chosen by the workflow author
// and can contain anything. A rarer delimiter moves the collision rather than
// removing it. The length prefix is unambiguous for every possible input:
//
//	"add" + "p-1"    ->  "3:addp-1"
//	"a:b" + ""       ->  "3:a:b"
//	"" + "p-1"       ->  "0:p-1"
//
// splitUpdateRequestKey is the only reader, so the encoding is free to change.
//
// It changed for cleat#1416, which made an update name reusable: the key now
// carries the request's own identity as well, because the name no longer
// identifies a row. Two length-prefixed fields, and a "u3:" marker so the two
// older forms can be told apart WITHOUT GUESSING.
//
// The marker is not decoration. A v2 key is `len:name` followed by the promise
// id, and a v3 key is `len:name` followed by `len:requestID` followed by the
// promise id -- so distinguishing them by looking for digits-then-colon after
// the name means asking whether a PROMISE ID happens to start that way. Promise
// ids are `upd-<hex>` in the worker but arbitrary in the store's contract, and
// the tests alone use "prom-1", "promise-a" and "". A prefix costs three bytes
// and removes the question.
func updateRequestKey(u UpdateRequestInfo) string {
	return "u3:" + strconv.Itoa(len(u.UpdateName)) + ":" + u.UpdateName +
		strconv.Itoa(len(u.RequestID)) + ":" + u.RequestID + u.PromiseID
}

// splitUpdateRequestKey reverses updateRequestKey.
//
// It reads all three forms this function has written. A workflow suspended
// mid-update across an upgrade replays a key written by the previous version,
// so none of them can be dropped:
//
//	u3:3:add5:ureq-x…p-1   current -- name, request id, promise id
//	3:addp-1               cleat#3.247's, no request id
//	add\0p-1               the original NUL-separated form
//
// A missing request id is returned EMPTY rather than guessed at. The caller
// supplies the fallback, and there is exactly one: migrations/postgres/068 and
// its two siblings backfill request_id from update_name, so for any row written
// before the upgrade the name IS the request id. That is why the backfill was
// chosen to be the name rather than a generated value.
//
// The NUL form cannot exist on PostgreSQL -- the write that would have
// persisted one is the write that failed -- but MySQL and SQL Server accepted
// them.
func splitUpdateRequestKey(key string) (updateName, requestID, promiseID string) {
	// Legacy NUL form first: neither a length prefix nor the "u3:" marker can
	// contain a NUL, so the forms cannot be confused.
	for i := 0; i < len(key); i++ {
		if key[i] == 0 {
			return key[:i], "", key[i+1:]
		}
	}

	if rest, ok := strings.CutPrefix(key, "u3:"); ok {
		name, after, ok := cutLengthPrefixed(rest)
		if !ok {
			return key, "", ""
		}
		rid, after, ok := cutLengthPrefixed(after)
		if !ok {
			return key, "", ""
		}
		return name, rid, after
	}

	name, after, ok := cutLengthPrefixed(key)
	if !ok {
		// Not a form this function wrote. Returning the whole key as the name
		// preserves the pre-3.247 behaviour for a malformed key rather than
		// inventing a new failure mode here.
		return key, "", ""
	}
	return name, "", after
}

// cutLengthPrefixed reads one `<len>:<value>` field and returns the rest.
func cutLengthPrefixed(s string) (value, rest string, ok bool) {
	colon := strings.IndexByte(s, ':')
	if colon < 0 {
		return "", "", false
	}
	n, err := strconv.Atoi(s[:colon])
	if err != nil || n < 0 || colon+1+n > len(s) {
		return "", "", false
	}
	return s[colon+1 : colon+1+n], s[colon+1+n:], true
}
