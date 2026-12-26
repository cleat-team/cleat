package main

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// cleat#4552. `min_state_version=<n>` on GET /api/workflows/:id and on GET /api/workflows/:id/query makes the worker wait until the run's published state is at least
// version n, then answer as it always did. The version is the run's query_state_version (engine/query_state_version.go has what the number promises); a reader gets one from
// `state_version` on any read of the run and on the query endpoint, and passes it back to say "nothing older than what I have seen".
//
// The wait is server-side and bounded. It polls the run's one primary-key row, so a waiter costs a goroutine that is almost always asleep and one short query per wake, and it
// does not use LISTEN/NOTIFY: that would tie the feature to one dialect and to a connection per waiter.
//
// What a caller can be told, in order of how final it is:
//
//	200  the version has been reached; the body is the ordinary one.
//	409  detail "state_version_unreachable": the run is settled and below n, so no write can follow. Answered at once, never after the bound.
//	409  detail "state_version_not_reached": the bound passed with the run still below n and still able to write. Retryable by asking again.
//	404  there is no such run (the ordinary answer).
//	429  too many waiters are parked already; Retry-After says when to ask again. Not a statement about this run.
//	400  min_state_version or wait_ms is not a number in range.
const (
	// defaultStateVersionWait and maxStateVersionWait are the bound a caller gets without asking and the most it may ask for (wait_ms).
	defaultStateVersionWait = 5 * time.Second
	maxStateVersionWait     = 30 * time.Second

	// The poll interval starts short, so a state that is about to be written is seen quickly, and backs off to a ceiling, so a long wait costs few queries.
	stateVersionPollFirst = 10 * time.Millisecond
	stateVersionPollMax   = 100 * time.Millisecond

	// maxStateVersionWaiters is how many requests one worker parks in a min_state_version wait at once; the next gets a 429. THE NUMBER IS A GUESS, chosen as a round figure. It is NOT below the
	// connection pool's size (a worker's pool is its concurrency plus five, 15 by default), so 256 waiters share a pool a fraction of that size and queue for a connection.
	// What that costs at 256 was measured, and is in the design thread on cleat#4552, not derived here.
	maxStateVersionWaiters = 256
)

// stateVersionWaitParams reads min_state_version and wait_ms. ok is false when a response has been written; present is false when the caller asked for no wait at all.
func (s *apiServer) stateVersionWaitParams(w http.ResponseWriter, r *http.Request) (want int64, wait time.Duration, present, ok bool) {
	q := r.URL.Query()
	if !q.Has("min_state_version") {
		return 0, 0, false, true
	}
	want, err := strconv.ParseInt(q.Get("min_state_version"), 10, 64)
	if err != nil || want < 0 {
		s.writeError(w, http.StatusBadRequest, "min_state_version must be a non-negative integer, as read from state_version")
		return 0, 0, true, false
	}
	wait = defaultStateVersionWait
	if q.Has("wait_ms") {
		ms, err := strconv.ParseInt(q.Get("wait_ms"), 10, 64)
		if err != nil || ms < 0 || time.Duration(ms)*time.Millisecond > maxStateVersionWait {
			s.writeError(w, http.StatusBadRequest, "wait_ms must be an integer from 0 to "+strconv.FormatInt(maxStateVersionWait.Milliseconds(), 10)+" (0 reads once and does not wait)")
			return 0, 0, true, false
		}
		wait = time.Duration(ms) * time.Millisecond
	}
	return want, wait, true, true
}

// awaitStateVersion applies min_state_version to a request, and reports whether the caller should go on and answer. When it returns false a response has been written (or the
// client has gone). The version it last read is returned for a caller that wants to report it; haveVersion is false when no wait was asked for and nothing was read.
//
// The version a caller reports must be read BEFORE the state it reports beside it, never after: a version read after the state may be newer than the state, and "state at least as
// new as this version" would then be untrue. This function's version is read before the caller reads anything.
func (s *apiServer) awaitStateVersion(w http.ResponseWriter, r *http.Request, st engine.WorkflowStore, id string) (version int64, haveVersion, ok bool) {
	want, wait, present, ok := s.stateVersionWaitParams(w, r)
	if !ok {
		return 0, false, false
	}
	if !present {
		return 0, false, true
	}
	reader, can := st.(engine.QueryStateVersionReader)
	if !can {
		s.writeError(w, http.StatusNotImplemented, "this store does not keep a query state version, so min_state_version cannot be honoured")
		return 0, false, false
	}

	info, found, err := reader.ReadQueryStateVersion(r.Context(), id)
	if err != nil {
		s.writeAccessCheckUnavailable(w, r, "the run", err)
		return 0, false, false
	}
	if !found {
		s.writeError(w, http.StatusNotFound, "workflow not found")
		return 0, false, false
	}
	if info.Version >= want {
		return info.Version, true, true
	}
	if info.Unreachable() {
		s.writeStateVersionUnreachable(w, id, want, info)
		return 0, false, false
	}
	if wait <= 0 {
		s.writeStateVersionNotReached(w, want, info, 0)
		return 0, false, false
	}

	// Past the immediate answers the request holds a slot until it is answered, and the slot count is bounded.
	limit := int64(maxStateVersionWaiters)
	if s.stateVersionWaiterCap > 0 {
		limit = int64(s.stateVersionWaiterCap)
	}
	var metrics *prometheus.Metrics
	if s.worker != nil {
		metrics = s.worker.Metrics
	}
	metricsCtx := context.Background()
	if s.stateVersionWaiters.Add(1) > limit {
		s.stateVersionWaiters.Add(-1)
		if metrics != nil {
			metrics.RecordStateVersionWaiterRefusal(metricsCtx)
		}
		w.Header().Set("Retry-After", "1")
		s.writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":  "this worker is already holding as many min_state_version waits as it allows; ask again shortly",
			"detail": "state_version_waiters_exceeded",
		})
		return 0, false, false
	}
	if metrics != nil {
		metrics.AddStateVersionWaitersInFlight(metricsCtx, 1)
	}
	defer func() {
		// Remove this wait's contribution before another request can take its slot.
		if metrics != nil {
			metrics.AddStateVersionWaitersInFlight(metricsCtx, -1)
		}
		s.stateVersionWaiters.Add(-1)
	}()

	start := time.Now()
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	interval := stateVersionPollFirst
	tick := time.NewTimer(interval)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			// The client is gone; there is nobody to answer.
			return 0, false, false
		case <-deadline.C:
			s.writeStateVersionNotReached(w, want, info, time.Since(start))
			return 0, false, false
		case <-tick.C:
		}
		next, found, err := reader.ReadQueryStateVersion(r.Context(), id)
		if err != nil {
			if r.Context().Err() != nil {
				return 0, false, false
			}
			s.writeAccessCheckUnavailable(w, r, "the run", err)
			return 0, false, false
		}
		if !found {
			s.writeError(w, http.StatusNotFound, "workflow not found")
			return 0, false, false
		}
		info = next
		if info.Version >= want {
			return info.Version, true, true
		}
		if info.Unreachable() {
			s.writeStateVersionUnreachable(w, id, want, info)
			return 0, false, false
		}
		interval = min(interval*2, stateVersionPollMax)
		tick.Reset(interval)
	}
}

func (s *apiServer) writeStateVersionUnreachable(w http.ResponseWriter, id string, want int64, info engine.QueryStateVersionInfo) {
	s.writeJSON(w, http.StatusConflict, map[string]any{
		"error":         "the run is " + info.Status + " and its published state will not change again, so state_version " + strconv.FormatInt(want, 10) + " will not be reached",
		"detail":        "state_version_unreachable",
		"state_version": info.Version,
		"status":        info.Status,
	})
}

func (s *apiServer) writeStateVersionNotReached(w http.ResponseWriter, want int64, info engine.QueryStateVersionInfo, waited time.Duration) {
	s.writeJSON(w, http.StatusConflict, map[string]any{
		"error":         "the run's published state had not reached state_version " + strconv.FormatInt(want, 10) + " when the wait ended; ask again",
		"detail":        "state_version_not_reached",
		"state_version": info.Version,
		"status":        info.Status,
		"waited_ms":     waited.Milliseconds(),
	})
}

// currentStateVersion reads the run's version for a response that reports it, and is called BEFORE the state it will sit beside. found is false when the store keeps no
// version or the run is gone; a response then omits the version rather than reporting a made-up 0.
func (s *apiServer) currentStateVersion(ctx context.Context, st engine.WorkflowStore, id string) (version int64, found bool) {
	reader, ok := st.(engine.QueryStateVersionReader)
	if !ok {
		return 0, false
	}
	info, ok, err := reader.ReadQueryStateVersion(ctx, id)
	if err != nil || !ok {
		return 0, false
	}
	return info.Version, true
}

// stateReplyBody is the sealed body a query-state answer writes.
//
// The two implementations are the two documented wire shapes (QueryStateKeyWire
// and QueryStateMapWire). Sealing it means the builder cannot be handed a body
// that has no state_version to stamp, which is what keeps the body field and the
// X-State-Version header from disagreeing: both are written from one `have` flag
// in one place.
//
// The methods are on POINTER receivers, so a call site passes &QueryStateKeyWire{}
// / &QueryStateMapWire{}. That changes no response bytes -- encoding/json marshals
// *T identically to T -- and the component REGISTRATION stays a value, because
// registerEntry panics on a pointer. Those are different requirements, not a
// contradiction.
type stateReplyBody interface{ setStateVersion(int64) }

// writeStateReply writes a query-state answer with the run's state_version in the body and in X-State-Version, when it is known. A reader that keeps the number can pass it back
// as min_state_version.
func (s *apiServer) writeStateReply(w http.ResponseWriter, body stateReplyBody, version int64, have bool) {
	if have {
		body.setStateVersion(version)
		w.Header().Set("X-State-Version", strconv.FormatInt(version, 10))
	}
	s.writeJSON(w, http.StatusOK, body)
}
