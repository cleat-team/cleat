package engine

// cleat#4553 (SQL Server, sweeper). docs/design/change-feed.md section 6 is the specification; PostgreSQL's template is store_change_feed_sweep.go and MySQL's is
// mysql_change_feed_sweep.go. Every claim below carries READ (read in code or a document, not run), INFERRED, MEASURED (by a named test of this change) or UNMEASURED.
//
// THE RULE: the mark is a POSITION. The sweep finds P, the highest position among the tenant's rows older than the cutoff AND below the bound, deletes EVERY row of
// the tenant at or below P (newer by time or not), and sets the mark to P, in ONE transaction. A cursor below the mark is then refused by ReadChanges, so no cursor
// sits between a deleted row and a kept one.
//
// THE BOUND. A position is a rowversion (CONVERT(bigint, pos)) taken when a row is written, and the row is visible only once its writer commits, so an open
// transaction can still commit a row BELOW a committed one. P is therefore taken only from rows with pos < MIN_ACTIVE_ROWVERSION(), read ALONE in its own statement
// BEFORE P's (the read's rule, mssql_change_feed_read.go): a sweep never passes a row of an open transaction. MEASURED by TestASQLServerSweepNeverPassesARowOfAnOpenTransaction
// and TestTheSQLServerSweepReadsItsBoundBeforeItsP.
//
// READ COMMITTED, never SNAPSHOT: a SNAPSHOT transaction would read the bound from the version store as of its first statement, which is stale against P.
//
// THE CUTOFF is built from SYSUTCDATETIME() and the retention in ONE statement, scanned as a time.Time and bound back as a time.Time, which go-mssqldb sends as
// datetimeoffset(7) (READ, v1.12.0 mssql.go:1211-1215); changed_at is datetimeoffset(7), so the comparison is on the instant and the server's own offset never enters.
//
// LOCK ORDER. The switch row is read first with HOLDLOCK, as the producers do (031): an emitter holds S on it to commit (compatible), and enable, disable,
// set_retention and reset_epoch take X there, so they wait for a sweep in progress and, while one waits, every emitter of every tenant queues behind it until the
// sweep commits (INFERRED from 031; UNMEASURED).
//
// THE LOCK FOOTPRINT (D7; INFERRED unless a test is named). No index serves (tenant_id, pos) or changed_at (026: pk is (tenant_id, run_id, change_seq), the other is
// (tenant_id, def_name, pos)), so P's MAX and the `pos <= P` DELETE read the tenant's whole clustered range, including an open emitter's uncommitted row. With
// READ_COMMITTED_SNAPSHOT off that read would WAIT on the emitter's X lock. The three statements that touch feed rows therefore carry READPAST. Skipping a locked row is
// safe because: an open emitter's row has pos >= the bound and is already excluded; a row another transaction is deleting is being removed anyway (and if it rolls
// back it is covered by the next sweep's P); a head under an emitter's UPDLOCK is being rewritten with changed_at = now (031 step 5b), so it is not past the cutoff after
// that commit. A reader's S lock is compatible with the DELETE's U lock, but converting U to X waits for it (INFERRED).
//
// READPAST MUST NEVER BE ADDED TO THE workflow_instances PROBE of the heads DELETE. A live run's row that is locked would read as ABSENT, NOT EXISTS would turn true and
// the sweep would delete a LIVE run's head (INFERRED; NOT reproduced by T14's READPAST mutant, which stopped the wait but deleted 0 heads), restarting its change_seq and losing feed rows silently (cleat#4742 forbids it). That probe is a locking read with RCSI off:
// the heads DELETE can WAIT on an emitter that holds a run's instance row and can DEADLOCK with it (the emitter locks instance then head, 031:44; the sweep locks head
// then instance). The wait with RCSI off is MEASURED by TestASQLServerSweepWaitsOnALiveRunRowAndNeverSweepsItsHead, and the heads DELETE's own READPAST by TestASQLServerSweepSkipsALockedDeadHeadAndDeletesTheRest; the deadlock half is INFERRED. The remedy is that the sweep runs at DEADLOCK_PRIORITY LOW on a pinned connection, so the
// sweep, which retries, is the victim. Heads are swept BEFORE rows.
//
// EVERY DELETE IS BOUNDED (cleat#2060). SQL Server escalates row locks to a table lock once ONE STATEMENT holds roughly 5,000 locks on an object, and a table lock on
// workflow_changes would block every tenant's emitting write (READ, engine/mssql_retention_2060_lock_escalation_test.go:3-6). So both DELETEs are loops of
// DELETE TOP (mssqlChangeFeedSweepChunk), all inside the one transaction, so the rows and the mark still commit together. #2060 committed each chunk in its own
// transaction; this one cannot, so the sweep's X locks on every row it deleted accumulate to commit. WHAT IS CLAIMED: only what TestASQLServerSweepOfMoreRowsThanTheEscalationThresholdTakesNoTableLock
// measured at its size (6,000 rows). Escalation above that size, by lock memory, or by a scan past the transaction's own deleted rows, is INFERRED and UNMEASURED.
// "Writers do not wait on a sweep's table lock" is therefore a claim about the two chunked DELETEs at 6,000 rows, not about the sweep as a whole: the P read's own
// lock footprint is UNMEASURED. The loop cannot spin: each iteration deletes at least one row or ends. A mutant that ignores RowsAffected is bounded by the test timeout.
//
// WHAT THE RETRY COVERS. The sweep's transaction runs under withRollbackGuaranteedRetry (a 1205 is retried mssqlTxRetries times). A 2627 from two concurrent sweeps of one
// tenant is NOT added to that wrapper and is UNMEASURED.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

var _ ChangeFeedSweeper = (*MSSQLStore)(nil)

// mssqlChangeFeedSweepChunk bounds every DELETE of the sweep (cleat#2060: escalation is counted per statement). It reuses the event-retention sweep's chunk because both
// answer the same question, the ~5,000-lock escalation threshold; if that constant is ever changed for another reason, give this one its own value.
const mssqlChangeFeedSweepChunk = mssqlEventRowChunk

// mssqlChangeFeedSweepHooks is set only by engine tests.
type mssqlChangeFeedSweepHooks struct {
	afterSwitch func(tx *sql.Tx) error               // after the switch read (S held), before the bound
	afterBound  func(tx *sql.Tx, bound uint64) error // after the bound statement, before P: a test commits a writer here
	beforeMark  func(tx *sql.Tx) error               // after the last rows DELETE chunk, before the mark upsert; an error aborts the sweep
	chunk       int                                  // 0 means mssqlChangeFeedSweepChunk; only tests set it
}

// SweepChangeFeed implements ChangeFeedSweeper, for this store's tenant only.
func (s *MSSQLStore) SweepChangeFeed(ctx context.Context) (ChangeFeedSweep, error) {
	return s.sweepChangeFeed(ctx, mssqlChangeFeedSweepHooks{})
}

func (s *MSSQLStore) sweepChangeFeed(ctx context.Context, h mssqlChangeFeedSweepHooks) (ChangeFeedSweep, error) {
	if s.tenantID == "" {
		return ChangeFeedSweep{}, errors.New("sweep change feed: no tenant")
	}
	var out ChangeFeedSweep
	err := withRollbackGuaranteedRetry(ctx, "sweep change feed", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		out, err = s.sweepChangeFeedOnce(ctx, h)
		return err
	})
	return out, err
}

// deleteChunked runs `stmt` (a DELETE TOP (@p3) with @p1 the tenant and @p2 the second argument) until a statement affects no row, and returns the sum.
func (s *MSSQLStore) deleteChunked(ctx context.Context, tx *sql.Tx, stmt string, arg2 any, chunk int) (int64, error) {
	var total int64
	for {
		res, err := tx.ExecContext(ctx, stmt, s.tenantID, arg2, chunk)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, nil
		}
		total += n
	}
}

func (s *MSSQLStore) sweepChangeFeedOnce(ctx context.Context, h mssqlChangeFeedSweepHooks) (out ChangeFeedSweep, _ error) {
	chunk := h.chunk
	if chunk <= 0 {
		chunk = mssqlChangeFeedSweepChunk
	}

	// A pinned connection: SET DEADLOCK_PRIORITY is session state that would otherwise go back to the pool with the connection.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return out, fmt.Errorf("sweep change feed: connection: %w", err)
	}
	defer conn.Close()
	// Deferred BEFORE BeginTx, so (last in, first out) it runs after the rollback below and before conn.Close. A fresh context: the sweep's own may be the one that was
	// cancelled. If the reset fails the connection is discarded rather than pooled at LOW.
	defer func() {
		rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, rerr := conn.ExecContext(rctx, "SET DEADLOCK_PRIORITY NORMAL"); rerr != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()

	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return out, fmt.Errorf("sweep change feed: begin: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "SET DEADLOCK_PRIORITY LOW"); err != nil {
		return out, fmt.Errorf("sweep change feed: set deadlock priority: %w", err)
	}
	if err := s.setSessionContext(tx); err != nil {
		return out, fmt.Errorf("sweep change feed: %w", err)
	}

	// 1. The switch (S held to commit), the retention and the cutoff, from one instant.
	var enabled bool
	var cutoff time.Time
	err = tx.QueryRowContext(ctx,
		`SELECT m.enabled,
		        TODATETIMEOFFSET(DATEADD(DAY, -m.retention_days, SYSUTCDATETIME()), '+00:00')
		   FROM dbo.change_feed_meta m WITH (HOLDLOCK) WHERE m.id = 1`).Scan(&enabled, &cutoff)
	if errors.Is(err, sql.ErrNoRows) {
		return out, errors.New("sweep change feed: change_feed_meta has no row")
	}
	if err != nil {
		return out, fmt.Errorf("sweep change feed: read switch: %w", err)
	}
	out.Enabled = enabled
	out.Cutoff = cutoff.UTC()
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

	// 2. The bound, ALONE, before P.
	var bound int64
	if err := tx.QueryRowContext(ctx, `SELECT CONVERT(bigint, MIN_ACTIVE_ROWVERSION())`).Scan(&bound); err != nil {
		return out, fmt.Errorf("sweep change feed: bound: %w", err)
	}
	if bound <= 0 {
		return out, fmt.Errorf("sweep change feed: MIN_ACTIVE_ROWVERSION() returned %d", bound)
	}
	out.Bound = uint64(bound)
	if h.afterBound != nil {
		if herr := h.afterBound(tx, out.Bound); herr != nil {
			return out, herr
		}
	}

	// 3. Heads whose run no longer exists, BEFORE the rows, in chunks. SQL Server has no workflow_payloads, so "the run is gone" is "no workflow_instances row".
	// NO READPAST ON workflow_instances, EVER: see the header. 031 step 5b sets an emitting head's changed_at = now, so a just-deleted run's head survives one period.
	hd, err := s.deleteChunked(ctx, tx,
		`DELETE TOP (@p3) FROM dbo.workflow_change_heads WITH (READPAST)
		  WHERE tenant_id = @p1 AND changed_at < @p2
		    AND NOT EXISTS (SELECT 1 FROM dbo.workflow_instances i
		                     WHERE i.tenant_id = workflow_change_heads.tenant_id AND i.id = workflow_change_heads.run_id)`,
		cutoff, chunk)
	if err != nil {
		return out, fmt.Errorf("sweep change feed: delete heads: %w", err)
	}
	out.HeadsDeleted = hd

	// 4. P: the highest position among the tenant's rows older than the cutoff and below the bound.
	var p sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`SELECT CONVERT(bigint, MAX(pos)) FROM dbo.workflow_changes WITH (READPAST)
		  WHERE tenant_id = @p1 AND changed_at < @p2 AND pos < CONVERT(binary(8), @p3)`,
		s.tenantID, cutoff, bound).Scan(&p); err != nil {
		return out, fmt.Errorf("sweep change feed: find P: %w", err)
	}
	if p.Valid {
		// 5. The prefix, in chunks, then the mark in the same transaction.
		rd, err := s.deleteChunked(ctx, tx,
			`DELETE TOP (@p3) FROM dbo.workflow_changes WITH (READPAST)
			  WHERE tenant_id = @p1 AND pos <= CONVERT(binary(8), @p2)`,
			p.Int64, chunk)
		if err != nil {
			return out, fmt.Errorf("sweep change feed: delete rows: %w", err)
		}
		out.RowsDeleted = rd
		if h.beforeMark != nil {
			if herr := h.beforeMark(tx); herr != nil {
				return out, herr
			}
		}
		// The mark, never lowered. T-SQL evaluates every SET expression against the pre-update row, so updated_at's condition sees the stored value.
		if _, err := tx.ExecContext(ctx,
			`UPDATE dbo.workflow_change_marks WITH (UPDLOCK, HOLDLOCK)
			    SET updated_at    = CASE WHEN @p2 > low_water_pos THEN SYSDATETIMEOFFSET() ELSE updated_at END,
			        low_water_pos = CASE WHEN @p2 > low_water_pos THEN @p2 ELSE low_water_pos END
			  WHERE tenant_id = @p1;
			 IF @@ROWCOUNT = 0
			   INSERT INTO dbo.workflow_change_marks (tenant_id, low_water_pos, updated_at) VALUES (@p1, @p2, SYSDATETIMEOFFSET());`,
			s.tenantID, p.Int64); err != nil {
			return out, fmt.Errorf("sweep change feed: write mark: %w", err)
		}
		out.P = ChangeFeedPosition{XID: uint64(p.Int64)}
		out.Swept = true
	}

	// 6. The stored mark, read back whether or not a P was found.
	var lw int64
	switch err := tx.QueryRowContext(ctx, `SELECT low_water_pos FROM dbo.workflow_change_marks WHERE tenant_id = @p1`, s.tenantID).Scan(&lw); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return out, fmt.Errorf("sweep change feed: read mark: %w", err)
	default:
		out.LowWater = ChangeFeedPosition{XID: uint64(lw)}
	}

	if err := tx.Commit(); err != nil {
		return out, fmt.Errorf("sweep change feed: commit: %w", err)
	}
	return out, nil
}
