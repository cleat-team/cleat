package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// FinalizeDeferPhase is SQL Server's half of the two-phase terminal transition.
// See PostgresStore.FinalizeDeferPhase for what it is and why it is not an arm
// of FinalizeWorkflowSegment.
func (s *MSSQLStore) FinalizeDeferPhase(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord) error {
	return withRollbackGuaranteedRetry(ctx, "finalize defer phase", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		return s.finalizeDeferPhaseOnce(ctx, runID, workerID, generation, newEvents)
	})
}

func (s *MSSQLStore) finalizeDeferPhaseOnce(ctx context.Context, runID, workerID string, generation int64, newEvents []EventRecord) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return fmt.Errorf("finalize defer phase: begin tx: %w", err)
	}
	defer tx.Rollback()

	if err := s.appendEventsInTx(ctx, tx, runID, newEvents); err != nil {
		return fmt.Errorf("finalize defer phase: append events: %w", err)
	}

	// OUTPUT ... INTO a table variable, then SELECT from it (cleat#4553): SQL
	// Server refuses a bare OUTPUT against a table carrying an enabled trigger
	// of that DML type (Msg 334), and the change feed's SQL Server producer is
	// an AFTER UPDATE trigger on workflow_instances.
	//
	// A zero-row finalize must still reach Scan as sql.ErrNoRows, unwrapped, or
	// ErrFenceLost is never returned and withRollbackGuaranteedRetry sees a
	// wrapped error it cannot classify. The trailing SELECT does that: it is the
	// batch's only result set, and an empty table variable gives it no rows.
	var appliedStatus string
	err = tx.QueryRowContext(ctx, `
		DECLARE @applied TABLE (status nvarchar(32) NOT NULL);
		UPDATE workflow_instances
		SET status = pending_terminal_status,
		    pending_terminal_status = NULL,
		    defer_phase_deadline = NULL,
		    completed_at = SYSUTCDATETIME(),
		    assigned_to = NULL
		OUTPUT INSERTED.status
		  INTO @applied
		WHERE id = @p1
		  AND assigned_to = @p2
		  AND generation = @p3
		  AND pending_terminal_status IS NOT NULL
		  AND tenant_id = @p4;
		SELECT status FROM @applied
	`, sql.Named("p1", runID), sql.Named("p2", workerID),
		sql.Named("p3", generation), sql.Named("p4", s.tenantID)).Scan(&appliedStatus)
	if errors.Is(err, sql.ErrNoRows) {
		// Not wrapped: withRollbackGuaranteedRetry must see it plainly rather
		// than retry a fence that has already moved on.
		return ErrFenceLost
	}
	if err != nil {
		return fmt.Errorf("finalize defer phase: %w", err)
	}
	// See the PostgreSQL FinalizeDeferPhase for why a non-done outcome is copied to the run's idempotency key here.
	if appliedStatus != statusDone {
		if _, err := tx.ExecContext(ctx, `
			UPDATE idempotency_keys
			SET error_msg = (SELECT error_msg FROM workflow_instances WHERE id = @p1 AND tenant_id = @p2)
			WHERE workflow_id = @p1 AND tenant_id = @p2
		`, sql.Named("p1", runID), sql.Named("p2", s.tenantID)); err != nil {
			s.log().WarnContext(ctx, "idempotency update failed", "error", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("finalize defer phase commit: %w", err)
	}

	releaseWorkflowResources(s.log(), s, runID)
	s.enforceParentClosePolicy(context.Background(), runID, parentOutcomeMessage(appliedStatus))
	return nil
}

// ExpireDeferPhases is SQL Server's half; see PostgresStore.ExpireDeferPhases.
func (s *MSSQLStore) ExpireDeferPhases(ctx context.Context) (int, error) {
	var out int
	err := withRollbackGuaranteedRetry(ctx, "expire defer phases", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		out, err = s.expireDeferPhasesOnce(ctx)
		return err
	})
	if err != nil {
		return 0, err
	}
	return out, nil
}

func (s *MSSQLStore) expireDeferPhasesOnce(ctx context.Context) (int, error) {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return 0, fmt.Errorf("expire defer phases: begin: %w", err)
	}
	defer tx.Rollback()

	// OUTPUT ... INTO, same reason as the finalize above and the two claim
	// statements in mssql_lifecycle.go (cleat#4553, Msg 334).
	// scanExpiredDeferPhases reads the batch's one result set -- the trailing
	// SELECT -- exactly as it read the bare OUTPUT before.
	rows, err := tx.QueryContext(ctx, `
		DECLARE @expired TABLE (id nvarchar(255) NOT NULL, status nvarchar(32) NOT NULL);
		UPDATE workflow_instances
		SET status = pending_terminal_status,
		    pending_terminal_status = NULL,
		    defer_phase_deadline = NULL,
		    completed_at = SYSUTCDATETIME(),
		    assigned_to = NULL,
		    generation = generation + 1
		OUTPUT INSERTED.id, INSERTED.status
		  INTO @expired
		WHERE pending_terminal_status IS NOT NULL
		  AND defer_phase_deadline < SYSUTCDATETIME()
		  AND tenant_id = @p1;
		SELECT id, status FROM @expired
	`, sql.Named("p1", s.tenantID))
	if err != nil {
		return 0, fmt.Errorf("expire defer phases: %w", err)
	}
	expired, err := scanExpiredDeferPhases(rows)
	if err != nil {
		return 0, fmt.Errorf("expire defer phases: scan: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("expire defer phases commit: %w", err)
	}

	for _, wf := range expired {
		s.log().WarnContext(ctx, "defer phase outran its deadline; applying the recorded outcome without the cleanup",
			"workflow_id", wf.id, "timeout", deferPhaseTimeout)
		releaseWorkflowResources(s.log(), s, wf.id)
		s.enforceParentClosePolicy(context.Background(), wf.id, parentOutcomeMessage(wf.status))
	}
	return len(expired), nil
}
