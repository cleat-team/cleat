package engine

import (
	"context"
	"fmt"
	"time"
)

// The MySQL half of the capability_check release counter (cleat#4946), in its own file because the file's NAME is what makes the MySQL
// tenant-predicate guard (mysql_tenant_predicate_test.go, looksLikeMySQL) scan these statements: it recognises a MySQL statement by a
// `mysql_` filename prefix or by a MySQL-only marker, and these statements carry neither. In capability_check_release_counter.go it
// would never see them -- the shape cleat#4857 recorded for the plugin_check counter, whose deliberate mutant (deleting
// `AND tenant_id = ?` from the release) stayed green until its MySQL half moved into a `mysql_`-prefixed file.

// ReleaseForCapabilityCheck is copied from ReleaseWorkflow. The release always changes assigned_to, so RowsAffected (rows CHANGED on
// MySQL) of 0 still means a lost fence.
func (s *MySQLStore) ReleaseForCapabilityCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("release for capability check: begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, next_wake_at = ?,
		    capability_check_releases = capability_check_releases + 1
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, capMySQLWakeTime(nextWakeAt), workflowID, workerID, s.tenantID, generation)
	if err != nil {
		return fmt.Errorf("release for capability check: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("release for capability check: rows affected: %w", err)
	}
	if rows == 0 {
		return ErrFenceLost
	}
	return tx.Commit()
}

// ClearCapabilityCheckReleases is one autocommit statement, as MySQL's ClearEventWriteFailures is, and ignores the row count.
func (s *MySQLStore) ClearCapabilityCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error {
	if _, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances
		SET capability_check_releases = 0
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ? AND capability_check_releases <> 0
	`, workflowID, workerID, s.tenantID, generation); err != nil {
		return fmt.Errorf("clear capability check releases: %w", err)
	}
	return nil
}
