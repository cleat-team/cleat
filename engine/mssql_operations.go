package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/microsoft/go-mssqldb"
)

// splitMillisecondOffset splits a millisecond offset into a whole-seconds
// part and a sub-second millisecond remainder, so it can be applied to
// SYSUTCDATETIME() via two DATEADD calls instead of one.
//
// cleat#2197: DATEADD's numeric argument is a SQL Server `int`, so a single
// DATEADD(MILLISECOND, …) overflows past about 24.86 days (2^31 ms).
// cleat#2194 moved ReapStaleInstances and StaleSetShape to millisecond
// precision (needed for a fractional-second reclaim timeout, cleat#2189) and
// reintroduced that ceiling -- before it, the equivalent seconds-only form
// (see Dialect.intervalExpr in query_builder.go) only overflowed at about 68
// years. Splitting into DATEADD(SECOND, …) plus a millisecond remainder
// restores that ceiling, rather than adding a new one: --reclaim-timeout can
// be any value up to ~68 years before this arithmetic overflows again.
//
// ms may be negative (both callers pass -timeout.Milliseconds(), to look
// backward from now); Go's / and % truncate toward zero for int64, so
// seconds*1000 + remainderMs reconstructs ms exactly for either sign, and
// DATEADD accepts a negative offset in both calls.
func splitMillisecondOffset(ms int64) (seconds, remainderMs int64) {
	return ms / 1000, ms % 1000
}

func (s *MSSQLStore) ReapStaleInstances(ctx context.Context, timeout time.Duration, limit int) (int, error) {
	var out int
	err := withRollbackGuaranteedRetry(ctx, "reap stale instances", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		out, err = s.reapStaleInstancesOnce(ctx, timeout, limit)
		return err
	})
	if err != nil {
		return 0, err
	}
	return out, nil
}

func (s *MSSQLStore) reapStaleInstancesOnce(ctx context.Context, timeout time.Duration, limit int) (int, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("reap stale instances: begin: %w", err)
	}
	defer tx.Rollback()

	// See PostgresStore.ReapStaleInstances: a workflow reaped mid-defer-phase
	// goes back to 'terminating', because its terminal outcome is already
	// decided and calling it 'ready' would undo the distinction D6 created the
	// status to make.
	// TOP (@p4) inside the subquery, because SQL Server's UPDATE TOP takes no
	// ORDER BY and the order is the point -- see the interface doc.
	//
	// DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, ...)) rather than one
	// DATEADD(MILLISECOND, ...): see splitMillisecondOffset (cleat#2197).
	seconds, remainderMs := splitMillisecondOffset(-timeout.Milliseconds())
	heldSeconds, heldRemainderMs := splitMillisecondOffset(-heldStaleness(ctx, timeout).Milliseconds())
	result, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, heartbeat_at = NULL, generation = generation + 1,
		    reclaim_count = reclaim_count + 1
		WHERE id IN (
		    SELECT TOP (@p4) id FROM workflow_instances
		    WHERE status = 'running'
		      AND heartbeat_at < DATEADD(MILLISECOND, @p5, DATEADD(SECOND, @p6, SYSUTCDATETIME()))
		      AND (heartbeat_at < DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, SYSUTCDATETIME())) OR held_generation = generation)
		      AND tenant_id = @p3
		    ORDER BY heartbeat_at
		)
	`, remainderMs, seconds, s.tenantID, reapLimitArg(limit), heldRemainderMs, heldSeconds)
	if err != nil {
		return 0, fmt.Errorf("reap stale instances: %w", err)
	}
	n, _ := result.RowsAffected()
	return int(n), tx.Commit()
}

// ListStaleHolders satisfies StaleHolderReaper. Same tenant scoping and
// same status='running'/heartbeat_at predicate as ReapStaleInstances --
// see that method's doc and StaleHolderReaper's doc for why the two are
// allowed to race. Read-only, so no retry wrapper: unlike the UPDATE paths
// in this file, a plain SELECT has nothing for withRollbackGuaranteedRetry
// to protect against -- there is no write to roll back and replay.
func (s *MSSQLStore) ListStaleHolders(ctx context.Context, timeout time.Duration, limit int) ([]StaleHold, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("list stale holders: begin: %w", err)
	}
	defer tx.Rollback()

	// Two-part DATEADD, same reason as reapStaleInstancesOnce: see
	// splitMillisecondOffset (cleat#2197). cleat-review2 caught this one as
	// a single DATEADD(MILLISECOND, ...) here, which overflows SQL Server's
	// `int` argument past ~24.86 days -- reproduced live against a real
	// MSSQL 2022 instance at a ~68-year --reclaim-timeout.
	seconds, remainderMs := splitMillisecondOffset(-timeout.Milliseconds())
	heldSeconds, heldRemainderMs := splitMillisecondOffset(-heldStaleness(ctx, timeout).Milliseconds())
	rows, err := tx.QueryContext(ctx, `
		SELECT TOP (@p4) id, generation, assigned_to FROM workflow_instances
		WHERE status = 'running'
		  AND heartbeat_at < DATEADD(MILLISECOND, @p5, DATEADD(SECOND, @p6, SYSUTCDATETIME()))
		  AND (heartbeat_at < DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, SYSUTCDATETIME())) OR held_generation = generation)
		  AND tenant_id = @p3
		ORDER BY heartbeat_at
	`, remainderMs, seconds, s.tenantID, reapLimitArg(limit), heldRemainderMs, heldSeconds)
	if err != nil {
		return nil, fmt.Errorf("list stale holders: %w", err)
	}
	defer rows.Close()

	var holders []StaleHold
	for rows.Next() {
		var h StaleHold
		var assignedTo sql.NullString
		if err := rows.Scan(&h.Key.WorkflowID, &h.Key.Generation, &assignedTo); err != nil {
			return nil, fmt.Errorf("list stale holders: scan: %w", err)
		}
		h.AssignedTo = assignedTo.String
		holders = append(holders, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list stale holders: rows: %w", err)
	}
	return holders, tx.Commit()
}

// ReapStaleInstancesExcept satisfies StaleHolderReaper. Same retry wrapper
// as ReapStaleInstances -- a write path, unlike ListStaleHolders above.
func (s *MSSQLStore) ReapStaleInstancesExcept(ctx context.Context, timeout time.Duration, limit int, exclude []GenerationKey) (int, error) {
	var out int
	err := withRollbackGuaranteedRetry(ctx, "reap stale instances except", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		out, err = s.reapStaleInstancesExceptOnce(ctx, timeout, limit, exclude)
		return err
	})
	if err != nil {
		return 0, err
	}
	return out, nil
}

func (s *MSSQLStore) reapStaleInstancesExceptOnce(ctx context.Context, timeout time.Duration, limit int, exclude []GenerationKey) (int, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("reap stale instances except: begin: %w", err)
	}
	defer tx.Rollback()

	// T-SQL has no row-value IN ((a,b),(c,d)) constructor (unlike MySQL and
	// Postgres), so exclusion goes through a VALUES table constructor
	// (supported since SQL Server 2008) and NOT EXISTS instead. Empty
	// exclude renders no clause, same as the other two dialects -- a VALUES
	// constructor with zero rows is not valid syntax, so this must not try
	// to emit one.
	//
	// Two-part DATEADD, same reason as reapStaleInstancesOnce and
	// ListStaleHolders above: see splitMillisecondOffset (cleat#2197).
	seconds, remainderMs := splitMillisecondOffset(-timeout.Milliseconds())
	heldSeconds, heldRemainderMs := splitMillisecondOffset(-heldStaleness(ctx, timeout).Milliseconds())
	excludeClause := ""
	args := []any{remainderMs, seconds, s.tenantID, reapLimitArg(limit), heldRemainderMs, heldSeconds}
	if len(exclude) > 0 {
		rowsSQL := make([]string, len(exclude))
		next := 7
		for i, k := range exclude {
			rowsSQL[i] = fmt.Sprintf("(@p%d, @p%d)", next, next+1)
			args = append(args, k.WorkflowID, k.Generation)
			next += 2
		}
		excludeClause = `
		      AND NOT EXISTS (
		          SELECT 1 FROM (VALUES ` + strings.Join(rowsSQL, ", ") + `) AS ex(id, generation)
		          WHERE ex.id = workflow_instances.id AND ex.generation = workflow_instances.generation
		      )`
	}

	result, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, heartbeat_at = NULL, generation = generation + 1,
		    reclaim_count = reclaim_count + 1
		WHERE id IN (
		    SELECT TOP (@p4) id FROM workflow_instances
		    WHERE status = 'running'
		      AND heartbeat_at < DATEADD(MILLISECOND, @p5, DATEADD(SECOND, @p6, SYSUTCDATETIME()))
		      AND (heartbeat_at < DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, SYSUTCDATETIME())) OR held_generation = generation)
		      AND tenant_id = @p3
		      `+excludeClause+`
		    ORDER BY heartbeat_at
		)
	`, args...)
	if err != nil {
		return 0, fmt.Errorf("reap stale instances except: %w", err)
	}
	n, _ := result.RowsAffected()
	return int(n), tx.Commit()
}

// PingDB satisfies DBPinger: a bounded round trip with no workflow-specific
// query, so a worker with nothing in flight still has a way to prove it can
// reach the database. See DBPinger's doc comment for why this exists.
func (s *MSSQLStore) PingDB(ctx context.Context) error {
	return s.db.PingContext(ctx)
}

// StaleSetShape satisfies DBStallDetector. Same tenant scoping and same
// status='running' population as ReapStaleInstances. NothingToSweep
// (cleat#5390) is read by the same statement: no running row and no
// pending_terminal_status row for this tenant.
//
// cleat-review on cleat#2006 (2026-09-24): this used to run over s.db
// directly, with no SESSION_CONTEXT set. Under the shipped RLS security
// policies (fn_tenant_filter -- see tenantSessionConnector's doc), a
// statement with no session context matches no rows -- so this reported
// Running: 0, err: nil on every SQL Server call, silently, and the
// suspected-stall detector could never fire on that dialect. It needs a
// transaction with the context set explicitly, the same as every other
// RLS-scoped read in this file -- see beginTxWithContext's doc.
func (s *MSSQLStore) StaleSetShape(ctx context.Context, timeout, missedBeatTimeout time.Duration) (StaleSetShape, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return StaleSetShape{}, fmt.Errorf("stale set shape: begin: %w", err)
	}
	defer tx.Rollback()

	var shape StaleSetShape
	var oldest, newest sql.NullTime
	var noRecentHeartbeat, pendingAbsent int
	// DATEADD(MILLISECOND, @pN, DATEADD(SECOND, @pM, ...)) rather than one
	// DATEADD(MILLISECOND, ...): see splitMillisecondOffset (cleat#2197).
	missedBeatSeconds, missedBeatRemainderMs := splitMillisecondOffset(-missedBeatTimeout.Milliseconds())
	staleSeconds, staleRemainderMs := splitMillisecondOffset(-timeout.Milliseconds())
	err = tx.QueryRowContext(ctx, `
		SELECT
		    COUNT(*),
		    COUNT(CASE WHEN heartbeat_at < DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, SYSUTCDATETIME())) THEN 1 END),
		    COUNT(DISTINCT CASE WHEN heartbeat_at < DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, SYSUTCDATETIME())) THEN assigned_to END),
		    MIN(CASE WHEN heartbeat_at < DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, SYSUTCDATETIME())) THEN heartbeat_at END),
		    MAX(CASE WHEN heartbeat_at < DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, SYSUTCDATETIME())) THEN heartbeat_at END),
		    COUNT(CASE WHEN heartbeat_at < DATEADD(MILLISECOND, @p3, DATEADD(SECOND, @p4, SYSUTCDATETIME())) THEN 1 END),
		    CASE WHEN MAX(heartbeat_at) < DATEADD(MILLISECOND, @p1, DATEADD(SECOND, @p2, SYSUTCDATETIME())) THEN 1 ELSE 0 END,
		    COUNT(DISTINCT assigned_to),
		    CASE WHEN EXISTS (SELECT 1 FROM workflow_instances WHERE pending_terminal_status IS NOT NULL AND tenant_id = @p5) THEN 0 ELSE 1 END
		FROM workflow_instances
		WHERE status = 'running' AND tenant_id = @p5
	`, missedBeatRemainderMs, missedBeatSeconds, staleRemainderMs, staleSeconds, s.tenantID,
	).Scan(&shape.Running, &shape.MissedBeat, &shape.MissedBeatDistinctAssignedTo,
		&oldest, &newest, &shape.Stale, &noRecentHeartbeat, &shape.DistinctAssignedTo,
		&pendingAbsent)
	if err != nil {
		return StaleSetShape{}, fmt.Errorf("stale set shape: %w", err)
	}
	shape.NothingToSweep = shape.Running == 0 && pendingAbsent != 0
	shape.NoRecentHeartbeat = noRecentHeartbeat != 0
	if oldest.Valid {
		shape.MissedBeatOldest = oldest.Time
	}
	if newest.Valid {
		shape.MissedBeatNewest = newest.Time
	}
	if err := tx.Commit(); err != nil {
		return StaleSetShape{}, fmt.Errorf("stale set shape: commit: %w", err)
	}
	return shape, nil
}

// GetQueryState reads one key of a workflow's query state.
//
// Tenant-predicated for the reason on TerminateWorkflow: the id comes from the
// URL path of two separate handlers (cmd/cleat-worker/server.go's
// handleGetWorkflow and handleGetQueryState).
// This one is a read, so the consequence is disclosure rather than damage --
// query state is whatever the workflow chose to publish about itself.
func (s *MSSQLStore) GetQueryState(ctx context.Context, workflowID, key string) (string, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210: the same id-from-URL
	// handler shape as TerminateWorkflow, so a WithTenant copy must run
	// under its own tenant's SESSION_CONTEXT, not whatever the connection's
	// pool happened to bake in at connect time.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return "", fmt.Errorf("get query state: begin: %w", err)
	}
	defer tx.Rollback()

	var value sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT JSON_VALUE(query_state, '$.' + @p2)
		FROM workflow_instances WHERE id = @p1 AND tenant_id = @p3
	`, workflowID, key, s.tenantID).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get query state: %w", err)
	}
	return value.String, nil
}

// ListQueryState returns every key a run published. See the PostgreSQL
// implementation for why this reads the whole column rather than using SQL
// Server's JSON functions.
func (s *MSSQLStore) ListQueryState(ctx context.Context, workflowID string) (map[string]string, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210, same reason as
	// GetQueryState above.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("list query state: begin: %w", err)
	}
	defer tx.Rollback()

	var raw sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT query_state FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2`,
		workflowID, s.tenantID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list query state: %w", err)
	}
	return decodeQueryState(raw)
}

func (s *MSSQLStore) GetEventCount(ctx context.Context, workflowID string) (int, error) {
	var out int
	err := withRollbackGuaranteedRetry(ctx, "get event count", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		out, err = s.getEventCountOnce(ctx, workflowID)
		return err
	})
	if err != nil {
		return 0, err
	}
	return out, nil
}

func (s *MSSQLStore) getEventCountOnce(ctx context.Context, workflowID string) (int, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("get event count for %s: begin: %w", workflowID, err)
	}
	defer tx.Rollback()

	var count int
	err = tx.QueryRowContext(ctx, `SELECT event_count FROM workflow_instances WHERE id = @p1`, workflowID).Scan(&count)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("get event count for %s: %w", workflowID, err)
	}
	return count, tx.Commit()
}

// QueueDepth counts the ready workflows that are DUE (next_wake_at has passed), like the claim; a run suspended on a
// timer or a signal wait is 'ready' with a future next_wake_at and is not counted (cleat#4510).
func (s *MSSQLStore) QueueDepth(ctx context.Context) (int64, error) {
	// beginTxWithContext, not bare s.db -- cleat#2210: the explicit
	// tenant_id predicate below (IMPROVEMENT-PLAN 3.11) is not defence in
	// depth on every deployment the way the comment originally framed it --
	// a WithTenant copy still needs the correct SESSION_CONTEXT for
	// anything that reads s.tenantID through a connection the policy itself
	// (where one exists) was never set up to re-check per call.
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("queue depth: begin: %w", err)
	}
	defer tx.Rollback()

	var count int64
	tqParam := s.buildTaskQueueParam()
	// Scoped by tenant. SQL Server's security policies do this in production,
	// but only when the session context is set on the connection the query
	// lands on -- and the test schema defines no policies at all (2.71
	// residual), so nothing was checking it either way. The predicate makes
	// the three dialects agree. IMPROVEMENT-PLAN 3.11.
	err = tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM workflow_instances WHERE status = 'ready' AND next_wake_at <= SYSUTCDATETIME() AND task_queue IN (SELECT value FROM STRING_SPLIT(@p1, ',')) AND tenant_id = @p2`,
		tqParam, s.tenantID).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("queue depth: %w", err)
	}
	return count, nil
}

func (s *MSSQLStore) UpdateStickyWorker(ctx context.Context, workflowID, workerID string) error {
	return withRollbackGuaranteedRetry(ctx, "update sticky worker", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.updateStickyWorkerOnce(ctx, workflowID, workerID)
	})
}

func (s *MSSQLStore) updateStickyWorkerOnce(ctx context.Context, workflowID, workerID string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("update sticky worker: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		-- No AND tenant_id, and not an omission: SQL Server bounds this with a
		-- session-context security policy, as Postgres does with FOR ALL RLS.
		-- MySQL has neither and states the predicate in SQL. See the note on
		-- PostgresStore.UpdateStickyWorker before filing the asymmetry.
		UPDATE workflow_instances SET sticky_worker_id = @p2 WHERE id = @p1
	`, workflowID, workerID)
	if err != nil {
		return fmt.Errorf("update sticky worker: %w", err)
	}
	return tx.Commit()
}

func (s *MSSQLStore) ClearStickyWorker(ctx context.Context, workflowID string) error {
	return withRollbackGuaranteedRetry(ctx, "clear sticky worker", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.clearStickyWorkerOnce(ctx, workflowID)
	})
}

func (s *MSSQLStore) clearStickyWorkerOnce(ctx context.Context, workflowID string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("clear sticky worker: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		-- No AND tenant_id, for the same reason as updateStickyWorkerOnce above.
		UPDATE workflow_instances SET sticky_worker_id = NULL WHERE id = @p1
	`, workflowID)
	if err != nil {
		return fmt.Errorf("clear sticky worker: %w", err)
	}
	return tx.Commit()
}

func (s *MSSQLStore) ReleaseWorkflowConcurrencyKeys(ctx context.Context, workflowID string) error {
	return withRollbackGuaranteedRetry(ctx, "release workflow concurrency keys", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.releaseWorkflowConcurrencyKeysOnce(ctx, workflowID)
	})
}

func (s *MSSQLStore) releaseWorkflowConcurrencyKeysOnce(ctx context.Context, workflowID string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("release workflow concurrency keys: begin: %w", err)
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `DELETE FROM concurrency_keys WHERE workflow_id = @p1 AND tenant_id = @p2`, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("release workflow concurrency keys: %w", err)
	}
	// A registered queue's slot lives in queue_holders; release it with the bare
	// keys so a finished run frees its queue slot the same way it frees a mutex.
	_, err = tx.ExecContext(ctx, `DELETE FROM queue_holders WHERE workflow_id = @p1 AND tenant_id = @p2`, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("release workflow concurrency keys: queue holders: %w", err)
	}
	return tx.Commit()
}

// TerminateWorkflow marks a workflow terminated.
//
// `AND tenant_id` here, and on the five other statements this commit touched,
// is load-bearing rather than defensive; the reasoning is the same as
// ClaimDueSchedule's and is written out there. What is different about this
// group is WHERE THE ID COMES FROM. The schedule and definition statements key
// on a name the tenant chose; these key on a generated workflow id that
// arrives from outside -- every one of them is reachable from an HTTP handler
// that takes the id straight out of the URL path
// (cmd/cleat-worker/app.go:handleDeadLetterTerminate, handleWorkflowRetry;
// server.go's query, signal and cancel routes).
//
// 3.77 argued that a generated id needs no predicate because a UUID cannot be
// guessed. That argument covers the plumbing statements, whose ids the engine
// read back from a row it had already scoped, and it does not cover these:
// unguessability is a claim about what an attacker knows, and a workflow id
// travels -- through logs, support tickets, a URL, a user who has since left
// the tenant. Knowing one is enough to terminate somebody else's workflow on a
// cleat_admin connection, which is every multi-tenant SQL Server deployment.
//
// Each handler resolves its store through apiServer.scopedStore, so the
// authenticated tenant was already on the store at every one of these sites
// and simply was not reaching the SQL.
//
// Since 3.92 a terminate that matches no row returns ErrWorkflowNotFound and
// does not run the parent-close cascade. See preemptivelySettleOnce.
//
// TERMINATE IS ASYNCHRONOUS WHEN THE WORKFLOW OWES CLEANUP (D6, and
// IMPROVEMENT-PLAN 3.75 step 2) -- see PostgresStore.TerminateWorkflow for the
// whole story. A workflow with registered defers goes to 'terminating' here,
// carrying its outcome in pending_terminal_status, and is finalized by
// FinalizeDeferPhase once its cleanup has run.
// TerminateWorkflow force-terminates a workflow, recording 'terminated'.
func (s *MSSQLStore) TerminateWorkflow(ctx context.Context, workflowID, reason string) error {
	return withRollbackGuaranteedRetry(ctx, "terminate workflow", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.preemptivelySettleOnce(ctx, workflowID, reason, statusTerminated)
	})
}

// CancelWorkflow stops a workflow pre-emptively and records 'cancelled'.
// cleat#1153. See the PostgresStore method for why this shares a body with
// TerminateWorkflow rather than repeating the two-phase transition.
func (s *MSSQLStore) CancelWorkflow(ctx context.Context, workflowID, reason string) error {
	return withRollbackGuaranteedRetry(ctx, "cancel workflow", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.preemptivelySettleOnce(ctx, workflowID, reason, statusCancelled)
	})
}

func (s *MSSQLStore) preemptivelySettleOnce(ctx context.Context, workflowID, reason, finalStatus string) error {
	return s.preemptivelySettleOnceTo(ctx, workflowID, reason, finalStatus, nil, false, 0)
}

// preemptivelySettleOnceTo is preemptivelySettleOnce that also says which run it acted on, through settled when it is not nil: a cancel or a terminate addressed to a run that has
// continued as new acts on the END of its chain (cleat#4340). It is the body the deadlock retry wraps, so the chain walk is retried with it. See PostgresStore.preemptivelySettleTo.
//
// guarded is the `cancel-guarded` form (cleat#3552 S5c-1, S5e-3): admin.lock_tenant_incarnation() takes the tenant row's lock (UPDLOCK, ROWLOCK, as a drop locks it) and names its
// incarnation before any run row is touched, and a row that is missing or is not `incarnation` is ErrIncarnationMoved. The tenant is then read under that lock, and a run whose
// pending_terminal_status is set is refused. None of the refusals is a deadlock or snapshot error, so the retry that wraps this returns it on the first attempt; a retry re-takes the
// tenant lock, and compares it with the same incarnation, along with the rest of the body.
func (s *MSSQLStore) preemptivelySettleOnceTo(ctx context.Context, workflowID, reason, finalStatus string, settled *string, guarded bool, incarnation int64) error {
	hint, err := latestRunInChain(ctx, workflowID, s.successorOfRun)
	if err != nil {
		return fmt.Errorf("%s workflow: resolve the chain: %w", finalStatus, err)
	}
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("%s workflow: begin: %w", finalStatus, err)
	}
	defer tx.Rollback()
	if guarded {
		if err := mssqlGuardTenant(ctx, tx, s.tenantID, incarnation); err != nil {
			return fmt.Errorf("%s workflow: %w", finalStatus, err)
		}
	}
	addressed := workflowID
	workflowID, err = s.lockChainEndTx(ctx, tx, addressed, hint)
	if err != nil {
		return fmt.Errorf("%s workflow: lock: %w", finalStatus, err)
	}
	if settled != nil {
		*settled = workflowID
	}

	// Does this workflow owe a defer phase? See deferPhaseOwed. UPDLOCK holds
	// the row for the UPDATE that follows, so the status this reads is the
	// status that gets marked.
	var curStatus string
	var hasDefers, compacted int
	err = tx.QueryRowContext(ctx, `
		SELECT w.status,
		       -- e.tenant_id = @p2 DIRECTLY, not via w.tenant_id -- cleat#2059.
		       -- event_history's clustered key realigns to (tenant_id,
		       -- workflow_id, step), so a predicate naming only workflow_id
		       -- would lose its seek path. @p2 is the same tenant value
		       -- w.tenant_id is compared against below; comparing e.tenant_id
		       -- to it directly, rather than to w.tenant_id (a column-to-column
		       -- correlation), is the same distinction
		       -- TestMSSQLTenantScopedTablesAreQueriedWithATenantPredicate's
		       -- doc comment draws between a restriction to the caller and a
		       -- join condition between two tables -- but that guard's static
		       -- scan does NOT actually reach this subquery (confirmed by
		       -- cleat-review: removing this predicate does not fail it; see
		       -- cleat#3289, filed to widen the scan to nested subqueries like
		       -- this one). The seek-path reasoning above is why this
		       -- predicate is here regardless of whether the guard enforces
		       -- it.
		       CASE WHEN EXISTS(SELECT 1 FROM event_history e
		                        WHERE e.workflow_id = w.id AND e.tenant_id = @p2
		                          AND e.event_type = 'defer')
		            THEN 1 ELSE 0 END,
		       CASE WHEN w.compaction_state IS NOT NULL THEN 1 ELSE 0 END
		FROM workflow_instances w WITH (UPDLOCK, ROWLOCK)
		WHERE w.id = @p1 AND w.tenant_id = @p2
	`, sql.Named("p1", workflowID), sql.Named("p2", s.tenantID)).Scan(&curStatus, &hasDefers, &compacted)
	if errors.Is(err, sql.ErrNoRows) {
		// Not wrapped, for the same reason the RowsAffected == 0 arm below is
		// not: withRollbackGuaranteedRetry must see it plainly rather than
		// retry a lookup that will keep answering the same thing.
		return ErrWorkflowNotFound
	}
	if err != nil {
		return fmt.Errorf("%s workflow: read: %w", finalStatus, err)
	}

	// cleat#1975 (D3): settled is final. See PostgresStore.TerminateWorkflow's
	// doc comment for the dead-letter exception. Not a rollback-guaranteed
	// class (isMSSQLRollbackGuaranteed only checks deadlock/snapshot errors),
	// so withRollbackGuaranteedRetry returns it on the first attempt.
	if isSettledStatus(curStatus) && !(finalStatus == statusTerminated && curStatus == statusDeadLettered) {
		return settledRefusal(addressed, workflowID, curStatus, finalStatus)
	}
	if guarded {
		if err := mssqlRefuseIfDeferPhase(ctx, tx, workflowID, s.tenantID, finalStatus); err != nil {
			return err
		}
	}

	if deferPhaseOwed(curStatus, hasDefers == 1, compacted == 1) {
		// Phase 1 of the two-phase transition: mark, do not finalize. See
		// PostgresStore.TerminateWorkflow for why next_wake_at moves and why
		// nothing is released here.
		if _, err := tx.ExecContext(ctx, `
			UPDATE workflow_instances
			SET status = @p4,
			    pending_terminal_status = @p6,
			    defer_phase_deadline = DATEADD(SECOND, @p5, SYSUTCDATETIME()),
			    error_msg = @p2,
			    next_wake_at = SYSUTCDATETIME(),
			    assigned_to = NULL,
			    generation = generation + 1
			WHERE id = @p1 AND tenant_id = @p3
		`, sql.Named("p1", workflowID), sql.Named("p2", reason), sql.Named("p3", s.tenantID),
			sql.Named("p4", statusTerminating), sql.Named("p5", int(deferPhaseTimeout.Seconds())), sql.Named("p6", finalStatus)); err != nil {
			return fmt.Errorf("%s workflow: mark defer phase: %w", finalStatus, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("%s workflow commit: %w", finalStatus, err)
		}
		return nil
	}

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = @p4,
		    error_msg = @p2,
		    completed_at = SYSUTCDATETIME(),
		    completed_by = assigned_to, assigned_to = NULL,
		    generation = generation + 1,
		    pending_terminal_status = NULL,
		    defer_phase_deadline = NULL
		WHERE id = @p1 AND tenant_id = @p3
	`, sql.Named("p1", workflowID), sql.Named("p2", reason), sql.Named("p3", s.tenantID), sql.Named("p4", finalStatus))
	if err != nil {
		return fmt.Errorf("%s workflow: %w", finalStatus, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s workflow: rows affected: %w", finalStatus, err)
	}
	if n == 0 {
		// Not wrapped, so withRollbackGuaranteedRetry's
		// isMSSQLRollbackGuaranteed check sees it plainly and returns rather
		// than retrying a lookup that will keep answering the same thing.
		return ErrWorkflowNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("%s workflow commit: %w", finalStatus, err)
	}
	releaseWorkflowResources(s.log(), s, workflowID)
	// IMPROVEMENT-PLAN 3.79. Terminate is a terminal transition, and the close
	// policy is what stops a closed parent leaving orphans behind. Every other
	// terminal path enforces it -- FinalizeWorkflowSegment for done/failed, and
	// adminForceResolve, which is an operator verb on an unclaimed workflow
	// exactly like this one. This path did not, so terminating a parent left
	// its TERMINATE children running while force-completing the same parent
	// failed them, with nothing recording why the two differed.
	s.enforceParentClosePolicy(context.Background(), workflowID, parentOutcomeMessage(finalStatus))
	return nil
}

// mssqlRefuseIfDeferPhase is the guarded cancel's run-row predicate for SQL Server (cleat#3552 S5c-1): ErrDeferPhaseInProgress when the run's pending_terminal_status is set. The caller
// holds the run's UPDLOCK in tx, so no writer can change the marker before this transaction ends. The error is returned plainly, so the deadlock retry does not retry it.
func mssqlRefuseIfDeferPhase(ctx context.Context, tx *sql.Tx, workflowID, tenantID, verb string) error {
	var pending sql.NullString
	switch err := tx.QueryRowContext(ctx, `SELECT pending_terminal_status FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2`, workflowID, tenantID).Scan(&pending); {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		return ErrWorkflowNotFound
	default:
		return fmt.Errorf("%s workflow: read the defer-phase marker: %w", verb, err)
	}
	if pending.Valid {
		return ErrDeferPhaseInProgress
	}
	return nil
}

// lockChainEndTx locks the END of addressed's continue-as-new chain in tx and returns its id, walking from hint (cleat#4340). See PostgresStore.lockChainEndTx. A deadlock error is
// returned with its type intact (wrapped, never flattened), so the retry that wraps every caller still recognises it.
func (s *MSSQLStore) lockChainEndTx(ctx context.Context, tx *sql.Tx, addressed, hint string) (string, error) {
	return lockChainEnd(addressed, hint,
		func(run string) (string, bool, error) {
			var status string
			switch err := tx.QueryRowContext(ctx, `SELECT status FROM workflow_instances WITH (UPDLOCK, ROWLOCK) WHERE id = @p1 AND tenant_id = @p2`, run, s.tenantID).Scan(&status); {
			case errors.Is(err, sql.ErrNoRows):
				return "", false, nil
			case err != nil:
				return "", false, err
			}
			return status, true, nil
		},
		func(run string) (string, error) {
			return successorScan(tx.QueryRowContext(ctx, `SELECT id FROM workflow_instances WHERE continued_from = @p1 AND tenant_id = @p2`, run, s.tenantID))
		})
}

// CancelWorkflowReceipt, TerminateWorkflowReceipt and RequestCancellationReceipt implement SettleReceiptStore: the same verbs, with the same deadlock retry, saying which run they
// acted on (cleat#4340).
func (s *MSSQLStore) CancelWorkflowReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var acted string
	err := withRollbackGuaranteedRetry(ctx, "cancel workflow", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.preemptivelySettleOnceTo(ctx, workflowID, reason, statusCancelled, &acted, false, 0)
	})
	return settleReceiptFor(workflowID, acted), err
}

// CancelWorkflowGuardedReceipt is CancelWorkflowReceipt under the guard of `cancel-guarded` (cleat#3552 S5c-1), with the same deadlock retry. See PostgresStore.CancelWorkflowGuardedReceipt.
func (s *MSSQLStore) CancelWorkflowGuardedReceipt(ctx context.Context, workflowID, reason string, incarnation int64) (SettleReceipt, error) {
	var acted string
	err := withRollbackGuaranteedRetry(ctx, "cancel workflow", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.preemptivelySettleOnceTo(ctx, workflowID, reason, statusCancelled, &acted, true, incarnation)
	})
	return settleReceiptFor(workflowID, acted), err
}

func (s *MSSQLStore) TerminateWorkflowReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var acted string
	err := withRollbackGuaranteedRetry(ctx, "terminate workflow", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.preemptivelySettleOnceTo(ctx, workflowID, reason, statusTerminated, &acted, false, 0)
	})
	return settleReceiptFor(workflowID, acted), err
}

func (s *MSSQLStore) RequestCancellationReceipt(ctx context.Context, workflowID, reason string) (SettleReceipt, error) {
	var acted string
	err := withRollbackGuaranteedRetry(ctx, "request cancellation", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.requestCancellationOnceTo(ctx, workflowID, reason, &acted, false, 0)
	})
	return settleReceiptFor(workflowID, acted), err
}

// RequestCancellationGuardedReceipt is RequestCancellationReceipt under the guard of `cancel-guarded` (cleat#3552 S5c-1), with the same deadlock retry.
func (s *MSSQLStore) RequestCancellationGuardedReceipt(ctx context.Context, workflowID, reason string, incarnation int64) (SettleReceipt, error) {
	var acted string
	err := withRollbackGuaranteedRetry(ctx, "request cancellation", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.requestCancellationOnceTo(ctx, workflowID, reason, &acted, true, incarnation)
	})
	return settleReceiptFor(workflowID, acted), err
}
