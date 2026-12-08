package engine

import "context"

var _ RetentionSweepRecorder = (*MySQLStore)(nil)

// RecordRetentionSweep writes this tenant's record. READ: the SQL below takes the maximum cutoff and resets counts in its own transaction.
func (s *MySQLStore) RecordRetentionSweep(ctx context.Context, r RetentionSweepRecord) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO workflow_retention_sweeps (tenant_id, arm, cutoff, swept_at, rows_deleted, rows_cleared)
 VALUES (?, ?, ?, ?, NULL, NULL) ON DUPLICATE KEY UPDATE cutoff = GREATEST(cutoff, ?),
 swept_at = ?, rows_deleted = NULL, rows_cleared = NULL`, s.tenantID, r.Arm, r.Cutoff.UTC(), retentionSweepTime(r.SweptAt), r.Cutoff.UTC(), retentionSweepTime(r.SweptAt)); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordRetentionSweepCounts writes this tenant's record. READ: the SQL below updates counts only for the matching sweep.
func (s *MySQLStore) RecordRetentionSweepCounts(ctx context.Context, c RetentionSweepCounts) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE workflow_retention_sweeps SET rows_deleted = ?, rows_cleared = ? WHERE tenant_id = ? AND arm = ? AND swept_at = ?`, c.Deleted, c.Cleared, s.tenantID, c.Arm, retentionSweepTime(c.SweptAt)); err != nil {
		return err
	}
	return tx.Commit()
}
