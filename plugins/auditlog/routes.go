package auditlog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// auditEvent represents a single audit event for JSON serialisation.
type auditEvent struct {
	ID         uuid.UUID      `json:"id"`
	Seq        *int64         `json:"seq"`
	TenantID   uuid.UUID      `json:"tenant_id"`
	Timestamp  time.Time      `json:"timestamp"`
	Method     string         `json:"method"`
	Path       string         `json:"path"`
	StatusCode int            `json:"status_code"`
	UserID     string         `json:"user_id"`
	IPAddress  string         `json:"ip_address"`
	UserAgent  string         `json:"user_agent"`
	DurationMs int            `json:"duration_ms"`
	Metadata   map[string]any `json:"metadata"`
	// MetadataSealed is true only when metadata is a sealed envelope this
	// request could not open (cleat#4550); Metadata then holds the envelope.
	MetadataSealed bool `json:"metadata_sealed,omitempty"`
}

// errBadStream refuses a stream parameter that names no chain.
var errBadStream = errors.New(`stream must be "access" or "domain"`)

// parseStream validates a stream name. Empty means "access", which is what every read did
// before the log had two chains.
func parseStream(s string) (string, error) {
	switch s {
	case "", streamAccess:
		return streamAccess, nil
	case streamDomain:
		return streamDomain, nil
	}
	return "", errBadStream
}

// resolveEventsStream applies GET /audit/events' per-filter default and refuses a
// contradiction. `run_id` and `method=workflow:record_event` ask for a run's workflow
// events, which live in the domain chain; every other filter, and no filter at all, asks
// for the access chain. An explicit `stream=access` beside one of those is a request that
// cannot be answered honestly, so it is a 400 rather than a silently empty page.
func resolveEventsStream(q url.Values) (string, error) {
	wantsDomain := q.Has("run_id") || q.Get("method") == workflowEventMethod
	if s := q.Get("stream"); s != "" {
		stream, err := parseStream(s)
		if err != nil {
			return "", err
		}
		if stream == streamAccess && wantsDomain {
			return "", errors.New("stream=access cannot be combined with run_id= or method=workflow:record_event, which read the domain chain")
		}
		return stream, nil
	}
	if wantsDomain {
		return streamDomain, nil
	}
	return streamAccess, nil
}

// eventsPhase is one pass of the four-phase paging order: chained or unchained rows of the
// resolved stream, or (domain reads only) the access chain's pre-split
// `workflow:record_event` rows.
type eventsPhase struct{ chained, legacy bool }

// phasesFor is the paging order. A domain read ends with the access chain's legacy rows:
// they cannot move to the domain chain, because a moved row breaks its hash.
func phasesFor(stream string) []eventsPhase {
	ps := []eventsPhase{{chained: true}, {chained: false}}
	if stream == streamDomain {
		ps = append(ps, eventsPhase{chained: true, legacy: true}, eventsPhase{chained: false, legacy: true})
	}
	return ps
}

// phaseStream is the stream a phase reads: the request's resolved stream for the stream's
// own phases, and the ACCESS chain for the legacy ones. The pre-split workflow rows cannot
// move: a moved row breaks its hash.
func phaseStream(resolved string, ph eventsPhase) string {
	if ph.legacy {
		return streamAccess
	}
	return resolved
}

// handleQueryEvents handles GET /audit/events.
//
// The answer is a bare JSON array in chain order: chained rows by seq, newest first, then the
// rows written before the chain existed by (timestamp, id), newest first. A domain read
// follows with the access chain's pre-split workflow rows. When more rows follow the page,
// X-Next-Cursor carries the position to resume from.
func (p *Plugin) handleQueryEvents(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, http.StatusUnauthorized, "tenant required")
		return
	}

	q := r.URL.Query()

	limit := 100
	if limitStr := q.Get("limit"); limitStr != "" {
		if v, err := strconv.Atoi(limitStr); err == nil && v > 0 {
			limit = v
			if limit > 1000 {
				limit = 1000
			}
		}
	}

	stream, err := resolveEventsStream(q)
	if err != nil {
		p.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	after, err := parseEventsCursor(q.Get("cursor"), tid)
	if err != nil {
		p.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// A cursor names the chain it was issued on. Continuing another chain's position at
	// this chain's seq is a wrong answer, not an error, so it is refused here.
	if after.phase != "" && after.stream != stream {
		p.writeError(w, http.StatusBadRequest, errEventsCursorOtherStream.Error())
		return
	}

	// One row more than the page, so that "is there another page" is a fact and not a guess:
	// a full last page must not hand out a cursor to an empty one.
	page := make([]auditEvent, 0, limit+1)
	micros := make([]int64, 0, limit+1)
	// rowPhase records which phase each returned row came from. The cursor's `legacy` flag
	// must come from the phase of the last KEPT row, never from the phase just probed: a
	// probe row is truncated away, and encoding its phase would resume the wrong chain.
	rowPhase := make([]eventsPhase, 0, limit+1)
	fail := func(err error) {
		p.logger.Error("audit-log: query events", "error", err)
		if errors.Is(err, errReadEvents) {
			p.writeError(w, http.StatusInternalServerError, "failed to read audit events")
			return
		}
		p.writeError(w, http.StatusInternalServerError, "failed to query audit events")
	}

	phases := phasesFor(stream)
	start := 0
	if after.phase != "" { // resume at the phase the cursor names; earlier phases are already read
		found := false
		for i, ph := range phases {
			if ph.chained == (after.phase == "c") && ph.legacy == after.legacy {
				start, found = i, true
				break
			}
		}
		if !found {
			p.writeError(w, http.StatusBadRequest, errEventsCursorMalformed.Error())
			return
		}
	}

	more := false
	for i := start; i < len(phases); i++ {
		ph := phases[i]
		// want may be 0; a later row still means another page, so the probe runs anyway.
		want := limit - len(page)
		evs, ms, err := p.queryEventsPage(r.Context(), q, tid, phaseStream(stream, ph),
			ph.legacy, ph.chained, after, want+1)
		if err != nil {
			fail(err)
			return
		}
		page, micros = append(page, evs...), append(micros, ms...)
		for range evs {
			rowPhase = append(rowPhase, ph)
		}
		if len(page) > limit { // the extra row is the probe: drop it, and stop
			page, micros, rowPhase = page[:limit], micros[:limit], rowPhase[:limit]
			more = true
			break
		}
	}
	if more {
		last := page[limit-1]
		lp := rowPhase[limit-1]
		w.Header().Set(hdrEventsNextCursor,
			encodeEventsCursor(tid, stream, lp.legacy, last.Seq, micros[limit-1], last.ID.String()))
	}
	sealedRows := 0
	for _, e := range page {
		if e.MetadataSealed {
			sealedRows++
		}
	}
	if sealedRows > 0 {
		p.logger.Warn("audit-log: sealed details could not be opened", "tenant", tid, "rows", sealedRows)
	}
	p.writeJSON(w, http.StatusOK, page)
}

// queryEventsPage reads up to n rows of one phase: the chained rows (seq NOT NULL, by seq
// descending) or the unchained ones (seq NULL, by timestamp then id descending), of the
// named stream. legacy adds the `workflow:record_event` predicate and reads a run's id from
// `user_id` rather than the `run_id` column, because a pre-split row cannot be moved.
func (p *Plugin) queryEventsPage(ctx context.Context, q url.Values, tid uuid.UUID, stream string,
	legacy, chained bool, after eventsCursor, n int) ([]auditEvent, []int64, error) {

	ts := epochMicrosExpr(p.dialect, "timestamp")
	args := []any{tid}
	// Placeholders are numbered in the order they appear in the text: MySQL binds `?` by
	// appearance (see exportPage).
	next := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
	where := []string{"tenant_id = $1", "stream = " + next(stream)}

	if method := q.Get("method"); method != "" && !(legacy && method == workflowEventMethod) {
		where = append(where, "method = "+next(method))
	}
	if legacy {
		where = append(where, "method = "+next(workflowEventMethod))
	}
	if path := q.Get("path"); path != "" {
		where = append(where, "path = "+next(path))
	}
	if statusStr := q.Get("status"); statusStr != "" {
		if status, err := strconv.Atoi(statusStr); err == nil {
			where = append(where, "status_code = "+next(status))
		}
	}
	if fromStr := q.Get("from"); fromStr != "" {
		if from, err := time.Parse(time.RFC3339, fromStr); err == nil {
			where = append(where, "timestamp >= "+next(from))
		}
	}
	if toStr := q.Get("to"); toStr != "" {
		if to, err := time.Parse(time.RFC3339, toStr); err == nil {
			where = append(where, "timestamp <= "+next(to))
		}
	}
	// A present but empty user_id or run_id filters, it is not "absent": run_id= answers
	// [] (a workflow row's user_id is never empty) rather than the tenant's whole log, and
	// user_id= answers the rows nobody vouched for (the middleware stores "", not NULL).
	if q.Has("user_id") {
		where = append(where, "user_id = "+next(q.Get("user_id")))
	}
	if q.Has("run_id") {
		if legacy {
			// Today's predicate: a pre-split workflow row stores the run in user_id, and
			// moving it would break its hash.
			where = append(where, "method = "+next(workflowEventMethod), "user_id = "+next(q.Get("run_id")))
		} else {
			where = append(where, "run_id = "+next(q.Get("run_id")))
		}
	}

	// The resume predicate belongs to the phase that issued the cursor, not to every phase
	// of the same shape: the two chains number their rows independently.
	if chained {
		where = append(where, "seq IS NOT NULL")
		if after.phase == "c" && after.legacy == legacy {
			where = append(where, "seq < "+next(after.seq))
		}
	} else {
		where = append(where, "seq IS NULL")
		if after.phase == "u" && after.legacy == legacy {
			a, b, c := next(after.micros), next(after.micros), next(after.id)
			where = append(where, fmt.Sprintf("(%s < %s OR (%s = %s AND id < %s))", ts, a, ts, b, c))
		}
	}
	order := "seq DESC"
	if !chained {
		order = ts + " DESC, id DESC"
	}

	query := fmt.Sprintf(`
		SELECT id, tenant_id, timestamp, method, path, status_code, user_id,
		       ip_address, user_agent, duration_ms, metadata, seq, %s
		FROM audit_events
		WHERE %s
		ORDER BY %s %s`, ts, strings.Join(where, " AND "), order, plugin.LimitClause(next(n), p.dialect))

	rows, err := p.db.Query(ctx, query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()

	var evs []auditEvent
	var ms []int64
	for rows.Next() {
		var (
			e                 auditEvent
			metadataJSON      []byte
			status, dur, seq  sql.NullInt64
			userID, ip, agent sql.NullString
			micros            int64
		)
		if err := plugin.ScanRow(rows,
			&e.ID, &e.TenantID, &e.Timestamp, &e.Method, &e.Path,
			&status, &userID, &ip, &agent, &dur, &metadataJSON, &seq, &micros,
		); err != nil {
			return nil, nil, fmt.Errorf("%w: scan: %v", errReadEvents, err)
		}
		e.StatusCode, e.DurationMs = int(status.Int64), int(dur.Int64)
		e.UserID, e.IPAddress, e.UserAgent = userID.String, ip.String, agent.String
		if seq.Valid {
			v := seq.Int64
			e.Seq = &v
		}
		e.Metadata, e.MetadataSealed = p.openMetadata(ctx, metadataJSON)
		evs, ms = append(evs, e), append(ms, micros)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", errReadEvents, err)
	}
	return evs, ms, nil
}

// ---- helpers ----

func (p *Plugin) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func (p *Plugin) writeError(w http.ResponseWriter, status int, msg string) {
	p.writeJSON(w, status, map[string]string{"error": msg})
}
