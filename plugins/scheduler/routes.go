package scheduler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

func (p *Plugin) RegisterRoutes(mux plugin.Router) error {
	if mux == nil {
		return fmt.Errorf("scheduler: nil mux")
	}
	mux.HandleFunc("POST /schedules", p.handleCreate)
	mux.HandleFunc("GET /schedules", p.handleList)
	mux.HandleFunc("GET /schedules/{id}", p.handleGet)
	mux.HandleFunc("PUT /schedules/{id}", p.handleUpdate)
	mux.HandleFunc("DELETE /schedules/{id}", p.handleDelete)
	mux.HandleFunc("POST /schedules/{id}/trigger", p.handleTrigger)
	mux.HandleFunc("POST /schedules/{id}/set-enabled-guarded", p.handleSetEnabledGuarded)
	return nil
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

// schedule represents a single schedule row.
type schedule struct {
	ID           uuid.UUID  `json:"id"`
	Name         string     `json:"name"`
	Cron         string     `json:"cron"`
	WorkflowName string     `json:"workflow_name"`
	Input        []byte     `json:"input"`
	Enabled      bool       `json:"enabled"`
	LastRunAt    *time.Time `json:"last_run_at,omitempty"`
	NextRunAt    *time.Time `json:"next_run_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// createScheduleRequest is the JSON body for creating a schedule.
type createScheduleRequest struct {
	Name         string          `json:"name"`
	Cron         string          `json:"cron"`
	WorkflowName string          `json:"workflow_name"`
	Input        json.RawMessage `json:"input,omitempty"`
	Enabled      *bool           `json:"enabled,omitempty"`
}

// updateScheduleRequest is the JSON body for updating a schedule.
type updateScheduleRequest struct {
	Name         *string          `json:"name,omitempty"`
	Cron         *string          `json:"cron,omitempty"`
	WorkflowName *string          `json:"workflow_name,omitempty"`
	Input        *json.RawMessage `json:"input,omitempty"`
	Enabled      *bool            `json:"enabled,omitempty"`
}

// ---- POST /schedules ----

func (p *Plugin) handleCreate(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	var req createScheduleRequest
	if !plugin.ReadJSONBody(w, r, &req) {
		return
	}

	if req.Name == "" {
		p.writeError(w, 400, "name is required")
		return
	}
	if req.Cron == "" {
		p.writeError(w, 400, "cron is required")
		return
	}
	if req.WorkflowName == "" {
		p.writeError(w, 400, "workflow_name is required")
		return
	}

	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	// Validate the cron expression by computing the next run.
	now := time.Now()
	next := nextRun(req.Cron, now)
	if next.IsZero() {
		p.writeError(w, 400, "invalid cron expression or no future match found")
		return
	}

	inputBytes := []byte("{}")
	if len(req.Input) > 0 {
		inputBytes = req.Input
	}

	id := uuid.New()

	_, err := p.db.Exec(r.Context(), `
		INSERT INTO schedules (tenant_id, id, name, cron, workflow_name, input, enabled, next_run_at, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now(), now())
	`, tid, id, req.Name, req.Cron, req.WorkflowName, inputBytes, enabled, next)
	if err != nil {
		p.logger.Error("scheduler: create", "error", err)
		p.writeError(w, 500, "failed to create schedule")
		return
	}

	p.logger.Info("scheduler: created", "id", id, "tenant", tid, "name", req.Name)

	p.writeJSON(w, 201, map[string]any{
		"id":          id,
		"name":        req.Name,
		"cron":        req.Cron,
		"enabled":     enabled,
		"next_run_at": next,
	})
}

// ---- GET /schedules ----

func (p *Plugin) handleList(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	// X-Cleat-Schedules-Guarded (cleat#3552 S5e-4): acquire before the read, mark after it and before the status, release
	// on every path. The wiring input is the host's own co-location verdict, the acquire input the host's gate; a host that
	// sets neither never marks, and a 500 below never does.
	var acquire func(context.Context) plugin.ScheduleCoverage
	wired := p.env != nil && p.env.GuardedWriteLockColocated
	if p.env != nil {
		acquire = p.env.AcquireScheduleCoverage
	}
	cov := plugin.AcquireScheduleListingCoverage(r.Context(), wired, acquire)
	defer cov.Release(r.Context())

	rows, err := p.db.Query(r.Context(), `
		SELECT id, name, cron, workflow_name, input, enabled, last_run_at, next_run_at, created_at, updated_at
		FROM schedules
		WHERE tenant_id = $1
		ORDER BY created_at DESC
	`, tid)
	if err != nil {
		p.logger.Error("scheduler: list", "error", err)
		p.writeError(w, 500, "failed to list schedules")
		return
	}
	defer rows.Close()

	schedules := make([]schedule, 0)
	for rows.Next() {
		var s schedule
		err := plugin.ScanRow(rows,
			&s.ID, &s.Name, &s.Cron, &s.WorkflowName,
			&s.Input, &s.Enabled, &s.LastRunAt, &s.NextRunAt,
			&s.CreatedAt, &s.UpdatedAt,
		)
		if err != nil {
			p.logger.Error("scheduler: scan row", "error", err)
			p.writeError(w, http.StatusInternalServerError, "failed to list schedules")
			return
		}
		schedules = append(schedules, s)
	}
	if err := rows.Err(); err != nil {
		p.logger.Error("scheduler: iterate schedules", "error", err)
		p.writeError(w, http.StatusInternalServerError, "failed to list schedules")
		return
	}

	cov.MarkIfCovered(r.Context(), w.Header())
	p.writeJSON(w, 200, schedules)
}

// ---- GET /schedules/{id} ----

func (p *Plugin) handleGet(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid schedule id")
		return
	}

	var s schedule
	err = plugin.ScanRow(p.db.QueryRow(r.Context(), `
		SELECT id, name, cron, workflow_name, input, enabled, last_run_at, next_run_at, created_at, updated_at
		FROM schedules
		WHERE id = $1 AND tenant_id = $2
	`, id, tid),
		&s.ID, &s.Name, &s.Cron, &s.WorkflowName,
		&s.Input, &s.Enabled, &s.LastRunAt, &s.NextRunAt,
		&s.CreatedAt, &s.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		p.writeError(w, 404, "schedule not found")
		return
	}
	if err != nil {
		p.logger.Error("scheduler: get", "id", id, "error", err)
		p.writeError(w, 500, "failed to get schedule")
		return
	}

	p.writeJSON(w, 200, s)
}

// ---- PUT /schedules/{id} ----

func (p *Plugin) handleUpdate(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid schedule id")
		return
	}

	var req updateScheduleRequest
	if !plugin.ReadJSONBody(w, r, &req) {
		return
	}

	// Fetch the existing schedule to determine the cron expression.
	var currentCron string
	var currentEnabled bool
	err = p.db.QueryRow(r.Context(), `
		SELECT cron, enabled FROM schedules WHERE id = $1 AND tenant_id = $2
	`, id, tid).Scan(&currentCron, &currentEnabled)
	if errors.Is(err, sql.ErrNoRows) {
		p.writeError(w, 404, "schedule not found")
		return
	}
	if err != nil {
		p.logger.Error("scheduler: update fetch", "id", id, "error", err)
		p.writeError(w, 500, "failed to update schedule")
		return
	}

	cron := currentCron
	if req.Cron != nil {
		cron = *req.Cron
	}

	enabled := currentEnabled
	if req.Enabled != nil {
		enabled = *req.Enabled
	}

	// Recalculate next_run_at if cron or enabled changed.
	var nextRunVal *time.Time
	if (req.Cron != nil) || (req.Enabled != nil) {
		if enabled {
			nxt := nextRun(cron, time.Now())
			if nxt.IsZero() {
				p.writeError(w, 400, "invalid cron expression or no future match found")
				return
			}
			nextRunVal = &nxt
		}
	}

	// Build dynamic UPDATE query.
	query := `UPDATE schedules SET updated_at = now()`
	args := []any{}
	argIdx := 1

	if req.Name != nil {
		query += fmt.Sprintf(", name = $%d", argIdx)
		args = append(args, *req.Name)
		argIdx++
	}
	if req.Cron != nil {
		query += fmt.Sprintf(", cron = $%d", argIdx)
		args = append(args, *req.Cron)
		argIdx++
	}
	if req.WorkflowName != nil {
		query += fmt.Sprintf(", workflow_name = $%d", argIdx)
		args = append(args, *req.WorkflowName)
		argIdx++
	}
	if req.Input != nil {
		query += fmt.Sprintf(", input = $%d", argIdx)
		args = append(args, []byte(*req.Input))
		argIdx++
	}
	if req.Enabled != nil {
		query += fmt.Sprintf(", enabled = $%d", argIdx)
		args = append(args, *req.Enabled)
		argIdx++
	}
	if nextRunVal != nil {
		query += fmt.Sprintf(", next_run_at = $%d", argIdx)
		args = append(args, *nextRunVal)
		argIdx++
	}

	query += fmt.Sprintf(" WHERE id = $%d AND tenant_id = $%d", argIdx, argIdx+1)
	args = append(args, id, tid)

	rows, err := p.db.Exec(r.Context(), query, args...)
	if err != nil {
		p.logger.Error("scheduler: update", "id", id, "error", err)
		p.writeError(w, 500, "failed to update schedule")
		return
	}
	if rows == 0 {
		// The existence read above found this schedule, so 0 rows is one of two things and only one of them is
		// "gone". Deleted between that read and this write: the UPDATE matched nothing and said nothing, and
		// the handler used to answer 200 for a schedule that no longer exists (cleat#3551). Or changed nothing:
		// PostgreSQL and SQL Server count the rows MATCHED, but MySQL counts rows CHANGED, and its now() has
		// second precision, so a PUT that assigns the values the row already holds, inside a second of its last
		// update, affects 0 rows for a schedule that exists (cleat#3541, cleat#3550). Ask, rather than infer.
		var one int
		err := p.db.QueryRow(r.Context(), `
			SELECT 1 FROM schedules WHERE id = $1 AND tenant_id = $2
		`, id, tid).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			p.writeError(w, 404, "schedule not found")
			return
		}
		if err != nil {
			p.logger.Error("scheduler: update existence check", "id", id, "error", err)
			p.writeError(w, 500, "failed to update schedule")
			return
		}
	}

	p.logger.Info("scheduler: updated", "id", id, "tenant", tid)
	p.writeJSON(w, 200, map[string]string{"status": "updated"})
}

// ---- DELETE /schedules/{id} ----

func (p *Plugin) handleDelete(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid schedule id")
		return
	}

	rows, err := p.db.Exec(r.Context(), `
		DELETE FROM schedules WHERE id = $1 AND tenant_id = $2
	`, id, tid)
	if err != nil {
		p.logger.Error("scheduler: delete", "id", id, "error", err)
		p.writeError(w, 500, "failed to delete schedule")
		return
	}
	if rows == 0 {
		p.writeError(w, 404, "schedule not found")
		return
	}

	p.logger.Info("scheduler: deleted", "id", id, "tenant", tid)
	w.WriteHeader(http.StatusNoContent)
}

// ---- POST /schedules/{id}/trigger ----

func (p *Plugin) handleTrigger(w http.ResponseWriter, r *http.Request) {
	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, 401, "tenant required")
		return
	}

	idStr := r.PathValue("id")
	id, err := uuid.Parse(idStr)
	if err != nil {
		p.writeError(w, 400, "invalid schedule id")
		return
	}

	var name, cron, workflowName string
	var inputBytes []byte
	err = p.db.QueryRow(r.Context(), `
		SELECT name, cron, workflow_name, input FROM schedules WHERE id = $1 AND tenant_id = $2
	`, id, tid).Scan(&name, &cron, &workflowName, &inputBytes)
	if errors.Is(err, sql.ErrNoRows) {
		p.writeError(w, 404, "schedule not found")
		return
	}
	if err != nil {
		p.logger.Error("scheduler: trigger fetch", "id", id, "error", err)
		p.writeError(w, 500, "failed to trigger schedule")
		return
	}

	// Log the trigger as a one-off run. In production this would enqueue
	// a workflow execution. For now, record the trigger event.
	p.logger.Info("scheduler: triggered",
		"id", id,
		"tenant", tid,
		"name", name,
		"workflow", workflowName,
		"input", string(inputBytes),
	)

	p.writeJSON(w, 200, map[string]any{
		"status":        "triggered",
		"schedule_id":   id,
		"workflow_name": workflowName,
	})
}

// ---- POST /schedules/{id}/set-enabled-guarded (cleat#3552 S5e) ----

// tenantIncarnationHeader is the worker's X-Cleat-Tenant-Incarnation (cmd/cleat-worker/guarded_incarnation.go): the incarnation of the tenant the authenticating key resolved to. The plugin
// cannot import the worker's constant, so a misspelling here is caught by the worker's tests, which read the header through that one.
const tenantIncarnationHeader = "X-Cleat-Tenant-Incarnation"

// guardedPluginReply holds a handler's reply until the handler returns, then writes it with `"guarded": true` added to its JSON object body: the plugin-side equivalent of the
// worker's guardedReplyWriter, which a plugin cannot use. It wraps the ResponseWriter at the TOP of the handler so that a reply written by plugin.ReadBody (its 413 and 400) is marked
// too. A body that is not a JSON object is passed through untouched.
type guardedPluginReply struct {
	w      http.ResponseWriter
	status int
	buf    bytes.Buffer
}

func (g *guardedPluginReply) Header() http.Header { return g.w.Header() }

func (g *guardedPluginReply) WriteHeader(code int) {
	if g.status == 0 {
		g.status = code
	}
}

func (g *guardedPluginReply) Write(b []byte) (int, error) {
	if g.status == 0 {
		g.status = http.StatusOK
	}
	return g.buf.Write(b)
}

func (g *guardedPluginReply) finish() {
	if g.status == 0 {
		return
	}
	g.w.Header().Del("Content-Length")
	var obj map[string]json.RawMessage
	if json.Unmarshal(g.buf.Bytes(), &obj) == nil && obj != nil {
		obj["guarded"] = json.RawMessage("true")
		if out, err := json.Marshal(obj); err == nil {
			g.w.Header().Set("Content-Type", "application/json")
			g.w.WriteHeader(g.status)
			g.w.Write(out)
			return
		}
	}
	g.w.WriteHeader(g.status)
	g.w.Write(g.buf.Bytes())
}

// guardedRefusal writes a guarded error body: {"error"} and, where the refusal has a machine-readable name, `detail`. `guarded` is added when the reply is finished. It is used instead of
// writeError, which writes {"error"} alone.
func (p *Plugin) guardedRefusal(w http.ResponseWriter, status int, msg, detail string) {
	body := map[string]string{"error": msg}
	if detail != "" {
		body["detail"] = detail
	}
	p.writeJSON(w, status, body)
}

// setEnabledGuardedRequest is the body of the route: both fields required. Pointers, so that ABSENT and null are told from false and 0.
type setEnabledGuardedRequest struct {
	Enabled     *bool  `json:"enabled"`
	Incarnation *int64 `json:"incarnation"`
}

// decodeSetEnabledGuarded is the strict decode of the route's body: one object, no unknown field, nothing after it,
// both fields present and not null (the pointer fields: an absent key and a `null` both leave them nil, which a
// bool or an int64 could not tell from false and 0), and an incarnation of at least 1 (the sequence starts at 1:
// migrations/postgres/032). plugin.ReadJSONBody is not used for this: it accepts unknown fields.
func decodeSetEnabledGuarded(raw []byte) (enabled bool, incarnation int64, err error) {
	var req setEnabledGuardedRequest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return false, 0, errors.New("invalid request body: expected {\"enabled\": <bool>, \"incarnation\": <integer>}")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return false, 0, errors.New("invalid request body: one JSON object expected")
	}
	switch {
	case req.Enabled == nil:
		return false, 0, errors.New("enabled is required")
	case req.Incarnation == nil:
		return false, 0, errors.New("incarnation is required")
	case *req.Incarnation <= 0:
		return false, 0, errors.New("incarnation is required and must be a positive integer")
	}
	return *req.Enabled, *req.Incarnation, nil
}

// lockAbsent reports an error that says the lock function or its table is not in this database, by CODE and never by driver text: PostgreSQL 42883 and 42P01, SQL Server 2812 and 208.
func lockAbsent(err error) bool {
	var pg interface{ SQLState() string }
	var ms interface{ SQLErrorNumber() int32 }
	switch {
	case errors.As(err, &pg):
		s := pg.SQLState()
		return s == "42883" || s == "42P01"
	case errors.As(err, &ms):
		n := ms.SQLErrorNumber()
		return n == 2812 || n == 208
	}
	return false
}

// handleSetEnabledGuarded enables or disables one schedule, refused unless the tenant the request authenticated as still holds its id, decided under the tenant's admin.tenants row lock
// in the transaction that writes (cleat#3552 S5e). It is the worker's core route with the plugin's own tables.
//
// EVERY REPLY CARRIES `"guarded": true` and, when the key resolved to one, X-Cleat-Tenant-Incarnation. Order, and nothing past a refusal has run:
//
//  1. MySQL: 501, no `detail`;
//  2. the host did not prove the plugin's database is the one holding admin.tenants (Environment.GuardedWriteLockColocated, whose zero value is false): 501 `incarnation_lock_unavailable`;
//  3. the tenant (401), the id (400), the body (400, or 413 from plugin.ReadBody);
//  4. no incarnation on the request (403 `incarnation_unauthenticated`), or the key and the body name different ones (409 `incarnation_moved`, before any transaction);
//  5. ONE transaction: the lock (the function absent: 501), the locked compare of the KEY's incarnation with the row (409), the existence read (404) and the write.
//
// It never falls back to an unguarded write. The body's incarnation is compared in step 4 only; step 5 compares the one the key authenticated as.
func (p *Plugin) handleSetEnabledGuarded(w http.ResponseWriter, r *http.Request) {
	gw := &guardedPluginReply{w: w}
	defer gw.finish()
	w = gw
	ia, haveIa := auth.TenantIncarnationFromContext(r.Context())
	if haveIa {
		w.Header().Set(tenantIncarnationHeader, strconv.FormatInt(ia, 10))
	}

	if p.dialect == plugin.DialectMySQL {
		p.writeError(w, http.StatusNotImplemented, "this dialect has no tenant row to lock, so a guarded write is not available")
		return
	}
	if p.env == nil || !p.env.GuardedWriteLockColocated || p.db == nil {
		p.guardedRefusal(w, http.StatusNotImplemented, "this worker cannot take the tenant lock where the schedules are written", "incarnation_lock_unavailable")
		return
	}

	tid, ok := auth.TenantIDFromRequest(r)
	if !ok {
		p.writeError(w, http.StatusUnauthorized, "tenant required")
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		p.writeError(w, http.StatusBadRequest, "invalid schedule id")
		return
	}
	raw, ok := plugin.ReadBody(w, r)
	if !ok {
		return
	}
	enabled, requested, err := decodeSetEnabledGuarded(raw)
	if err != nil {
		p.writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !haveIa {
		p.guardedRefusal(w, http.StatusForbidden, "the request's key does not name its tenant's incarnation, so a guarded write cannot be made", "incarnation_unauthenticated")
		return
	}
	if ia != requested {
		p.guardedRefusal(w, http.StatusConflict, "the request's incarnation is not the one its key authenticated as", "incarnation_moved")
		return
	}

	ctx := r.Context()
	tx, err := p.db.Begin(ctx)
	if err != nil {
		p.logger.Error("scheduler: set-enabled-guarded begin", "id", id, "error", err)
		p.writeError(w, http.StatusInternalServerError, "failed to update schedule")
		return
	}
	defer tx.Rollback() // no-op after Commit

	lockSQL := `SELECT admin.lock_tenant_incarnation()`
	if p.dialect == plugin.DialectMSSQL {
		lockSQL = `DECLARE @i BIGINT; EXEC admin.lock_tenant_incarnation @incarnation = @i OUTPUT; SELECT @i;`
	}
	var locked sql.NullInt64
	if err := tx.QueryRow(ctx, lockSQL).Scan(&locked); err != nil {
		if lockAbsent(err) {
			p.guardedRefusal(w, http.StatusNotImplemented, "this worker cannot take the tenant lock where the schedules are written", "incarnation_lock_unavailable")
			return
		}
		p.logger.Error("scheduler: set-enabled-guarded lock", "id", id, "error", err)
		p.writeError(w, http.StatusInternalServerError, "failed to update schedule")
		return
	}
	if !locked.Valid || locked.Int64 != ia {
		p.guardedRefusal(w, http.StatusConflict, "the tenant no longer has the incarnation this request authenticated as", "incarnation_moved")
		return
	}

	var cron string
	var current bool
	err = tx.QueryRow(ctx, `SELECT cron, enabled FROM schedules WHERE id = $1 AND tenant_id = $2`, id, tid).Scan(&cron, &current)
	if errors.Is(err, sql.ErrNoRows) {
		p.writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	if err != nil {
		p.logger.Error("scheduler: set-enabled-guarded fetch", "id", id, "error", err)
		p.writeError(w, http.StatusInternalServerError, "failed to update schedule")
		return
	}

	// The `enabled` and `next_run_at` arms of PUT /schedules/{id}: an enabled schedule needs a next run, and a cron with no future match is refused.
	query, args := `UPDATE schedules SET updated_at = now(), enabled = $1 WHERE id = $2 AND tenant_id = $3`, []any{enabled, id, tid}
	if enabled {
		nextRunVal := nextRun(cron, time.Now())
		if nextRunVal.IsZero() {
			p.writeError(w, http.StatusBadRequest, "invalid cron expression or no future match found")
			return
		}
		query, args = `UPDATE schedules SET updated_at = now(), enabled = $1, next_run_at = $2 WHERE id = $3 AND tenant_id = $4`, []any{enabled, nextRunVal, id, tid}
	}
	rows, err := tx.Exec(ctx, query, args...)
	if err != nil {
		p.logger.Error("scheduler: set-enabled-guarded update", "id", id, "error", err)
		p.writeError(w, http.StatusInternalServerError, "failed to update schedule")
		return
	}
	if rows == 0 {
		// The existence read above found the row in this same transaction. PostgreSQL and SQL Server count rows MATCHED, so 0 means it went away; MySQL, which counts rows CHANGED, never reaches here.
		p.writeError(w, http.StatusNotFound, "schedule not found")
		return
	}
	if err := tx.Commit(); err != nil {
		p.logger.Error("scheduler: set-enabled-guarded commit", "id", id, "error", err)
		p.writeError(w, http.StatusInternalServerError, "failed to update schedule")
		return
	}
	p.logger.Info("scheduler: set enabled (guarded)", "id", id, "tenant", tid, "enabled", enabled)
	status := "disabled"
	if enabled {
		status = "enabled"
	}
	p.writeJSON(w, http.StatusOK, map[string]string{"status": status})
}
