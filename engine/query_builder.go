package engine

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
)

// ─────────────────────────────────────────────────────────────
// Dialect-aware SQL fragments
// ─────────────────────────────────────────────────────────────

// placeholder returns a dialect-correct placeholder for a 1-indexed position.
func (d Dialect) placeholder(pos int) string {
	switch d {
	case DialectPostgres:
		return fmt.Sprintf("$%d", pos)
	case DialectMySQL:
		return "?"
	case DialectMSSQL:
		return fmt.Sprintf("@p%d", pos)
	default:
		panic("unknown dialect: " + d)
	}
}

// nowExpr returns the dialect's current-timestamp expression.
func (d Dialect) nowExpr() string {
	switch d {
	case DialectPostgres:
		return "now()"
	case DialectMySQL:
		return "NOW(6)"
	case DialectMSSQL:
		return "SYSUTCDATETIME()"
	default:
		panic("unknown dialect: " + d)
	}
}

// intervalExpr returns a dialect-correct interval expression for
// "now - <secondsParamPos> * seconds". Used by reap-stale queries.
func (d Dialect) intervalExpr(secondsParamPos int) string {
	ph := d.placeholder(secondsParamPos)
	switch d {
	case DialectPostgres:
		return fmt.Sprintf("now() - interval '1 second' * %s", ph)
	case DialectMySQL:
		return fmt.Sprintf("NOW(6) - INTERVAL %s SECOND", ph)
	case DialectMSSQL:
		return fmt.Sprintf("DATEADD(SECOND, -%s, SYSUTCDATETIME())", ph)
	default:
		panic("unknown dialect: " + d)
	}
}

// timestampDiffExpr returns an expression for heartbeat_at < now - N seconds.
func (d Dialect) timestampDiffExpr(col string, secondsParamPos int) string {
	switch d {
	case DialectPostgres:
		return fmt.Sprintf("%s < now() - interval '1 second' * %s", col, d.placeholder(secondsParamPos))
	case DialectMySQL:
		return fmt.Sprintf("%s < NOW(6) - INTERVAL %s SECOND", col, d.placeholder(secondsParamPos))
	case DialectMSSQL:
		return fmt.Sprintf("%s < DATEADD(SECOND, -%s, SYSUTCDATETIME())", col, d.placeholder(secondsParamPos))
	default:
		panic("unknown dialect: " + d)
	}
}

// likeExpr returns a dialect-correct LIKE/ILIKE expression.
// Postgres uses ILIKE for case-insensitive matching; all dialects use LIKE
// for case-sensitive.
func (d Dialect) likeExpr(column string, pos int, caseInsensitive bool) string {
	ph := d.placeholder(pos)
	if caseInsensitive && d == DialectPostgres {
		return fmt.Sprintf("%s ILIKE %s", column, ph)
	}
	return fmt.Sprintf("%s LIKE %s", column, ph)
}

// castExpr returns a dialect-specific cast expression for text matching.
func (d Dialect) castExpr(column string) string {
	switch d {
	case DialectPostgres:
		return fmt.Sprintf("%s::text", column)
	case DialectMySQL:
		return fmt.Sprintf("CAST(%s AS CHAR)", column)
	case DialectMSSQL:
		return fmt.Sprintf("CAST(%s AS NVARCHAR(MAX))", column)
	default:
		panic("unknown dialect: " + d)
	}
}

// limitOffset returns a dialect-correct LIMIT/OFFSET clause.
func (d Dialect) limitOffset(limitPos, offsetPos int, hasOffset bool) string {
	limitPH := d.placeholder(limitPos)
	switch d {
	case DialectPostgres, DialectMySQL:
		if hasOffset {
			return fmt.Sprintf("LIMIT %s OFFSET %s", limitPH, d.placeholder(offsetPos))
		}
		return fmt.Sprintf("LIMIT %s", limitPH)
	case DialectMSSQL:
		if hasOffset {
			return fmt.Sprintf("OFFSET %s ROWS FETCH NEXT %s ROWS ONLY",
				d.placeholder(offsetPos), limitPH)
		}
		return fmt.Sprintf("OFFSET 0 ROWS FETCH NEXT %s ROWS ONLY", limitPH)
	default:
		panic("unknown dialect: " + d)
	}
}

// batchLimit returns a dialect-correct LIMIT clause for batch deletes/updates.
func (d Dialect) batchLimit(limitPos int) string {
	ph := d.placeholder(limitPos)
	switch d {
	case DialectPostgres, DialectMySQL:
		return fmt.Sprintf("LIMIT %s", ph)
	case DialectMSSQL:
		return fmt.Sprintf("OFFSET 0 ROWS FETCH NEXT %s ROWS ONLY", ph)
	default:
		panic("unknown dialect: " + d)
	}
}

// postgresWorkflowListJoinColumns returns the column list PostgresStore's
// ListWorkflows selects from its workflow_leases/workflow_payloads join
// (cleat#3245 Phase 3 step 3 piece F). It is workflowInstanceColumns' column
// SET, qualified onto whichever of the two tables each one actually lives on
// -- l for workflow_leases, p for workflow_payloads -- in the same order, so
// PostgresStore.ListWorkflows' Scan call did not need to change.
//
// MySQL and SQL Server are unaffected: they still read workflow_instances
// whole through workflowInstanceColumns below, because the migration 016
// (folded into migrations/postgres/001_schema.sql by #3358) split was
// Postgres-only (see that migration's own comment on why, and
// ARCHITECTURE.md's note on the three dialects carrying this split
// unevenly).
func postgresWorkflowListJoinColumns() string {
	return "l.id, p.def_name, p.def_version, l.status, p.input, l.assigned_to, l.next_wake_at, " +
		"p.error_code, p.error_op, p.error_msg, l.created_at, l.generation, " +
		"COALESCE(l.priority, 0) AS priority, COALESCE(p.trace_id, '') AS trace_id, l.reclaim_count, " +
		"COALESCE(l.cancellation_requested, false), COALESCE(l.completed_by, '')"
}

// workflowInstanceColumns returns the column list for SELECT queries that
// return WorkflowInstance rows.
//
// Used by ListWorkflows on MySQL and SQL Server. PostgresStore.ListWorkflows
// used this too until cleat#3245 Phase 3 step 3 piece F moved it onto the
// workflow_leases/workflow_payloads join above; the DialectPostgres case
// below is kept rather than deleted because workflow_instances itself still
// exists and is written at INSERT until the baseline regeneration (B5), and
// the case is still correct for it -- it is just no longer this store's
// ListWorkflows that calls it.
//
// The claim path has its own list and its own scanner
// (scanWorkflowInstanceExtra). That
// distinction is load-bearing: store_types.go argues against carrying
// reclaim_count on "the hottest query in the system", and it means the CLAIM
// query. This one is a user-facing list endpoint, so the argument does not
// reach it (cleat#1123).
// THE CANCELLATION FLAG IS IN THE LISTING AND THE REASON IS NOT.
//
// A cancelled-but-still-running workflow is exactly what an operator scans a
// list for: cleat's cancellation is COOPERATIVE, so the workflow may poll and
// legitimately ignore the request, making that state normal and possibly
// permanent. A listing that cannot show it cannot answer the question it is
// opened with (cleat#1351).
//
// The reason stays out. It is free-text written by a human for another human,
// and a page that may return hundreds of rows is not where it belongs -- the
// detail read carries it. So the listing answers "which runs have been asked to
// stop" and the single-run read answers "and why".
//
// COALESCE on a NOT NULL column is deliberate on the flag: SQL Server's is a
// BIT and the other two are boolean, and a row predating any of the three
// schemas would otherwise scan a NULL into a Go bool and fail the whole listing
// rather than the one row.
func (d Dialect) workflowInstanceColumns() string {
	switch d {
	case DialectPostgres:
		return "id, def_name, def_version, status, input, assigned_to, next_wake_at, error_code, error_op, error_msg, created_at, generation, COALESCE(priority, 0) AS priority, COALESCE(trace_id, '') AS trace_id, reclaim_count, COALESCE(cancellation_requested, false), COALESCE(completed_by, '')"
	case DialectMySQL:
		return "id, def_name, def_version, status, input, COALESCE(assigned_to, ''), next_wake_at, error_code, error_op, error_msg, created_at, generation, COALESCE(priority, 0) AS priority, COALESCE(trace_id, '') AS trace_id, reclaim_count, COALESCE(cancellation_requested, false), COALESCE(completed_by, '')"
	case DialectMSSQL:
		return "id, def_name, def_version, status, input, COALESCE(assigned_to, ''), next_wake_at, error_code, error_op, error_msg, created_at, generation, COALESCE(priority, 0) AS priority, COALESCE(trace_id, '') AS trace_id, reclaim_count, COALESCE(cancellation_requested, 0), COALESCE(completed_by, '')"
	default:
		panic("unknown dialect: " + d)
	}
}

// workflowInstanceColumnsExtra returns the column list plus tenant_id and created_at.
func (d Dialect) workflowInstanceColumnsExtra() string {
	switch d {
	case DialectPostgres:
		return "id, def_name, def_version, status, input, assigned_to, next_wake_at, tenant_id, created_at, error_code, error_op, generation, COALESCE(priority, 0) AS priority, COALESCE(trace_id, '') AS trace_id"
	case DialectMySQL, DialectMSSQL:
		return "id, def_name, def_version, status, input, COALESCE(assigned_to, ''), next_wake_at, tenant_id, created_at, error_code, error_op, generation, COALESCE(priority, 0) AS priority, COALESCE(trace_id, '') AS trace_id"
	default:
		panic("unknown dialect: " + d)
	}
}

// ─────────────────────────────────────────────────────────────
// QueryBuilder — dynamic WHERE clause construction
// ─────────────────────────────────────────────────────────────

// QueryBuilder accumulates a SQL query with automatic dialect-correct
// placeholder numbering. Use for methods with optional WHERE filters
// (ListWorkflows, ListWorkflowDefs, etc.).
type QueryBuilder struct {
	d       Dialect
	buf     strings.Builder
	args    []any
	nextPos int
}

// NewQueryBuilder returns a QueryBuilder initialized with a base SQL fragment.
// The base should end at a point where WHERE conditions can be appended
// (e.g. "SELECT ... FROM t WHERE 1=1").
func NewQueryBuilder(d Dialect, baseSQL string) *QueryBuilder {
	qb := &QueryBuilder{d: d, nextPos: 1}
	qb.buf.WriteString(baseSQL)
	return qb
}

// AddCondition appends " AND <cond>" with one auto-numbered placeholder.
// condFmt must contain exactly one "%s" verb for the placeholder.
func (qb *QueryBuilder) AddCondition(condFmt string, arg any) {
	ph := qb.d.placeholder(qb.nextPos)
	qb.nextPos++
	qb.buf.WriteString(" AND ")
	qb.buf.WriteString(fmt.Sprintf(condFmt, ph))
	qb.args = append(qb.args, arg)
}

// AddLikeCondition appends " AND <column> LIKE/ILIKE <placeholder>" with
// the given pattern. Dialect-aware: Postgres uses ILIKE for
// case-insensitive matching; MySQL and MSSQL use LIKE (their default
// collations are case-insensitive).
func (qb *QueryBuilder) AddLikeCondition(column string, pattern string, caseInsensitive bool) {
	expr := qb.d.likeExpr(column, qb.nextPos, caseInsensitive)
	qb.nextPos++
	qb.buf.WriteString(" AND ")
	qb.buf.WriteString(expr)
	qb.args = append(qb.args, pattern)
}

// AddRaw appends a raw SQL fragment (no placeholders auto-managed).
// The fragment is appended after the current builder content.
func (qb *QueryBuilder) AddRaw(sql string) {
	qb.buf.WriteByte(' ')
	qb.buf.WriteString(sql)
}

// AddArgs appends arguments directly (for use with AddRaw when you manually
// wrote placeholders). Increments nextPos by len(args).
func (qb *QueryBuilder) AddArgs(args ...any) {
	qb.args = append(qb.args, args...)
	qb.nextPos += len(args)
}

// NextPos returns the next placeholder index (for callers that need to
// write raw SQL with placeholders and then sync the counter).
func (qb *QueryBuilder) NextPos() int {
	return qb.nextPos
}

// SQL returns the built query string and argument slice.
func (qb *QueryBuilder) SQL() (string, []any) {
	return qb.buf.String(), qb.args
}

// ─────────────────────────────────────────────────────────────
// Scan helpers
// ─────────────────────────────────────────────────────────────

// scanner abstracts *sql.Rows and *sql.Row for scanWorkflowInstance.
type scanner interface {
	Scan(dest ...any) error
}

// scanWorkflowInstance scans a row into a WorkflowInstance, handling
// NullString/NullTime boilerplate and the MSSQL input-as-string quirk.
// Expects columns: id, def_name, def_version, status, input, assigned_to,
// next_wake_at, error_code, error_op, error_msg, created_at, generation.
func (d Dialect) scanWorkflowInstance(row scanner, wf *WorkflowInstance) error {
	return d.scanWorkflowInstanceWith(row, wf)
}

// scanWorkflowInstanceWith is scanWorkflowInstance for a statement that selected more columns after the
// fixed list, which are scanned into extra in the order given. The listing's published-state column is the
// one caller of it (cleat#4541); with no extra it is exactly scanWorkflowInstance.
func (d Dialect) scanWorkflowInstanceWith(row scanner, wf *WorkflowInstance, extra ...any) error {
	var nextWakeAt, createdAt sql.NullTime
	var errorCode, errorOp, errorMsg sql.NullString

	if d == DialectMSSQL {
		var inputStr string
		dest := append([]any{
			&wf.ID, &wf.DefName, &wf.DefVersion, &wf.Status,
			&inputStr, &wf.AssignedTo, &nextWakeAt, &errorCode, &errorOp,
			&errorMsg, &createdAt, &wf.Generation, &wf.Priority, &wf.TraceID,
			&wf.ReclaimCount, &wf.CancellationRequested, &wf.CompletedBy,
		}, extra...)
		if err := row.Scan(dest...); err != nil {
			return err
		}
		wf.Input = json.RawMessage(inputStr)
	} else {
		dest := append([]any{
			&wf.ID, &wf.DefName, &wf.DefVersion, &wf.Status,
			&wf.Input, &wf.AssignedTo, &nextWakeAt, &errorCode, &errorOp,
			&errorMsg, &createdAt, &wf.Generation, &wf.Priority, &wf.TraceID,
			&wf.ReclaimCount, &wf.CancellationRequested, &wf.CompletedBy,
		}, extra...)
		if err := row.Scan(dest...); err != nil {
			return err
		}
	}

	if nextWakeAt.Valid {
		wf.NextWakeAt = nextWakeAt.Time
	}
	wf.ErrorCode = errorCode.String
	wf.ErrorOp = errorOp.String
	wf.Error = errorMsg.String
	if createdAt.Valid {
		wf.CreatedAt = createdAt.Time
	}
	return nil
}

// scanWorkflowInstanceExtra is like scanWorkflowInstance but also scans
// tenant_id (sql.NullString), created_at (sql.NullTime) and
// pending_terminal_status.
//
// The last one is only ever non-empty on a claim that took a defer phase
// (IMPROVEMENT-PLAN 3.75 step 2), which today is the general claim and not the
// sticky one -- a sticky claim filters on status = 'ready' and a workflow in
// its defer phase is 'terminating'. Both queries select it anyway, because one
// scanner reading two column lists is how a claim silently starts returning the
// wrong field for the right name.
func (d Dialect) scanWorkflowInstanceExtra(row scanner, wf *WorkflowInstance) error {
	var nextWakeAt, createdAt sql.NullTime
	var tenantID sql.NullString
	var errorCode, errorOp sql.NullString
	var pendingTerminal sql.NullString
	var writeFailureSuspends, pluginCheckReleases, capabilityCheckReleases int64

	if d == DialectMSSQL {
		var inputStr string
		if err := row.Scan(
			&wf.ID, &wf.DefName, &wf.DefVersion, &wf.Status,
			&inputStr, &wf.AssignedTo, &nextWakeAt,
			&tenantID, &createdAt, &errorCode, &errorOp, &wf.Generation, &wf.Priority, &wf.TraceID,
			&pendingTerminal, &writeFailureSuspends, &pluginCheckReleases, &capabilityCheckReleases,
		); err != nil {
			return err
		}
		wf.Input = json.RawMessage(inputStr)
	} else {
		if err := row.Scan(
			&wf.ID, &wf.DefName, &wf.DefVersion, &wf.Status,
			&wf.Input, &wf.AssignedTo, &nextWakeAt,
			&tenantID, &createdAt, &errorCode, &errorOp, &wf.Generation, &wf.Priority, &wf.TraceID,
			&pendingTerminal, &writeFailureSuspends, &pluginCheckReleases, &capabilityCheckReleases,
		); err != nil {
			return err
		}
	}
	wf.PendingTerminalStatus = pendingTerminal.String
	wf.WriteFailureSuspends = &writeFailureSuspends
	wf.PluginCheckReleases = &pluginCheckReleases
	wf.CapabilityCheckReleases = &capabilityCheckReleases

	if nextWakeAt.Valid {
		wf.NextWakeAt = nextWakeAt.Time
	}
	if tenantID.Valid {
		wf.TenantID = tenantID.String
	}
	if createdAt.Valid {
		wf.CreatedAt = createdAt.Time
	}
	wf.ErrorCode = errorCode.String
	wf.ErrorOp = errorOp.String
	return nil
}
