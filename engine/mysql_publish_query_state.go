package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// PublishQueryState: see the interface. MySQL reports rows CHANGED, not rows MATCHED, so an UPDATE that sets query_state to what it already holds reports zero rows, which is
// exactly what a lost fence looks like. That is not hypothetical: a run that is replayed after a suspension sets the same state again. A zero count is therefore NOT read as a lost
// fence; the fence is asked separately, with a read.
//
// RETRIED ON A LOCK CONFLICT, as finalizeWorkflowSegmentRetrying already is (cleat#4553). Once the change feed's row triggers exist, an emitting publish takes the feed's
// counter row while a child's finalize takes it too and then asks for the parent row this publish holds: InnoDB rolls one back, so this statement can now lose a deadlock (1213)
// where it could not before. retryingLockConflict reruns the WHOLE body, including a fresh beginTx, and returns any other error unwrapped -- so ErrFenceLost still reaches the
// caller as itself.
func (s *MySQLStore) PublishQueryState(ctx context.Context, runID, workerID string, generation int64, queryState map[string]string) error {
	if queryState == nil {
		return nil
	}
	return s.retryingLockConflict("publish query state", func() error {
		return s.publishQueryStateOnce(ctx, runID, workerID, generation, queryState)
	})
}

// publishQueryStateOnce is one attempt. It is the whole previous body: its own transaction, rolled back on every error path, committed on success.
func (s *MySQLStore) publishQueryStateOnce(ctx context.Context, runID, workerID string, generation int64, queryState map[string]string) error {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("publish query state: begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances SET query_state_version = query_state_version + IF(query_state <=> CAST(? AS JSON), 0, 1), query_state = ?
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, queryStateUpdateParam(queryState), queryStateUpdateParam(queryState), runID, workerID, s.tenantID, generation)
	if err != nil {
		return fmt.Errorf("publish query state: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("publish query state: rows affected: %w", err)
	}
	if n == 0 {
		var held int
		err := tx.QueryRowContext(ctx, `
			SELECT 1 FROM workflow_instances
			WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
		`, runID, workerID, s.tenantID, generation).Scan(&held)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrFenceLost
		}
		if err != nil {
			return fmt.Errorf("publish query state: fence: %w", err)
		}
	}
	return tx.Commit()
}
