package engine

import (
	"context"
	"fmt"
	"time"
)

// The MySQL half of the plugin_check release counter (cleat#4857), in its own file because the file's NAME is what makes the MySQL
// tenant-predicate guard (mysql_tenant_predicate_test.go, looksLikeMySQL) scan these statements: it recognises a MySQL statement by a
// `mysql_` filename prefix or by a MySQL-only marker, and these statements carry neither. In plugin_check_release_counter.go it never
// saw them, which a deliberate mutant (deleting `AND tenant_id = ?` from the release) showed by staying green.

// ReleaseForPluginCheck is copied from ReleaseWorkflow. The release always changes assigned_to, so RowsAffected (rows CHANGED on
// MySQL) of 0 still means a lost fence.
func (s *MySQLStore) ReleaseForPluginCheck(ctx context.Context, workflowID, workerID string, generation int64, nextWakeAt time.Time) error {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("release for plugin check: begin: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.ExecContext(ctx, `
		UPDATE workflow_instances
		SET status = CASE WHEN pending_terminal_status IS NOT NULL
		                  THEN 'terminating' ELSE 'ready' END,
		    assigned_to = NULL, next_wake_at = ?,
		    plugin_check_releases = plugin_check_releases + 1
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ?
	`, capMySQLWakeTime(nextWakeAt), workflowID, workerID, s.tenantID, generation)
	if err != nil {
		return fmt.Errorf("release for plugin check: %w", err)
	}
	rows, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("release for plugin check: rows affected: %w", err)
	}
	if rows == 0 {
		return ErrFenceLost
	}
	return tx.Commit()
}

// ClearPluginCheckReleases is one autocommit statement, as MySQL's ClearEventWriteFailures is, and ignores the row count.
func (s *MySQLStore) ClearPluginCheckReleases(ctx context.Context, workflowID, workerID string, generation int64) error {
	if _, err := s.db.ExecContext(ctx, `
		UPDATE workflow_instances
		SET plugin_check_releases = 0
		WHERE id = ? AND assigned_to = ? AND tenant_id = ? AND generation = ? AND plugin_check_releases <> 0
	`, workflowID, workerID, s.tenantID, generation); err != nil {
		return fmt.Errorf("clear plugin check releases: %w", err)
	}
	return nil
}
