package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
)

// ForceComplete marks a workflow as done with the given result, bypassing
// worker ownership checks. The generation counter is checked to prevent stale
// writes. An audit event is written atomically with the status change.
func ForceComplete(ctx context.Context, store WorkflowStore, workflowID string, generation int64, operator string, result string) error {
	if workflowID == "" {
		return adminErrorf(ErrAdminBadRequest, "force-complete: workflow ID is required")
	}
	if generation < 0 {
		return adminErrorf(ErrAdminBadRequest, "force-complete: generation must be >= 0")
	}
	if operator == "" {
		operator = "unknown"
	}
	// The result column is JSON on all three dialects -- JSONB on PostgreSQL,
	// JSON on MySQL, NVARCHAR(MAX) under an ISJSON check constraint on SQL
	// Server. An operator-supplied string that is not JSON is a bad request,
	// and rejecting it here gets that answer instead of three different
	// driver-level parse errors reported as a 500.
	if result == "" {
		result = "null"
	}
	if !json.Valid([]byte(result)) {
		return adminErrorf(ErrAdminBadRequest, "force-complete: result must be valid JSON")
	}

	if err := store.AdminForceComplete(ctx, workflowID, generation, result, operator); err != nil {
		return fmt.Errorf("force-complete: %w", err)
	}

	slog.WarnContext(ctx, "admin: force-complete workflow",
		"workflow_id", workflowID,
		"operator", operator,
		"generation", generation,
	)
	return nil
}

// ForceFail marks a workflow as failed with the given error, bypassing
// worker ownership checks. The generation counter is checked to prevent stale
// writes. An audit event is written atomically with the status change.
func ForceFail(ctx context.Context, store WorkflowStore, workflowID string, generation int64, operator string, errorMsg, errorCode string) error {
	if workflowID == "" {
		return adminErrorf(ErrAdminBadRequest, "force-fail: workflow ID is required")
	}
	if generation < 0 {
		return adminErrorf(ErrAdminBadRequest, "force-fail: generation must be >= 0")
	}
	if operator == "" {
		operator = "unknown"
	}
	// cleat#1977 (D5): error_code used to be free text, so the column could
	// hold anything -- an operator typo became a permanent, unrecognized
	// classification on the row. No code at all means this failure has no
	// classification but an operator, not the engine, decided it: ErrOperator,
	// not ErrUnknown, which every other write path already means "the engine
	// could not classify this."
	if errorCode == "" {
		errorCode = ErrOperator.String()
	} else if !IsRecognizedErrorCodeString(errorCode) {
		return adminErrorf(ErrAdminBadRequest, "force-fail: error_code %q is not a recognized code", errorCode)
	}

	if err := store.AdminForceFail(ctx, workflowID, generation, errorMsg, errorCode, operator); err != nil {
		return fmt.Errorf("force-fail: %w", err)
	}

	slog.WarnContext(ctx, "admin: force-fail workflow",
		"workflow_id", workflowID,
		"operator", operator,
		"generation", generation,
		"error_code", errorCode,
	)
	return nil
}

// adminHistoryUnreadable is the refusal for an operation that must read a
// workflow's history and could not decrypt it.
//
// It is refused BEFORE any write because the write would be the harm: every one
// of these operations appends an event (admin_action, or the resolved step)
// sealed under the key THIS worker holds. On a worker with the wrong key that
// leaves a history sealed under two keys, which no single worker can read
// again, so a worker that DID hold the original key would release the run
// forever (cleat#2311). ReReplay and RetryWorkflow used to treat a failed load
// as "skip the pending-intent check and carry on", which is exactly the path
// that wrote.
//
// A 409 state_conflict, because the caller's correct response is to send the
// request to a worker that holds the key. The message says that, and carries no
// cipher text or driver text. The returned error still satisfies
// errors.Is(err, ErrPayloadDecryption) and errors.Is(err, ErrAdminStateConflict).
func adminHistoryUnreadable(op, workflowID string) error {
	return classifiedError{
		err: fmt.Errorf("%s: this worker cannot read workflow %s's history because it does not hold the payload "+
			"encryption key that sealed it. Nothing was changed. Send the request to a worker that holds that key, "+
			"or check --encryption-key-file and --encryption-key-file-previous on this one",
			op, workflowID),
		class: errors.Join(ErrAdminStateConflict, ErrPayloadDecryption),
	}
}

// ReReplay resets a workflow to 'ready' state so the dispatcher picks it up
// for re-execution from its existing event history. The generation counter is
// checked to prevent stale writes. An audit event is written atomically with
// the status change.
func ReReplay(ctx context.Context, store WorkflowStore, workflowID string, generation int64, operator string) error {
	if workflowID == "" {
		return adminErrorf(ErrAdminBadRequest, "re-replay: workflow ID is required")
	}
	if generation < 0 {
		return adminErrorf(ErrAdminBadRequest, "re-replay: generation must be >= 0")
	}
	if operator == "" {
		operator = "unknown"
	}

	if err := refuseRedriveOfASupersededRun(ctx, store, workflowID, "re-replay"); err != nil {
		return err
	}

	// Refuse to re-replay into an unresolved ambiguity. A history whose last
	// call was left mid-flight by a crash replays straight back into
	// [AMBIGUOUS] -- the workflow stops again, in the same place, for the same
	// reason, and the operator has spent a generation bump to learn nothing.
	//
	// This is a judgement rather than something the 3.20 contract states. The
	// alternative is to proceed and let replay report it, which is defensible:
	// it keeps re-replay a pure status reset. It loses the one thing the
	// operator needs, which is *which step* to reconcile -- and phase F now
	// gives them somewhere to put the answer, so pointing at it is more useful
	// than reproducing the failure.
	history, herr := store.LoadEventHistory(ctx, workflowID)
	if errors.Is(herr, ErrPayloadDecryption) {
		return adminHistoryUnreadable("re-replay", workflowID)
	}
	if herr == nil {
		for _, rec := range history {
			if rec.isPendingIntent() {
				return adminErrorf(ErrAdminStateConflict,
					"re-replay: workflow %s has an unresolved ambiguous call at step %d "+
						"(%s.%s): re-replaying would report it again. Check the external service and record "+
						"the outcome with POST /api/admin/instances/%s/steps/%d/resolve first",
					workflowID, rec.Step, rec.Service, rec.Op, workflowID, rec.Step)
			}
		}
		// cleat#2038: empty history is ambiguous between "no call was ever
		// made" and "a call's outcome was swept by --retention-days before
		// it could be recorded" -- DeleteExpiredEvents deletes a workflow's
		// event_history all at once, so a swept workflow always reads as
		// EMPTY here, indistinguishable from one that never dispatched
		// anything. history_swept_at is the only remaining signal; without
		// it this loop would have found nothing to refuse and allowed a
		// blind redispatch, which is the real S1 violation cleat#1999's
		// TLA+ model (specs/CleatDurableCallIntent.tla) traced.
		if len(history) == 0 {
			if swept, serr := store.IsHistorySwept(ctx, workflowID); serr == nil && swept {
				return adminErrorf(ErrAdminStateConflict,
					"re-replay: workflow %s's event history was already removed by the "+
						"retention sweep (--retention-days), so whether a call was left pending "+
						"when it stopped can no longer be told. Re-replaying could silently "+
						"redispatch an already-applied call. This cannot be recovered; consider "+
						"reprocessing the workflow as a new run instead",
					workflowID)
			}
			// A failed or negative IsHistorySwept lookup is deliberately not
			// fatal, same reasoning as the failed LoadEventHistory case below.
		}
	}
	// cleat#4094: refuse a terminated run whose defer segment has already run.
	if herr == nil {
		if err := refuseRedriveAfterADeferSegment(ctx, store, workflowID, "re-replay", "", history); err != nil {
			return err
		}
	}
	// A failed history load is deliberately not fatal here: it would turn a
	// read this operation does not otherwise need into a reason the operation
	// cannot run. The store call below is the one that must succeed. The one
	// failure that IS refused is a history this worker cannot decrypt, above.

	if err := store.AdminReReplay(ctx, workflowID, generation, operator); err != nil {
		return fmt.Errorf("re-replay: %w", err)
	}

	slog.WarnContext(ctx, "admin: re-replay workflow",
		"workflow_id", workflowID,
		"operator", operator,
		"generation", generation,
	)
	return nil
}

// RetryWorkflow moves a dead_lettered workflow back to 'ready' so the
// dispatcher picks it up again. dead_lettered is one of the three
// reReplayableStatuses ReReplay also reaches, and shares the same hazard: a
// history whose last call was left mid-flight by a crash retries straight
// back into [AMBIGUOUS], redispatching a call whose outcome is still
// unknown. See ReReplay's guard above, which this mirrors.
//
// Unlike ReReplay, this does not also check IsHistorySwept.
// DeleteExpiredEvents' retention sweep only matches status IN ('done',
// 'failed') (engine/retention_predicates.go) -- dead_lettered is excluded --
// and a dead_lettered workflow's own retention sweep,
// deleteDeadLetteredWorkflowsBatch, removes the whole workflow_instances row
// rather than just its event_history. So there is no "row survives, history
// swept" state for a dead_lettered workflow to be caught in: by the time its
// history could be ambiguous this way, RetryWorkflow has no row left to act
// on either. cleat#2039.
func RetryWorkflow(ctx context.Context, store WorkflowStore, workflowID string) error {
	if workflowID == "" {
		return adminErrorf(ErrAdminBadRequest, "retry: workflow ID is required")
	}

	if err := refuseRedriveOfASupersededRun(ctx, store, workflowID, "retry"); err != nil {
		return err
	}

	history, herr := store.LoadEventHistory(ctx, workflowID)
	if errors.Is(herr, ErrPayloadDecryption) {
		return adminHistoryUnreadable("retry", workflowID)
	}
	if herr == nil {
		for _, rec := range history {
			if rec.isPendingIntent() {
				return adminErrorf(ErrAdminStateConflict,
					"retry: workflow %s has an unresolved ambiguous call at step %d "+
						"(%s.%s): retrying would report it again. Check the external service and record "+
						"the outcome with POST /api/admin/instances/%s/steps/%d/resolve first",
					workflowID, rec.Step, rec.Service, rec.Op, workflowID, rec.Step)
			}
		}
	}
	// cleat#4079: a dead-lettered run that ran a defer segment (a killed component run whose cleanup was run after the kill, and
	// whose outcome was then applied as dead_lettered) cannot be replayed, for the reason refuseRedriveAfterADeferSegment gives.
	// Only a MARKED event refuses here: no run could end dead_lettered through a segment before the marker existed, and a guest's
	// own ordinary drain after an exhausted call is unmarked and retries as it always did.
	if herr == nil {
		if err := refuseRedriveAfterADeferSegment(ctx, store, workflowID, "retry", statusDeadLettered, history); err != nil {
			return err
		}
	}
	// A failed history load is deliberately not fatal here, same reasoning as
	// ReReplay's identical fallback above: it would turn a read this operation
	// does not otherwise need into a reason the operation cannot run.

	if err := store.RetryWorkflow(ctx, workflowID); err != nil {
		return fmt.Errorf("retry: %w", err)
	}

	slog.WarnContext(ctx, "admin: retry dead-lettered workflow", "workflow_id", workflowID)
	return nil
}

// refuseRedriveAfterADeferSegment refuses to redrive (ReReplay, RetryWorkflow) a run whose history holds events written by a
// DEFER SEGMENT, which is a later execution of the run whose only job was to run its cleanup (cleat#4094, cleat#4079).
//
// Why it cannot be redriven. Replay is positional, and a segment appends its events AFTER the last event the body recorded,
// which is not where the body's next call would land. A redrive replays the body, reaches that point and makes a fresh call
// at a step the segment already filled, so it fails with "replay divergence". Measured on all three dialects with
// testdata/deferfunc: the divergence is at the first call past the sleep.
//
// TWO WAYS TO KNOW A SEGMENT RAN, and the difference is the point:
//
//  1. A MARKED event (EventRecord.InDeferSegment). Host-observed and set on every event a segment records, so it is exact:
//     a guest's own ordinary drain after a plain failure is never marked, and replays deterministically. Any marked event
//     refuses, whatever the run's status. Only histories written after cleat#4079 can carry it.
//
//  2. For a TERMINATED or CANCELLED run only, and for histories written before the marker: an unmarked InDeferPhase event. A
//     run terminated while running or sleeping never executes its body after the terminal decision, so such an event was
//     written by a segment. That is the scan cleat#4094 shipped.
//
// KNOWN OVER-REFUSAL of the second way, pinned by a test so a later fix flips it on purpose: a DEAD-LETTERED run terminated off
// the queue goes straight to terminated with no segment, but its history may hold an ordinary failure's own drain, whose events
// carry InDeferPhase too, so it is refused although it would replay. There is no version signal that says a history was
// written by a marker-aware engine, so a NEW run in that shape cannot be told from an OLD run that did run a segment. The
// owner chose to state that residual and not to add one. A FAILED or DEAD-LETTERED run with no marked event is never refused by
// this scan, for the same reason in the other direction.
//
// verb is "re-replay" or "retry", for the message. onlyIfStatus, when non-empty, limits the refusal to a run in that status:
// RetryWorkflow acts only on a dead-lettered run and silently does nothing for any other, and a refusal about a segment would
// be a worse answer than that. A failed lookup of the status is not fatal, the same reasoning as the failed history load: the
// store call that follows reports a missing workflow itself.
func refuseRedriveAfterADeferSegment(ctx context.Context, store WorkflowStore, workflowID, verb, onlyIfStatus string, history []EventRecord) error {
	var marked, unmarkedPhase *EventRecord
	for i := range history {
		switch {
		case history[i].InDeferSegment && marked == nil:
			marked = &history[i]
		case history[i].InDeferPhase && unmarkedPhase == nil:
			unmarkedPhase = &history[i]
		}
	}
	if marked == nil && unmarkedPhase == nil {
		return nil
	}
	wf, err := store.GetWorkflowByID(ctx, workflowID)
	if err != nil || wf == nil {
		return nil
	}
	if onlyIfStatus != "" && wf.Status != onlyIfStatus {
		return nil
	}
	if marked != nil {
		return adminErrorf(ErrAdminStateConflict,
			"%s: workflow %s ran a defer segment after its history ended (step %d was recorded by it). "+
				"A redrive replays the body into a step the segment already filled and fails with a replay divergence. "+
				"Start a new run instead; a dead-lettered run can be reprocessed from the dead-letter queue. "+
				"See docs/reference/workflow-lifecycle.md",
			verb, workflowID, marked.Step)
	}
	if verb == "re-replay" && (wf.Status == statusTerminated || wf.Status == statusCancelled) {
		return adminErrorf(ErrAdminStateConflict,
			"%s: workflow %s is %s and its defer segment has already run (step %d is a defer-phase event). "+
				"Its history ends where the cleanup was recorded, so replaying it would fail with a replay divergence at the "+
				"first call the body makes past that point. Start a new run instead. See docs/reference/workflow-lifecycle.md",
			verb, workflowID, wf.Status, unmarkedPhase.Step)
	}
	return nil
}

// refuseRedriveOfASupersededRun refuses to redrive (ReReplay, RetryWorkflow) a run that has a successor (cleat#1985). A reset leaves its old run
// settled and starts a new one; reopening the old one would put two live runs of one workflow side by side. The store statements refuse it in SQL
// as well, and that is what closes the race; this is the early, readable answer. On PostgreSQL the statement's gate reads a snapshot taken before a
// reset in flight has written its successor, so RetryWorkflow takes the instance row first, as the reset does. MySQL and SQL Server wait on the row
// inside the statement (TestARunThatWasResetCannotBeRedriven; SQL Server also under READ_COMMITTED_SNAPSHOT, TestARetryRacingAResetUnderSnapshotIsolation...).
// A failed lookup is not fatal, for the reason the history load beside it is not: the store call that follows is the one that must succeed.
func refuseRedriveOfASupersededRun(ctx context.Context, store WorkflowStore, workflowID, verb string) error {
	end, err := store.GetTerminalRun(ctx, workflowID)
	if err != nil || end == nil || end.ID == workflowID {
		return nil
	}
	return adminErrorf(ErrAdminStateConflict,
		"%s: workflow %s already has a successor run %s (it continued as new or was reset to a step); %s that run instead",
		verb, workflowID, end.ID, verb)
}
