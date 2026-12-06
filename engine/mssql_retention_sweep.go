package engine

import "context"

var _ RetentionSweepRecorder = (*MSSQLStore)(nil)

// RecordRetentionSweep writes this tenant's record. READ: the SQL below takes the maximum cutoff and resets counts in its own transaction.
func (s *MSSQLStore) RecordRetentionSweep(ctx context.Context, r RetentionSweepRecord) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `MERGE dbo.workflow_retention_sweeps WITH (HOLDLOCK) AS target
 USING (VALUES (@p2, @p3, @p4)) AS source(arm, cutoff, swept_at)
 ON target.tenant_id = @p1 AND target.arm = source.arm
 WHEN MATCHED THEN UPDATE SET cutoff = CASE WHEN target.cutoff < source.cutoff THEN source.cutoff ELSE target.cutoff END,
 swept_at = source.swept_at, rows_deleted = NULL, rows_cleared = NULL
 WHEN NOT MATCHED THEN INSERT (tenant_id, arm, cutoff, swept_at, rows_deleted, rows_cleared)
 VALUES (@p1, source.arm, source.cutoff, source.swept_at, NULL, NULL);`, s.tenantID, r.Arm, r.Cutoff.UTC(), retentionSweepTime(r.SweptAt)); err != nil {
		return err
	}
	return tx.Commit()
}

// RecordRetentionSweepCounts writes this tenant's record. READ: the SQL below updates counts only for the matching sweep.
func (s *MSSQLStore) RecordRetentionSweepCounts(ctx context.Context, c RetentionSweepCounts) error {
	tx, err := s.beginTxWithContext(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `UPDATE dbo.workflow_retention_sweeps SET rows_deleted = @p3, rows_cleared = @p4 WHERE tenant_id = @p1 AND arm = @p2 AND swept_at = @p5`, s.tenantID, c.Arm, c.Deleted, c.Cleared, retentionSweepTime(c.SweptAt)); err != nil {
		return err
	}
	return tx.Commit()
}
