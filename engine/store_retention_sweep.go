package engine

import "context"

var _ RetentionSweepRecorder = (*PostgresStore)(nil)

// RecordRetentionSweep writes this tenant's record. READ: the SQL below takes the maximum cutoff and resets counts in its own transaction.
func (s *PostgresStore) RecordRetentionSweep(ctx context.Context, r RetentionSweepRecord) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO workflow_retention_sweeps AS r (tenant_id, arm, cutoff, swept_at, rows_deleted, rows_cleared)
 VALUES ($1, $2, $3, $4, NULL, NULL)
 ON CONFLICT (tenant_id, arm) DO UPDATE SET cutoff = GREATEST(r.cutoff, EXCLUDED.cutoff),
 swept_at = EXCLUDED.swept_at, rows_deleted = NULL, rows_cleared = NULL`, s.tenantID, r.Arm, r.Cutoff.UTC(), retentionSweepTime(r.SweptAt)); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordRetentionSweepCounts writes this tenant's record. READ: the SQL below updates counts only for the matching sweep.
func (s *PostgresStore) RecordRetentionSweepCounts(ctx context.Context, c RetentionSweepCounts) error {
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE workflow_retention_sweeps SET rows_deleted = $3, rows_cleared = $4 WHERE tenant_id = $1 AND arm = $2 AND swept_at = $5`, s.tenantID, c.Arm, c.Deleted, c.Cleared, retentionSweepTime(c.SweptAt)); err != nil {
		return err
	}
	return tx.Commit()
}
