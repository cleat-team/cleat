package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// The bound on a run that keeps failing to persist its events (cleat#4167).
//
// cleat#4166 made a failed write of a recorded event suspend the run for 5 seconds and try again, with no end. The count lives in the
// store (engine.EventWriteFailureCounter), because nothing readable across a suspend counted these failures: the claim reads it back
// (WorkflowInstance.WriteFailureSuspends), a segment that fails again adds one, and a segment that ends clean sets it to zero.

// Event-write suspend states, the `state` label of cleat_event_write_suspends_total.
const (
	eventWriteStateRetrying  = "retrying"
	eventWriteStateExhausted = "exhausted"
	eventWriteStateUncounted = "uncounted"
)

// eventWriteFailuresExhaustedMessage is the named error a run ends with at the bound. It is a message prefix and error_op = "event_write",
// not a new error_code value: a new code reaches API, SDK and doc enumerations that this change does not touch.
func eventWriteFailuresExhaustedMessage(n, limit int64, last string) string {
	return fmt.Sprintf("event_write_failures_exhausted: write_failure_suspends reached %d (limit %d): event writes failed on %d consecutive segments; last failure: %s",
		n, limit, n, last)
}

// countEventWriteFailure is called when a segment suspended because a recorded event could not be written. It adds one to the run's
// stored count and decides what happens next. It returns the time the run should wake, and stop=true when the caller must return
// because the run was released, failed or handed over here.
func (w *Worker) countEventWriteFailure(wf *engine.WorkflowInstance, execStore engine.WorkflowStore, suspended *engine.SuspendResult, newEvents []engine.EventRecord, startedAt time.Time, queryState map[string]string) (wake time.Time, stop bool) {
	// A STOPPED WORKER COUNTS NOTHING AND WRITES NOTHING, as execute's own post-replay check already rules (a shutdown or a fence says
	// nothing about the run). It runs before Note: a per-step write that failed because shutdown cancelled its context is not a store
	// refusing the event, and counting it would move a healthy run towards the bound on every deploy.
	if w.releaseIfStopped(wf, "event-write count", nil) {
		return time.Time{}, true
	}
	counter, ok := execStore.(engine.EventWriteFailureCounter)
	if !ok {
		w.noteUncountedEventWrite(wf, suspended, "the store does not count event-write failures")
		return suspended.SuspendUntil, false
	}
	// context.Background() with a deadline: a shutdown that begins after the check above must not separate the count from the write it
	// decides (the mark below uses the same context). The deadline keeps a hung database from holding the execute goroutine, and so
	// graceful shutdown's drain, on the path that exists because the database misbehaves.
	ctx, cancel := context.WithTimeout(context.Background(), w.dbCallDeadline())
	n, err := counter.NoteEventWriteFailure(ctx, wf.ID, w.id, wf.Generation)
	cancel()
	if errors.Is(err, engine.ErrFenceLost) {
		w.logger.DebugContext(context.Background(), "event write failure: fence lost, workflow reassigned to another worker",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
		return time.Time{}, true
	}
	if err != nil {
		// Unsupported shard or a store error: unbounded, as before cleat#4167, and now said out loud.
		w.noteUncountedEventWrite(wf, suspended, err.Error())
		return suspended.SuspendUntil, false
	}
	if n >= engine.MaxConsecutiveEventWriteFailures {
		w.Metrics.RecordEventWriteSuspend(context.Background(), eventWriteStateExhausted)
		w.logger.ErrorContext(context.Background(), "event writes failed on too many consecutive segments; failing the run",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
			"consecutive", n, "limit", engine.MaxConsecutiveEventWriteFailures, "last_failure", suspended.EventWriteFailure)
		msg := eventWriteFailuresExhaustedMessage(n, engine.MaxConsecutiveEventWriteFailures, suspended.EventWriteFailure)
		w.failRunForEventWriteFailures(wf, execStore, msg, newEvents, startedAt, queryState)
		return time.Time{}, true
	}
	wake = time.Now().Add(engine.EventWriteBackoff(n))
	if suspended.SuspendUntil.After(wake) {
		wake = suspended.SuspendUntil
	}
	w.Metrics.RecordEventWriteSuspend(context.Background(), eventWriteStateRetrying)
	w.logger.WarnContext(context.Background(), "event write failed; suspending the run with a backoff",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID,
		"consecutive", n, "limit", engine.MaxConsecutiveEventWriteFailures, "wake_at", wake, "last_failure", suspended.EventWriteFailure)
	return wake, false
}

func (w *Worker) noteUncountedEventWrite(wf *engine.WorkflowInstance, suspended *engine.SuspendResult, why string) {
	w.Metrics.RecordEventWriteSuspend(context.Background(), eventWriteStateUncounted)
	w.logger.WarnContext(context.Background(), "event write failed and the failure could not be counted; the retry is not bounded for this run",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "state", eventWriteStateUncounted, "reason", why,
		"last_failure", suspended.EventWriteFailure)
}

// failRunForEventWriteFailures ends the run at the bound. It marks the run for its defer segment with status `failed`, carrying the
// segment's unflushed events (the refused event among them), so the run's registered defers still run and FinalizeDeferPhase applies
// the failure. The status is fixed and never classified, so this path can never dead-letter a run.
//
// There is no shutdown check here, on purpose. The stop check ran before Note, and the count of 20 is already committed: releasing now
// would separate the count from the event it refused. The mark runs on context.Background(), as markKilledRunForItsDefers does and as
// releaseWorkflow does. That precedent covers the context only: markKilledRunForItsDefers refuses during shutdown and this does not,
// because the check that matters already ran. Do not restore a shutdown check here.
func (w *Worker) failRunForEventWriteFailures(wf *engine.WorkflowInstance, execStore engine.WorkflowStore, msg string, newEvents []engine.EventRecord, startedAt time.Time, queryState map[string]string) {
	ctx := context.Background()
	if marker, ok := execStore.(engine.DeferPhaseFailureMarker); ok {
		err := marker.MarkFailureForDeferPhase(ctx, wf.ID, w.id, wf.Generation, engine.DeferPhaseFailure{
			Status: "failed", ErrorMsg: msg, ErrorCode: engine.ErrPermanent.String(), ErrorOp: "event_write", QueryState: queryState,
		}, newEvents)
		if errors.Is(err, engine.ErrFenceLost) {
			w.logger.DebugContext(ctx, "event write bound: fence lost, the run was reassigned to another worker",
				"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
			return
		}
		if err == nil {
			w.logger.InfoContext(ctx, "event write bound: the run is marked failed for its defer segment",
				"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "events_written", len(newEvents))
			return
		}
		w.logger.ErrorContext(ctx, "event write bound: could not mark the run for its defer segment; failing it without the cleanup",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
	}
	// The store cannot mark a defer phase, or the mark failed (which means the segment-end write is being refused too). The run still
	// fails; this path persists none of the segment's unflushed events and runs no defers. Not eligible for the dead-letter queue.
	applied, _ := w.writeTerminalFailure(wf, msg, engine.ErrPermanent.String(), "event_write", false, nil, queryState)
	if !applied {
		return
	}
	w.logger.ErrorContext(ctx, "event write bound: failed the run without persisting its unflushed events or running its defers",
		"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
	w.notifyTerminal(wf, "failed")
	w.Metrics.RecordWorkflowFailed(ctx, wf.DefName, "")
	w.Metrics.RecordWorkflowDuration(ctx, time.Since(startedAt), wf.DefName, "failed", "")
}

// clearEventWriteFailures sets the stored count to zero after a clean segment that ended 'ready'. No error ever fails a clean segment:
// a missed clear can only over-count, and an over-count is bounded by the next clean segment's clear.
func (w *Worker) clearEventWriteFailures(wf *engine.WorkflowInstance, execStore engine.WorkflowStore) {
	counter, ok := execStore.(engine.EventWriteFailureCounter)
	if !ok {
		return // the expected state for a store that does not count; logging it would fire on every clean segment
	}
	ctx, cancel := context.WithTimeout(context.Background(), w.dbCallDeadline())
	defer cancel()
	err := counter.ClearEventWriteFailures(ctx, wf.ID, w.id, wf.Generation)
	switch {
	case err == nil:
	case errors.Is(err, engine.ErrEventWriteCounterUnsupported):
		w.logger.DebugContext(context.Background(), "event write counter: the shard holding this run does not count",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID)
	default:
		w.logger.WarnContext(context.Background(), "could not clear the event write failure count; it may be one segment high until the next clean segment",
			"worker_id", w.id, "workflow_id", wf.ID, "tenant_id", wf.TenantID, "error", err)
	}
}
