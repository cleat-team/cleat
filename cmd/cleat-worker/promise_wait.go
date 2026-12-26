package main

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4513. GET /api/workflows/:id/promises/:promiseId reads ONE promise, as an element of GET /api/workflows/:id/promises, and with `wait=<ms>` holds the request until the promise
// is no longer pending or the bound passes. An update answers 202 with a promise id; this is how the caller learns the outcome in one request.
//
// Nothing wakes an HTTP request when a promise settles (READ: ResolvePromise and RejectPromise, engine/store_promises.go, write the row and wake the RUN's worker, not a waiting request), so the wait polls the promise row, in the shape
// of state_version_wait.go and with the same constants copied, not shared. A waiter costs a goroutine that is almost always asleep and, on a wake that finds the promise still
// pending, TWO short queries (the promise row and the run's row; READ: the loop below), one more than a min_state_version wait. Not measured: see the PR for cleat#4552's poll-cost measurement. No LISTEN/NOTIFY.
//
// What a caller can be told:
//
//	200  the promise: settled (resolved or rejected) as soon as it is, or still pending when the bound passed. Pending is a valid state of a promise, so it is an answer and
//	     not a failure: the caller asks again. A pending answer carries X-Run-Status when the store can read the run.
//	404  there is no such run, or the promise does not belong to it.
//	429  too many promise waits are parked already; Retry-After says when to ask again.
//	400  wait is not an integer from 0 to 30000.
const (
	// maxPromiseWaitMs is the most a caller may ask to wait, the change feed's maximum (docs/design/change-feed.md section 7). The unit is milliseconds.
	maxPromiseWaitMs = 30000

	// The poll interval, copied from stateVersionPollFirst and stateVersionPollMax.
	promisePollFirst = 10 * time.Millisecond
	promisePollMax   = 100 * time.Millisecond

	// promiseSettledRunGrace is how long a wait goes on after it first sees the run settled with the promise still pending. The sweep that rejects a stranded update promise
	// runs AFTER the run's final status is written (READ: cmd/cleat-worker/setup.go notifyTerminal and failStrandedUpdates, called from it), so answering at the first sight of a settled run would race it. THE NUMBER IS A GUESS, not a measurement.
	promiseSettledRunGrace = time.Second

	// maxPromiseWaiters is how many requests one worker parks in a promise wait at once; the next gets a 429. THE NUMBER IS A GUESS, a round figure as maxStateVersionWaiters.
	// It is a counter of its own, so a promise wait cannot starve a min_state_version wait and the reverse.
	maxPromiseWaiters = 256
)

// promiseWaitParam reads ?wait=<ms>. Absent means 0, an immediate read. ok is false when a 400 has been written. The integer is compared, never multiplied into a Duration first:
// a huge value would wrap and be accepted.
func (s *apiServer) promiseWaitParam(w http.ResponseWriter, r *http.Request) (wait time.Duration, ok bool) {
	q := r.URL.Query()
	if !q.Has("wait") {
		return 0, true
	}
	ms, err := strconv.ParseInt(q.Get("wait"), 10, 64)
	if err != nil || ms < 0 || ms > maxPromiseWaitMs {
		s.writeError(w, http.StatusBadRequest, "wait must be an integer from 0 to "+strconv.Itoa(maxPromiseWaitMs)+" milliseconds (0 reads once and does not wait)")
		return 0, false
	}
	return time.Duration(ms) * time.Millisecond, true
}

// findPromise is ListPromises filtered on the id. It is the one read that can say a promise is not this run's: GetPromise answers ("pending", "", "", nil) for a row that does not
// exist (READ: engine/store_promises.go GetPromise on ErrNoRows; the MySQL and SQL Server methods in mysql_ops.go and mssql_signals_promises.go likewise, not run), so it cannot tell a missing promise from a pending one.
func findPromise(ctx context.Context, st engine.WorkflowStore, id, promiseID string) (engine.PromiseInfo, bool, error) {
	all, err := st.ListPromises(ctx, id)
	if err != nil {
		return engine.PromiseInfo{}, false, err
	}
	for _, p := range all {
		if p.PromiseID == promiseID {
			return p, true, nil
		}
	}
	return engine.PromiseInfo{}, false, nil
}

// runStatus reads the run's status through the one-row QueryStateVersionReader. known is false when the store has no such reader.
func runStatus(ctx context.Context, st engine.WorkflowStore, id string) (info engine.QueryStateVersionInfo, found, known bool, err error) {
	reader, can := st.(engine.QueryStateVersionReader)
	if !can {
		return info, false, false, nil
	}
	info, found, err = reader.ReadQueryStateVersion(ctx, id)
	return info, found, true, err
}

// handleGetPromise handles GET /api/workflows/:id/promises/:promiseId[?wait=<ms>].
func (s *apiServer) handleGetPromise(w http.ResponseWriter, r *http.Request, id, promiseID string) {
	st, ok := s.scopedStore(w, r)
	if !ok {
		return
	}
	if !s.runExists(w, r, st, id) {
		return
	}
	// After the access checks, as min_state_version: an unauthenticated request with a bad wait is a 401, not a 400.
	wait, ok := s.promiseWaitParam(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	// answer writes the promise; a pending one carries the run's status when it can be read. A failure to read the run does not fail an otherwise good read.
	answer := func(p engine.PromiseInfo) {
		if p.Status == "pending" {
			if info, found, known, err := runStatus(ctx, st, id); err == nil && found && known {
				w.Header().Set("X-Run-Status", info.Status)
			}
		}
		s.writeJSON(w, http.StatusOK, promiseInfoWireFrom(p))
	}
	// finish re-reads the promise and answers with what it holds, after whatever ended the wait.
	finish := func() {
		p, found, err := findPromise(ctx, st, id, promiseID)
		if err != nil {
			if ctx.Err() == nil {
				s.writeStoreError(w, r, err)
			}
			return
		}
		if !found {
			s.writeError(w, http.StatusNotFound, "no such promise for this workflow")
			return
		}
		answer(p)
	}

	p, found, err := findPromise(ctx, st, id, promiseID)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if !found {
		s.writeError(w, http.StatusNotFound, "no such promise for this workflow")
		return
	}
	if p.Status != "pending" || wait <= 0 {
		answer(p)
		return
	}

	// Past the immediate answers the request holds a slot until it is answered, and the slot count is bounded.
	limit := int64(maxPromiseWaiters)
	if s.promiseWaiterCap > 0 {
		limit = int64(s.promiseWaiterCap)
	}
	if s.promiseWaiters.Add(1) > limit {
		s.promiseWaiters.Add(-1)
		w.Header().Set("Retry-After", "1")
		s.writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":  "this worker is already holding as many promise waits as it allows; ask again shortly",
			"detail": "promise_waiters_exceeded",
		})
		return
	}
	defer s.promiseWaiters.Add(-1)

	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	interval := promisePollFirst
	tick := time.NewTimer(interval)
	defer tick.Stop()
	var settledAt time.Time // when the run was first seen settled with the promise pending
	for {
		select {
		case <-ctx.Done():
			// The client is gone; there is nobody to answer.
			return
		case <-deadline.C:
			finish()
			return
		case <-tick.C:
		}
		// READ: engine/store_promises.go GetPromise returns the decrypt error of a result it cannot open, where ListPromises (findPromise) logs and continues. So a promise that settles
		// mid-wait with such a result is a 500/503 here and a 200 from the immediate read and the list. Not fixed; see the PR's findings.
		status, _, _, err := st.GetPromise(ctx, id, promiseID)
		if err != nil {
			if ctx.Err() == nil {
				s.writeStoreError(w, r, err)
			}
			return
		}
		if status != "pending" {
			finish()
			return
		}
		info, found, known, err := runStatus(ctx, st, id)
		if err != nil {
			if ctx.Err() == nil {
				s.writeAccessCheckUnavailable(w, r, "the run", err)
			}
			return
		}
		if known && !found {
			s.writeError(w, http.StatusNotFound, "workflow not found")
			return
		}
		// A settled run cannot settle the promise any more, except by the sweep that follows its final status; "terminating" can still, in its defer phase, so it is not settled here (READ: engine/query_state_version.go Unreachable is isSettledStatus).
		if known && info.Unreachable() {
			if settledAt.IsZero() {
				settledAt = time.Now()
			}
			if time.Since(settledAt) >= promiseSettledRunGrace {
				finish()
				return
			}
		}
		interval = min(interval*2, promisePollMax)
		tick.Reset(interval)
	}
}
