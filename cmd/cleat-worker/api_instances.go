package main

import (
	"net/http"
	"strconv"

	"github.com/cleat-team/cleat/engine"
)

// handleInstancesRoutes routes /api/instances/* requests.
//
// An empty remainder is a 400 here, not a list: this family has no collection,
// and that answer is preserved rather than folded into the walk's 404.
func (s *apiServer) handleInstancesRoutes(w http.ResponseWriter, r *http.Request) {
	parts, ok := routeSegments(r, instancesSubtreeRoute.pattern)
	if !ok {
		s.writeError(w, 404, "not found")
		return
	}
	if len(parts) == 0 {
		s.writeError(w, 400, "bad request")
		return
	}
	s.walkFamily(instancesSubtreeRoute, w, r, parts, nil)
}

// handleGetInstanceEvents returns paginated event history for a workflow instance.
func (s *apiServer) handleGetInstanceEvents(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if !s.runExists(w, r, st, id) {
		return
	}
	offset := 0
	limit := 1000
	if v, err := strconv.Atoi(r.URL.Query().Get("offset")); err == nil && v >= 0 {
		offset = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && v > 0 {
		limit = v
	}
	if limit > 1000 {
		limit = 1000
	}

	total, err := st.CountEventHistory(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}

	history, err := st.LoadEventHistoryPaginated(r.Context(), id, offset, limit)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if history == nil {
		history = []engine.EventRecord{}
	}

	w.Header().Set("X-Total-Count", strconv.Itoa(total))
	s.writeJSON(w, 200, history)
}

// handleGetInstanceState returns the full workflow instance state.
func (s *apiServer) handleGetInstanceState(w http.ResponseWriter, r *http.Request, id string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	wf, err := st.GetWorkflowByID(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err) // cleat#3866: not the driver's text, and retryable
		return
	}
	if wf == nil {
		s.writeError(w, 404, "workflow not found")
		return
	}
	// cleat#1986 slice 2b: same 404 an unknown run gets, reusing the row just
	// fetched. /api/instances/{id}/events reaches the same conclusion through
	// runExists; this route does its own lookup and so needs its own guard.
	if s.refuseIfInternalRunLoaded(w, r, st, wf, "workflow not found") {
		return
	}
	s.writeWorkflow(w, r, wf)
}
