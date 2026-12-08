package engine

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

func TestShardedStoreDoesNotRecordRetentionSweeps(t *testing.T) {
	if _, ok := any((*ShardedStore)(nil)).(RetentionSweepRecorder); ok {
		t.Fatal("one shard cannot represent the tenant's cutoff")
	}
}

func TestRetentionSweepRecordOnEveryStore(t *testing.T) {
	for _, b := range registeredBackends {
		t.Run(b.Name(), func(t *testing.T) {
			st, cleanup := b.Setup(t)
			defer cleanup()
			ctx := context.Background()
			r := st.(RetentionSweepRecorder)
			now := time.Date(2026, 12, 6, 12, 0, 0, 123456789, time.UTC)
			read := func() (time.Time, sql.NullInt64, sql.NullInt64) {
				t.Helper()
				var cutoff time.Time
				var deleted, cleared sql.NullInt64
				query := "SELECT cutoff, rows_deleted, rows_cleared FROM workflow_retention_sweeps WHERE tenant_id = $1 AND arm = 'events'"
				var row *sql.Row
				switch s := st.(type) {
				case *PostgresStore:
					tx, err := s.beginTxWithRLS(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback() }()
					row = tx.QueryRowContext(ctx, query, s.tenantID)
				case *MySQLStore:
					row = s.db.QueryRowContext(ctx, "SELECT cutoff, rows_deleted, rows_cleared FROM workflow_retention_sweeps WHERE tenant_id = ? AND arm = 'events'", s.tenantID)
				case *MSSQLStore:
					tx, err := s.beginTxWithContext(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = tx.Rollback() }()
					row = tx.QueryRowContext(ctx, "SELECT cutoff, rows_deleted, rows_cleared FROM dbo.workflow_retention_sweeps WHERE tenant_id = @p1 AND arm = 'events'", s.tenantID)
				}
				if err := row.Scan(&cutoff, &deleted, &cleared); err != nil {
					t.Fatal(err)
				}
				return cutoff, deleted, cleared
			}
			record := RetentionSweepRecord{Arm: RetentionArmEvents, Cutoff: retentionSweepTime(now), SweptAt: now}
			if err := r.RecordRetentionSweep(ctx, record); err != nil {
				t.Fatal(err)
			}
			cutoff, d, c := read()
			if !cutoff.Equal(retentionSweepTime(now)) || d.Valid || c.Valid {
				t.Fatalf("record alone: %v %v %v", cutoff, d, c)
			}
			n := int64(7)
			counts := RetentionSweepCounts{Arm: record.Arm, SweptAt: now, Deleted: 11, Cleared: &n}
			if err := r.RecordRetentionSweepCounts(ctx, counts); err != nil {
				t.Fatal(err)
			}
			_, d, c = read()
			if !d.Valid || d.Int64 != 11 || !c.Valid || c.Int64 != 7 {
				t.Fatalf("counts did not land: %v %v", d, c)
			}
			record.Cutoff = now.Add(-24 * time.Hour)
			record.SweptAt = now.Add(time.Second)
			if err := r.RecordRetentionSweep(ctx, record); err != nil {
				t.Fatal(err)
			}
			cutoff, d, c = read()
			if !cutoff.Equal(retentionSweepTime(now)) || d.Valid || c.Valid {
				t.Fatalf("running max/reset: %v %v %v", cutoff, d, c)
			}
			if err := r.RecordRetentionSweepCounts(ctx, counts); err != nil {
				t.Fatal(err)
			}
			_, d, c = read()
			if d.Valid || c.Valid {
				t.Fatal("superseded counts attached to newer sweep")
			}
		})
	}
}
