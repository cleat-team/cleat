package main

import (
	"encoding/json"
	"net/http"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// handleAdminReset resets a run to an event step (cleat#1985): the same workflow continues as a NEW run whose history is the old run's first N events, and an open
// old run is closed. The dispatcher has already answered 404 for a run the caller does not own (callerOwnsTarget), so the store is only asked about the caller's own.
//
// The X-Confirm header matches the other instance verbs. The step is a body field and has no default: a missing one is a 400, because a reset to a guessed step is a
// different run than the operator meant.
func (s *apiServer) handleAdminReset(w http.ResponseWriter, r *http.Request, id string, st engine.WorkflowStore) {
	if r.Header.Get("X-Confirm") != "reset" {
		s.writeError(w, 400, "X-Confirm header must be 'reset'")
		return
	}
	var req ResetRunRequest
	if !s.decodeJSONBody(w, r, s.configuredBodyLimit(), &req) {
		return
	}
	if req.Step == nil {
		s.writeError(w, 400, "step is required: the event step that runs again (steps before it are kept)")
		return
	}

	op := operatorFromContext(r)
	res, err := engine.ResetRun(r.Context(), st, engine.ResetRunRequest{
		WorkflowID: id, Generation: req.Generation, Step: *req.Step, Operator: op,
	})
	if err != nil {
		s.handleAdminOpError(w, r, err)
		return
	}

	// A settled run gets no marker row of its own (the old row is left as it is), so the request's audit row is where the step is recorded.
	if b, err := json.Marshal(map[string]any{"old_run_id": id, "new_run_id": res.NewRunID, "step": res.Step}); err == nil {
		auth.NoteAuditMetadata(r.Context(), string(b))
	}

	reply := ResetRunReplyWire{
		Status: "reset", NewRunID: res.NewRunID, OldRunID: id, OldStatus: res.OldStatus, OldClosed: res.OldClosed,
		Step: res.Step, CancelRequestDropped: res.CancelRequestDropped,
		Dropped: ResetDroppedWire{
			Signals: res.DroppedSignals, PendingSignalsLeft: res.PendingSignalsLeft,
			Promises: res.DroppedPromises, Children: res.DroppedChildren,
		},
	}
	if ref := res.ReexecutesFrom; ref != nil {
		reply.ReexecutesFrom = &ResetStepRefWire{Step: ref.Step, EventType: ref.EventType, Service: ref.Service, Op: ref.Op}
	}
	s.writeJSON(w, 200, reply)
}
