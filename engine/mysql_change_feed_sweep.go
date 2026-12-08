package engine

// cleat#4553 (MySQL, sweeper). docs/design/change-feed.md section 6 is the specification; PostgreSQL's template is store_change_feed_sweep.go.
//
// THE RULE: the mark is a POSITION. The sweep finds P, the highest position among the tenant's rows older than the cutoff, deletes EVERY row of the tenant at or
// below P (newer by time or not), and sets the mark to P, in one transaction. A cursor below the mark is then refused by ReadChanges, so no cursor sits between a
// deleted row and a kept one.
//
// WHY NO BOUND. A writer takes its position under the counter row's exclusive lock and holds it to commit, so positions commit in position order. Under READ
// COMMITTED, MAX(pos) sees only committed rows, and every position below a committed one is already committed or rolled back: no row can later land at or
// below P. INFERRED from migration 018's counter and InnoDB row locking; TestAMySQLSweepNeverPassesARowOfAnOpenTransaction measures the case of an open writer.
//
// WHY READ COMMITTED. Under the default REPEATABLE READ, `DELETE ... WHERE tenant_id = ? AND pos <= P` takes next-key locks on the PRIMARY range, and when P is
// the highest row the lock reaches the supremum, which would block every emitting writer's INSERT for the whole transaction (INFERRED; the sweep-in-progress
// test measures it). The pin also keeps MAX(pos) from seeing an open writer's row, as the read's pin does.
//
// LOCK ORDER. Shared on the switch row first, as the producers do (018). An emitting writer also holds S there (compatible), so a sweep never waits for a
// writer. change_feed_enable, _disable, _set_retention and _reset_epoch take X there, so they wait for a sweep in progress and a sweep waits for them. The sweep
// takes no counter lock and never writes change_feed_switch, so 018's S->X upgrade hazard does not arise.
//
// THE CUTOFF stays in the server's clock and zone: step 1 returns, from ONE NOW(6) instant, a session-zone string that later statements bind as `changed_at < ?`
// (changed_at is a TIMESTAMP, converted through the session zone, so no Go round trip and no dependence on parseTime or loc), and the same instant in UTC for
// reporting only.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

var _ ChangeFeedSweeper = (*MySQLStore)(nil)

// mysqlChangeFeedSweepHooks is set only by engine tests (PostgreSQL's changeFeedSweepHooks has beforeMark alone and lives in a file this change does not touch).
type mysqlChangeFeedSweepHooks struct {
	afterSwitch func(tx *sql.Tx) error // after the switch FOR SHARE, before MAX(pos) and the DELETE: the only lock then held is S on the switch row
	beforeMark  func(tx *sql.Tx) error // after the DELETE, before the mark's upsert; an error aborts the sweep
}

// SweepChangeFeed implements ChangeFeedSweeper, for this store's tenant only.
func (s *MySQLStore) SweepChangeFeed(ctx context.Context) (ChangeFeedSweep, error) {
	return s.sweepChangeFeed(ctx, mysqlChangeFeedSweepHooks{})
}

const mysqlSweepTimeLayout = "2006-01-02 15:04:05.000000"

func (s *MySQLStore) sweepChangeFeed(ctx context.Context, h mysqlChangeFeedSweepHooks) (ChangeFeedSweep, error) {
	if err := s.requireTenant("sweep change feed"); err != nil {
		return ChangeFeedSweep{}, err
	}
	var out ChangeFeedSweep
	// A deadlock victim (1213) or lock wait timeout (1205) runs the whole transaction again: the sweep deletes head rows that a writer reusing a run id may lock.
	// A retry re-runs the hooks.
	err := s.retryingLockConflict("sweep change feed", func() error {
		var err error
		out, err = s.sweepChangeFeedOnce(ctx, h)
		return err
	})
	return out, err
}

func (s *MySQLStore) sweepChangeFeedOnce(ctx context.Context, h mysqlChangeFeedSweepHooks) (ChangeFeedSweep, error) {
	var out ChangeFeedSweep
	tx, err := s.beginTxReadCommitted(ctx)
	if err != nil {
		return out, fmt.Errorf("sweep change feed: begin: %w", err)
	}
	defer tx.Rollback()

	// 1. The switch (shared lock), the retention and the cutoff, both strings from one NOW(6).
	var enabled int
	var days int
	var cutoff, cutoffUTC string
	err = tx.QueryRowContext(ctx,
		`SELECT enabled, retention_days,
		        DATE_FORMAT(NOW(6) - INTERVAL retention_days DAY, '%Y-%m-%d %H:%i:%s.%f'),
		        DATE_FORMAT(UTC_TIMESTAMP(6) - INTERVAL retention_days DAY, '%Y-%m-%d %H:%i:%s.%f')
		   FROM change_feed_switch WHERE id = 1 FOR SHARE`).Scan(&enabled, &days, &cutoff, &cutoffUTC)
	if errors.Is(err, sql.ErrNoRows) {
		return out, errors.New("sweep change feed: change_feed_switch has no row")
	}
	if err != nil {
		return out, fmt.Errorf("sweep change feed: read switch: %w", err)
	}
	out.Enabled = enabled == 1
	t, perr := time.ParseInLocation(mysqlSweepTimeLayout, cutoffUTC, time.UTC)
	if perr != nil {
		return out, fmt.Errorf("sweep change feed: parse cutoff %q: %w", cutoffUTC, perr)
	}
	out.Cutoff = t
	if !out.Enabled {
		if err := tx.Commit(); err != nil {
			return out, fmt.Errorf("sweep change feed: commit: %w", err)
		}
		return out, nil
	}
	if h.afterSwitch != nil {
		if herr := h.afterSwitch(tx); herr != nil {
			return out, herr
		}
	}

	// 2. P: the highest position among the tenant's rows older than the cutoff.
	var p sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT MAX(pos) FROM workflow_changes WHERE tenant_id = ? AND changed_at < ?`, s.tenantID, cutoff).Scan(&p); err != nil {
		return out, fmt.Errorf("sweep change feed: find P: %w", err)
	}
	if p.Valid {
		// 3. Delete the prefix: every row of the tenant at or below P, newer by time or not.
		res, derr := tx.ExecContext(ctx, `DELETE FROM workflow_changes WHERE tenant_id = ? AND pos <= ?`, s.tenantID, p.Int64)
		if derr != nil {
			return out, fmt.Errorf("sweep change feed: delete rows: %w", derr)
		}
		if out.RowsDeleted, derr = res.RowsAffected(); derr != nil {
			return out, fmt.Errorf("sweep change feed: rows affected: %w", derr)
		}

		// 4. The mark, in the same transaction, never lowered. updated_at is assigned BEFORE low_water_pos because MySQL evaluates the assignments left to
		// right and the condition must see the stored value.
		if h.beforeMark != nil {
			if herr := h.beforeMark(tx); herr != nil {
				return out, herr
			}
		}
		if _, merr := tx.ExecContext(ctx,
			`INSERT INTO workflow_change_marks (tenant_id, low_water_pos, updated_at) VALUES (?, ?, NOW(6))
			 ON DUPLICATE KEY UPDATE
			   updated_at = IF(VALUES(low_water_pos) > workflow_change_marks.low_water_pos, VALUES(updated_at), workflow_change_marks.updated_at),
			   low_water_pos = GREATEST(workflow_change_marks.low_water_pos, VALUES(low_water_pos))`,
			s.tenantID, p.Int64); merr != nil {
			return out, fmt.Errorf("sweep change feed: write mark: %w", merr)
		}
		out.P = ChangeFeedPosition{XID: uint64(p.Int64)}
		out.Swept = true
	}

	// 5. The stored mark, read back whether or not a P was found.
	var lw int64
	switch err := tx.QueryRowContext(ctx, `SELECT low_water_pos FROM workflow_change_marks WHERE tenant_id = ?`, s.tenantID).Scan(&lw); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return out, fmt.Errorf("sweep change feed: read mark: %w", err)
	default:
		out.LowWater = ChangeFeedPosition{XID: uint64(lw)}
	}

	// 6. Heads whose run no longer exists. A head is a tombstone when its run is gone (on MySQL the run lives in workflow_instances; there is no
	// workflow_payloads). Deleting a LIVE run's head would restart its change_seq. 018's capture procedure sets the head's changed_at = NOW(6) on the run's
	// delete, so `changed_at < cutoff` keeps a just-deleted run's head for a full retention period. A run id reused by a new, uncommitted INSERT is not seen by
	// the NOT EXISTS, but under READ COMMITTED the DELETE waits on the writer's lock on the head row and re-checks changed_at on the committed version, which is
	// then recent, so the head is kept (INFERRED; UNMEASURED).
	hres, err := tx.ExecContext(ctx,
		`DELETE FROM workflow_change_heads
		  WHERE tenant_id = ? AND changed_at < ?
		    AND NOT EXISTS (SELECT 1 FROM workflow_instances i WHERE i.tenant_id = workflow_change_heads.tenant_id AND i.id = workflow_change_heads.run_id)`,
		s.tenantID, cutoff)
	if err != nil {
		return out, fmt.Errorf("sweep change feed: delete heads: %w", err)
	}
	if out.HeadsDeleted, err = hres.RowsAffected(); err != nil {
		return out, fmt.Errorf("sweep change feed: heads affected: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("sweep change feed: commit: %w", err)
	}
	return out, nil
}
