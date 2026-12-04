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
}

// handleQueryEvents handles GET /audit/events.
//
// The answer is a bare JSON array in chain order: chained rows by seq, newest first, then the
// rows written before the chain existed by (timestamp, id), newest first. When more rows follow
// the page, X-Next-Cursor carries the position to resume from.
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

	after, err := parseEventsCursor(q.Get("cursor"), tid)
	if err != nil {
		p.writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// One row more than the page, so that "is there another page" is a fact and not a guess:
	// a full last page must not hand out a cursor to an empty one.
	page := make([]auditEvent, 0, limit+1)
	micros := make([]int64, 0, limit+1)
	fail := func(err error) {
		p.logger.Error("audit-log: query events", "error", err)
		if errors.Is(err, errReadEvents) {
			p.writeError(w, http.StatusInternalServerError, "failed to read audit events")
			return
		}
		p.writeError(w, http.StatusInternalServerError, "failed to query audit events")
	}
	if after.phase != "u" {
		evs, ms, err := p.queryEventsPage(r.Context(), q, tid, true, after, limit+1)
		if err != nil {
			fail(err)
			return
		}
		page, micros = append(page, evs...), append(micros, ms...)
	}
	if len(page) <= limit {
		evs, ms, err := p.queryEventsPage(r.Context(), q, tid, false, after, limit-len(page)+1)
		if err != nil {
			fail(err)
			return
		}
		page, micros = append(page, evs...), append(micros, ms...)
	}
	more := len(page) > limit
	if more {
		page, micros = page[:limit], micros[:limit]
	}
	if more && len(page) > 0 {
		last := page[len(page)-1]
		w.Header().Set(hdrEventsNextCursor, encodeEventsCursor(tid, last.Seq, micros[len(micros)-1], last.ID.String()))
	}
	p.writeJSON(w, http.StatusOK, page)
}

// queryEventsPage reads up to n rows of one phase: the chained rows (seq NOT NULL, by seq
// descending) or the unchained ones (seq NULL, by timestamp then id descending).
func (p *Plugin) queryEventsPage(ctx context.Context, q url.Values, tid uuid.UUID, chained bool,
	after eventsCursor, n int) ([]auditEvent, []int64, error) {

	ts := epochMicrosExpr(p.dialect, "timestamp")
	args := []any{tid}
	// Placeholders are numbered in the order they appear in the text: MySQL binds `?` by
	// appearance (see exportPage).
	next := func(v any) string { args = append(args, v); return fmt.Sprintf("$%d", len(args)) }
	// The events routes read the access stream. S1 adds no stream parameter to a route;
	// the cursor carries its stream in S2.
	where := []string{"tenant_id = $1", "stream = " + next(streamAccess)}

	if method := q.Get("method"); method != "" {
		where = append(where, "method = "+next(method))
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
		where = append(where, "method = "+next(workflowEventMethod), "user_id = "+next(q.Get("run_id")))
	}

	if chained {
		where = append(where, "seq IS NOT NULL")
		if after.phase == "c" {
			where = append(where, "seq < "+next(after.seq))
		}
	} else {
		where = append(where, "seq IS NULL")
		if after.phase == "u" {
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
		_ = json.Unmarshal(metadataJSON, &e.Metadata)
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
