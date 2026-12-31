package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/lib/pq"
)

// Admin re-replay -- IMPROVEMENT-PLAN 3.20's third body, and the one that was
// deliberately left a stub until 1.4 phases D-F existed.
//
// It resets a stopped workflow to 'ready' so the dispatcher picks it up and
// replays its recorded history, continuing from where it stopped. That is not
// the same as the dead-letter reprocess path, which starts a *new* run from the
// definition and input: this one preserves every step already recorded, so a
// workflow that failed on its ninth call does not re-issue the first eight.
//
// Why it needed D-F rather than a fourth UPDATE, which is what 3.20 warned
// about: replaying a history whose last call was left mid-flight by a crash
// means replaying into an [AMBIGUOUS] step. Before phase E there was no way to
// resolve one, and before phase F no way for an operator to. Re-replaying into
// an unresolved ambiguity just reproduces the same failure, which is why
// ReReplay refuses it and says which step to resolve first.

// adminReReplayMiss turns a zero-row re-replay UPDATE into the specific reason.
// Three outcomes rather than adminResolveMiss's two: the status precondition
// can fail with the generation matching, and reporting that as a generation
// mismatch would send an operator looking for a concurrent writer that does not
// exist.
func adminReReplayMiss(status string, stored, requested int64, workflowID string, found bool, successor string) error {
	if !found {
		return adminNotFound(adminActionReReplay, workflowID)
	}
	if stored != requested {
		return adminGenerationMismatch(adminActionReReplay, workflowID, stored, requested)
	}
	// cleat#1985: a run that has a successor is final, whatever its status. The statement refuses it in SQL, so a reset that lands between the
	// engine's pre-check and this statement is refused here, and says why.
	if successor != "" {
		return adminErrorf(ErrAdminStateConflict,
			"admin %s: workflow %s already has a successor run %s (it continued as new or was reset); re-replay that run instead",
			adminActionReReplay, workflowID, successor)
	}
	return adminErrorf(ErrAdminStateConflict,
		"admin %s: workflow %s is %s, and only %v can be re-replayed",
		adminActionReReplay, workflowID, status, reReplayableStatuses)
}

// reReplayAudit is the audit record for a re-replay. It reuses adminForce so
// the operator/action/reason mapping stays in the one place EventFromRecord
// reverses.
func reReplayAudit(operator string, replaced *AdminReplacedOutcome) adminForce {
	return adminForce{action: adminActionReReplay, operator: operator, replaced: replaced}
}

func (s *PostgresStore) AdminReReplay(ctx context.Context, workflowID string, generation int64, operator string) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return fmt.Errorf("admin %s: begin: %w", adminActionReReplay, err)
	}
	defer tx.Rollback()

	// Read the outcome BEFORE the statement that erases it, inside the same
	// transaction. RETURNING cannot serve: it yields post-update values, which
	// for these four columns is NULL -- the state being recorded. cleat#1185.
	// Lock order: the instance row first, because the audit event below
	// bumps workflow_instances.event_count after the lease UPDATE -- see
	// adminForceResolve for why every path that writes both takes the
	// instance row first. A missing row is left to the UPDATE's miss path.
	if _, err := tx.ExecContext(ctx, `
		SELECT id FROM workflow_instances WHERE id = $1 AND tenant_id = $2 FOR NO KEY UPDATE
	`, workflowID, s.tenantID); err != nil {
		return fmt.Errorf("admin %s: lock instance: %w", adminActionReReplay, err)
	}

	replaced, err := readReplacedOutcome(ctx, tx, s.dialect, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("admin %s: %w", adminActionReReplay, err)
	}

	// Since cleat#3245 B3c the lease row holds the only copy of these columns
	// that is written, so its UPDATE carries the generation fence.
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_leases
		SET status = 'ready', assigned_to = NULL, heartbeat_at = NULL,
		    next_wake_at = now(), generation = generation + 1
		WHERE id = $1 AND tenant_id = $2 AND generation = $3
		  AND status = ANY($4)
		  AND NOT EXISTS (SELECT 1 FROM workflow_leases s WHERE s.continued_from = $1 AND s.tenant_id = $2)
	`, workflowID, s.tenantID, generation, pq.Array(reReplayableStatuses))
	if err != nil {
		return fmt.Errorf("admin %s: %w", adminActionReReplay, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("admin %s: rows affected: %w", adminActionReReplay, err)
	}
	if n == 0 {
		// cleat#3245 Phase 3 step 3 piece C: reads workflow_leases rather
		// than workflow_instances -- same reasoning as adminResolveMiss
		// (store_admin.go): a diagnostic read on the n==0 branch, no lock,
		// and the mirror a few lines below (piece 4c) already keeps
		// workflow_leases' status/generation in sync for every row this
		// could be reached for.
		var status string
		var stored int64
		err := tx.QueryRowContext(ctx,
			`SELECT status, generation FROM workflow_leases WHERE id = $1 AND tenant_id = $2`,
			workflowID, s.tenantID).Scan(&status, &stored)
		if errors.Is(err, sql.ErrNoRows) {
			return adminReReplayMiss("", 0, generation, workflowID, false, "")
		}
		if err != nil {
			return fmt.Errorf("admin %s: resolve miss for workflow %s: %w", adminActionReReplay, workflowID, err)
		}
		succ, err := pgSuccessorInTx(ctx, tx, s.tenantID, workflowID)
		if err != nil {
			return fmt.Errorf("admin %s: resolve miss for workflow %s: %w", adminActionReReplay, workflowID, err)
		}
		return adminReReplayMiss(status, stored, generation, workflowID, true, succ)
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE workflow_payloads SET error_msg = NULL, error_code = NULL, error_op = NULL, completed_at = NULL WHERE id = $1
	`, workflowID); err != nil {
		return fmt.Errorf("admin %s: payload: %w", adminActionReReplay, err)
	}

	if err := s.adminAppendAudit(ctx, tx, workflowID, reReplayAudit(operator, replaced)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *MySQLStore) AdminReReplay(ctx context.Context, workflowID string, generation int64, operator string) error {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("admin %s: begin: %w", adminActionReReplay, err)
	}
	defer tx.Rollback()

	// Read the outcome BEFORE the statement that erases it, inside the same
	// transaction. RETURNING cannot serve: it yields post-update values, which
	// for these four columns is NULL -- the state being recorded. cleat#1185.
	replaced, err := readReplacedOutcome(ctx, tx, s.dialect, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("admin %s: %w", adminActionReReplay, err)
	}

	// IN (?,?,?) expanded from the shared list rather than written out, so the
	// three dialects cannot drift on which statuses are re-replayable.
	//nolint:gosec // G202: the only concatenated fragment is sqlPlaceholders(), which emits "?" or "@pN" and nothing else. The statuses themselves are bound as arguments.
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances w
		LEFT JOIN workflow_instances s ON s.continued_from = w.id AND s.tenant_id = w.tenant_id
		SET w.status = 'ready', w.assigned_to = NULL, w.heartbeat_at = NULL,
		    w.completed_at = NULL, w.error_msg = NULL, w.error_code = NULL, w.error_op = NULL,
		    w.next_wake_at = NOW(6), w.generation = w.generation + 1
		WHERE w.id = ? AND w.tenant_id = ? AND w.generation = ?
		  AND w.status IN (`+sqlPlaceholders(len(reReplayableStatuses), "?")+`)
		  AND s.id IS NULL
	`, append([]any{workflowID, s.tenantID, generation}, statusArgs()...)...)
	if err != nil {
		return fmt.Errorf("admin %s: %w", adminActionReReplay, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("admin %s: rows affected: %w", adminActionReReplay, err)
	}
	if n == 0 {
		var status string
		var stored int64
		err := tx.QueryRowContext(ctx,
			`SELECT status, generation FROM workflow_instances WHERE id = ? AND tenant_id = ?`,
			workflowID, s.tenantID).Scan(&status, &stored)
		if errors.Is(err, sql.ErrNoRows) {
			return adminReReplayMiss("", 0, generation, workflowID, false, "")
		}
		if err != nil {
			return fmt.Errorf("admin %s: resolve miss for workflow %s: %w", adminActionReReplay, workflowID, err)
		}
		var succ sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT id FROM workflow_instances WHERE continued_from = ? AND tenant_id = ? LIMIT 1`, workflowID, s.tenantID).Scan(&succ); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("admin %s: resolve miss for workflow %s: %w", adminActionReReplay, workflowID, err)
		}
		return adminReReplayMiss(status, stored, generation, workflowID, true, succ.String)
	}

	if err := s.adminAppendAudit(ctx, tx, workflowID, reReplayAudit(operator, replaced)); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *MSSQLStore) AdminReReplay(ctx context.Context, workflowID string, generation int64, operator string) error {
	return withRollbackGuaranteedRetry(ctx, "admin "+adminActionReReplay,
		mssqlTxRetries, mssqlTxRetryDelay, func() error {
			return s.adminReReplayOnce(ctx, workflowID, generation, operator)
		})
}

func (s *MSSQLStore) adminReReplayOnce(ctx context.Context, workflowID string, generation int64, operator string) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("admin %s: begin: %w", adminActionReReplay, err)
	}
	defer tx.Rollback()

	// Read the outcome BEFORE the statement that erases it, inside the same
	// transaction. RETURNING cannot serve: it yields post-update values, which
	// for these four columns is NULL -- the state being recorded. cleat#1185.
	replaced, err := readReplacedOutcome(ctx, tx, s.dialect, workflowID, s.tenantID)
	if err != nil {
		return fmt.Errorf("admin %s: %w", adminActionReReplay, err)
	}

	//nolint:gosec // G202: as above -- sqlPlaceholders() only, statuses bound as arguments.
	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = 'ready', assigned_to = NULL, heartbeat_at = NULL,
		    completed_at = NULL, error_msg = NULL, error_code = NULL, error_op = NULL,
		    next_wake_at = SYSUTCDATETIME(), generation = generation + 1
		WHERE id = @p1 AND tenant_id = @p2 AND generation = @p3
		  AND status IN (`+sqlPlaceholders(len(reReplayableStatuses), "@p")+`)
		  AND NOT EXISTS (SELECT 1 FROM workflow_instances s WHERE s.continued_from = @p1 AND s.tenant_id = @p2)
	`, append([]any{workflowID, s.tenantID, generation}, statusArgs()...)...)
	if err != nil {
		return fmt.Errorf("admin %s: %w", adminActionReReplay, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("admin %s: rows affected: %w", adminActionReReplay, err)
	}
	if n == 0 {
		var status string
		var stored int64
		err := tx.QueryRowContext(ctx,
			`SELECT status, generation FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2`,
			workflowID, s.tenantID).Scan(&status, &stored)
		if errors.Is(err, sql.ErrNoRows) {
			return adminReReplayMiss("", 0, generation, workflowID, false, "")
		}
		if err != nil {
			return fmt.Errorf("admin %s: resolve miss for workflow %s: %w", adminActionReReplay, workflowID, err)
		}
		var succ sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT TOP 1 id FROM workflow_instances WHERE continued_from = @p1 AND tenant_id = @p2`, workflowID, s.tenantID).Scan(&succ); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("admin %s: resolve miss for workflow %s: %w", adminActionReReplay, workflowID, err)
		}
		return adminReReplayMiss(status, stored, generation, workflowID, true, succ.String)
	}

	if err := s.adminAppendAudit(ctx, tx, workflowID, reReplayAudit(operator, replaced)); err != nil {
		return err
	}
	return tx.Commit()
}

// statusArgs returns reReplayableStatuses as driver args.
func statusArgs() []any {
	out := make([]any, len(reReplayableStatuses))
	for i, s := range reReplayableStatuses {
		out[i] = s
	}
	return out
}

// sqlPlaceholders builds "?,?,?" or "@p4,@p5,@p6" for an IN list. MSSQL's
// named parameters are positional here: the three fixed args above occupy
// @p1-@p3, so the list starts at @p4.
func sqlPlaceholders(n int, style string) string {
	out := ""
	for i := 0; i < n; i++ {
		if i > 0 {
			out += ","
		}
		if style == "?" {
			out += "?"
		} else {
			out += fmt.Sprintf("@p%d", i+4)
		}
	}
	return out
}

// pgSuccessorInTx reads, in the caller's transaction, the run that continued FROM run (a continue-as-new or a reset), or "" when there is none.
// successorOfRun opens a transaction of its own, so it cannot be used inside one.
func pgSuccessorInTx(ctx context.Context, tx *sql.Tx, tenantID, run string) (string, error) {
	return successorScan(tx.QueryRowContext(ctx, `SELECT id FROM workflow_leases WHERE continued_from = $1 AND tenant_id = $2`, run, tenantID))
}
