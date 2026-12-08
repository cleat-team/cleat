package main

// cleat#4553, slice 4: `wait` on GET /api/workflows/changes, and the waiter cap (PostgreSQL; a MySQL store and a SQL Server store also implement the reader since cleat#4553's read slices, and their feeds stay off until the sweepers land).
//
// The long-poll shape is copied from promise_wait.go and state_version_wait.go with the same constants, NOT shared:
// a shared helper would collide with cleat#4679 and with the other open work in those two files, so three copies of the
// shape now exist and a shared one is a follow-up. It keeps its own counter (changeFeedWaiters) so a feed wait cannot
// starve a promise wait or a min_state_version wait, and the reverse.
//
// Nothing wakes an HTTP request when a change commits (READ: no LISTEN/NOTIFY anywhere in cmd/cleat-worker), so a waiter
// polls. ONE POLL IS A FULL ReadChanges. On PostgreSQL: an epoch probe on the pool (pg_control_system, pg_control_checkpoint), then
// one RLS transaction (engine/store_change_feed.go), about four round trips and two pool uses. On MySQL: `SELECT @@server_uuid` on the pool, then one READ COMMITTED
// read-only transaction holding one statement (engine/mysql_change_feed_read.go), about five round trips and two pool uses (READ; not measured). On SQL Server: the identity probe on the pool, then one READ COMMITTED transaction holding two statements, the bound and the page (engine/mssql_change_feed_read.go) (READ; not measured; `wait` on SQL Server is UNMEASURED). That is materially more
// than a promise wait's one or two short queries; what that costs at N waiters is MEASURED on PostgreSQL — the table is in
// docs/operations/change-feed.md and in tiers.yaml's change-feed entry, and was not derived here. There is no probe cache: every poll re-reads, so an epoch change, a reset or a switch-off during a wait answers
// at the next poll, not at the end of the wait.

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/engine"
)

const (
	// maxChangeFeedWaitMs is the most a caller may ask to wait, the change feed's maximum (docs/design/change-feed.md
	// section 7). The unit is milliseconds.
	maxChangeFeedWaitMs = 30000

	// The poll interval, copied from promisePollFirst and stateVersionPollFirst.
	changeFeedPollFirst = 10 * time.Millisecond
	changeFeedPollMax   = 100 * time.Millisecond

	// maxChangeFeedWaiters is how many requests one worker parks in a change feed wait at once; the next gets a 429.
	// THE NUMBER IS A GUESS, a round figure copied from maxPromiseWaiters and maxStateVersionWaiters. The slice-4
	// measurement (docs/operations/change-feed.md, and tiers.yaml's change-feed entry) found the 15-connection pool exhausted at 64
	// feed waiters and 256 costing about 12.5 s of process CPU per 20 s with an unrelated read's p95 at 243 ms; the
	// cap is still shipped at 256, because a smaller one is the owner's call (cleat#4679). Per worker, not per tenant.
	maxChangeFeedWaiters = 256
)

// changeFeedWaitParam reads ?wait=<ms>. Absent means 0, an immediate read. ok is false when a 400 has been written. The
// integer is compared, never multiplied into a Duration first: a huge value would wrap and be accepted.
func (s *apiServer) changeFeedWaitParam(w http.ResponseWriter, r *http.Request) (wait time.Duration, ok bool) {
	q := r.URL.Query()
	if !q.Has("wait") {
		return 0, true
	}
	ms, err := strconv.ParseInt(q.Get("wait"), 10, 64)
	if err != nil || ms < 0 || ms > maxChangeFeedWaitMs {
		s.writeError(w, http.StatusBadRequest, "wait must be an integer from 0 to "+strconv.Itoa(maxChangeFeedWaitMs)+" milliseconds (0 reads once and does not wait)")
		return 0, false
	}
	return time.Duration(ms) * time.Millisecond, true
}

// writeChangeFeedReadError is the route's own mapping, extracted so the first read and every poll answer through it
// identically: a switched-off feed is 409, an expired cursor is 410 with the route's resync wording, anything else goes
// through writeStoreError.
func (s *apiServer) writeChangeFeedReadError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, engine.ErrChangeFeedDisabled):
		s.writeChangeFeedError(w, http.StatusConflict, "the change feed is switched off for this database", "change_feed_disabled")
	case errors.Is(err, engine.ErrChangeFeedCursorExpired):
		s.writeChangeFeedError(w, http.StatusGone,
			"the cursor is no longer valid (the feed was reset or restored, the cursor is ahead of it, or it is older than the feed's retention): resync with after=latest, then read the list with include=state, then consume from the cursor `after=latest` returned",
			"change_feed_cursor_expired")
	default:
		s.writeStoreError(w, r, err)
	}
}

// awaitChangeFeedPage performs the read, and the wait when one was asked for and there was nothing to answer with. ok is
// false when a response has been written or the client is gone; the caller answers the page it gets.
//
// `after=latest` never waits: it returns the position at once, so a waiter can take a cursor and then poll from it. A
// first read that has rows answers at once and takes no slot; the slot is taken only by a request that will hold.
func (s *apiServer) awaitChangeFeedPage(w http.ResponseWriter, r *http.Request,
	reader engine.ChangeFeedReader, req engine.ChangeFeedRead, wait time.Duration,
) (page engine.ChangeFeedPage, ok bool) {
	page, err := reader.ReadChanges(r.Context(), req)
	if err != nil {
		s.writeChangeFeedReadError(w, r, err)
		return engine.ChangeFeedPage{}, false
	}
	if len(page.Rows) > 0 || req.Latest || wait <= 0 {
		return page, true
	}

	// Past the immediate answers the request holds a slot until it is answered, and the slot count is bounded.
	limit := int64(maxChangeFeedWaiters)
	if s.changeFeedWaiterCap > 0 {
		limit = int64(s.changeFeedWaiterCap)
	}
	if s.changeFeedWaiters.Add(1) > limit {
		s.changeFeedWaiters.Add(-1)
		w.Header().Set("Retry-After", "1")
		s.writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error":  "this worker is already holding as many change feed waits as it allows; ask again shortly",
			"detail": "change_feed_waiters_exceeded",
		})
		return engine.ChangeFeedPage{}, false
	}
	defer s.changeFeedWaiters.Add(-1) // released on every road, the client leaving included

	ctx := r.Context()
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	interval := changeFeedPollFirst
	tick := time.NewTimer(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			// The client is gone; there is nobody to answer.
			return engine.ChangeFeedPage{}, false
		case <-deadline.C:
			// The bound passed with nothing to answer: 200 with the empty page and the LAST read's `next`, which is the
			// bound (bound, 0) or the low-water floor, never below `after` -- so a consumer resuming from it misses nothing.
			return page, true
		case <-tick.C:
		}
		// A full ReadChanges of the ORIGINAL cursor, every poll, no probe cache: req is never advanced.
		page, err = reader.ReadChanges(ctx, req)
		if err != nil {
			if ctx.Err() != nil {
				return engine.ChangeFeedPage{}, false
			}
			s.writeChangeFeedReadError(w, r, err)
			return engine.ChangeFeedPage{}, false
		}
		if len(page.Rows) > 0 {
			return page, true
		}
		interval = min(interval*2, changeFeedPollMax)
		tick.Reset(interval)
	}
}
