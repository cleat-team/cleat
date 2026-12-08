package engine

// cleat#4553 (SQL Server, read): MSSQLStore.ReadChanges. docs/design/change-feed.md sections 4 and 7 are the specification.
//
// THE POSITION IS THE ROWVERSION. A SQL Server feed row's position is workflow_changes.pos, a rowversion, read as CONVERT(bigint, pos) and carried in
// ChangeFeedPosition.XID with Seq always 0. The bigint preserves the rowversion's order because the value is stored most significant byte first (INFERRED, from
// the type's semantics and migration 026's note; not measured by this change).
//
// THE BOUND, AND THE ORDER OF THE TWO STATEMENTS. A writer's row takes its rowversion when the row is written, and the row is visible to a reader only
// once that writer commits, so a position the engine could still hand to an open transaction must never be passed. The bound is MIN_ACTIVE_ROWVERSION(): the
// lowest rowversion an active transaction could still produce. It is read ALONE, in its own statement, BEFORE the page statement, and the page is then read
// with `pos > @cursor AND pos < @bound` using that value as a parameter. Reading the page first and the bound afterwards, or both in one statement, lets a
// transaction commit between "the page" and "the bound" and be skipped for ever (design section 4; INFERRED from SQL Server documentation, and MEASURED
// by the tests of this change at the store: TestTheSQLServerFeedReadsItsBoundBeforeItsPage). The width of that race window is UNMEASURED.
//
// THE READ IS PINNED TO READ COMMITTED. The transaction is never SNAPSHOT: a SNAPSHOT transaction would read both statements from the version store as of its first
// statement, and the bound would be stale against the page. Under READ_COMMITTED_SNAPSHOT (production) a READ COMMITTED read takes no shared locks and reads the last
// committed version; with it OFF (the test containers' default) it takes shared locks and can wait on an open writer's exclusive lock.
//
// THE PAGE STATEMENT CARRIES A FORCESEEK HINT, unconditionally, on ix_workflow_changes_poll (tenant_id, def_name, pos). The access path decides what a read
// locks when RCSI is off: a clustered scan of the tenant would wait on an open writer of ANY definition of the tenant, a seek on this index waits on far less.
// With the hint that footprint is a property of the statement rather than of table statistics. READPAST is never added: it would skip a row BELOW the bound
// that a deleting transaction has locked, and if that delete rolled back, `next` would already be past the row.
//
// NOTHING IS SEALED ON SQL SERVER (mssql_store.go: WithEncryption panics when enabled), so the state goes through decodeQueryState and there is no digest.
//
// THE EPOCH is effectiveEpoch(change_feed_meta.epoch, recovery_fork_guid). If the application login may not read sys.database_recovery_status, or the row is not
// visible to it, or recovery_fork_guid is NULL, the epoch is the feed's own UUID alone, a restore is not detected, and the restore runbook must run reset-epoch.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
)

var _ ChangeFeedReader = (*MSSQLStore)(nil)

// mssqlFeedProbeRefused are the SQL Server error numbers that mean "this login may not run the epoch probe": 229 (the SELECT permission was denied), 262 (a
// database-scope permission was denied), 297 and 300 (a server-scope VIEW SERVER STATE / VIEW DEFINITION style denial). A refusal falls back to the feed's own UUID. Any other
// error is returned from the read: the loud direction. The set is READ from the SQL Server documentation unless the PR for this change quotes a measured number.
var mssqlFeedProbeRefused = []int32{229, 262, 297, 300}

// mssqlFeedDefaultProbe reads the database's recovery fork GUID, which changes when a restore starts a new fork.
const mssqlFeedDefaultProbe = `SELECT CONVERT(nvarchar(36), recovery_fork_guid) FROM sys.database_recovery_status WHERE database_id = DB_ID()`

// probeMSSQLChangeFeedIdentity returns the recovery fork GUID, or "" and a branch string saying why there is none. err is set only for an error that is not a
// refusal. The scan destination is a sql.NullString: a NULL recovery_fork_guid (a database never backed up) is a branch, not an error.
func probeMSSQLChangeFeedIdentity(ctx context.Context, db *sql.DB, stmt string) (identity, branch string, err error) {
	var v sql.NullString
	err = db.QueryRowContext(ctx, stmt).Scan(&v)
	switch {
	case err == nil && v.Valid && v.String != "":
		return v.String, "allowed", nil
	case err == nil:
		return "", "unavailable (recovery_fork_guid is NULL)", nil
	case errors.Is(err, sql.ErrNoRows):
		return "", "unavailable (no row visible to this login)", nil
	case hasNumber(err, mssqlFeedProbeRefused...):
		n, _ := mssqlErrNumber(err)
		return "", fmt.Sprintf("refused (SQL Server error %d)", n), nil
	}
	return "", "", err
}

// mssqlReadChangesSQL reads the switch, @@DBTS, the tenant's low-water mark and one page of rows in ONE statement. Arguments: @p1 tenant, @p2 def_name,
// @p3 the cursor (bigint), @p4 the bound (bigint, read by the statement before), @p5 the limit. The comparisons are on binary(8), not on CONVERT(bigint, pos), so the
// index stays seekable.
const mssqlReadChangesSQL = `
WITH b AS (SELECT m.enabled, LOWER(CONVERT(nvarchar(36), m.epoch)) AS feed_epoch,
                  CONVERT(bigint, @@DBTS) AS hi, k.low_water_pos AS lw
             FROM dbo.change_feed_meta m
             LEFT JOIN dbo.workflow_change_marks k ON k.tenant_id = @p1
            WHERE m.id = 1),
     p AS (SELECT TOP (@p5) c.run_id, c.change_seq, c.state_version, c.status, c.kind,
                  c.run_created_at, c.changed_at, c.state, CONVERT(bigint, c.pos) AS pos
             FROM dbo.workflow_changes c WITH (FORCESEEK (ix_workflow_changes_poll (tenant_id, def_name, pos)))
            WHERE c.tenant_id = @p1 AND c.def_name = @p2
              AND c.pos > CONVERT(binary(8), @p3) AND c.pos < CONVERT(binary(8), @p4)
              AND EXISTS (SELECT 1 FROM b WHERE b.enabled = 1)
            ORDER BY c.pos)
SELECT b.enabled, b.feed_epoch, b.hi, b.lw,
       p.run_id, p.change_seq, p.state_version, p.status, p.kind,
       p.run_created_at, p.changed_at, p.state, p.pos
  FROM b LEFT JOIN p ON 1 = 1
 ORDER BY p.pos`

// ReadChanges implements ChangeFeedReader. The read opens a transaction, so a deadlock victim is replayed the way CompactHistory's is: the transaction is
// rolled back by the server and the whole read is idempotent.
func (s *MSSQLStore) ReadChanges(ctx context.Context, req ChangeFeedRead) (ChangeFeedPage, error) {
	var page ChangeFeedPage
	err := withRollbackGuaranteedRetry(ctx, "read change feed", mssqlTxRetries, mssqlTxRetryDelay, func() error {
		var err error
		page, err = s.readChangesOnce(ctx, req)
		return err
	})
	if err != nil {
		return ChangeFeedPage{}, err
	}
	return page, nil
}

func (s *MSSQLStore) readChangesOnce(ctx context.Context, req ChangeFeedRead) (ChangeFeedPage, error) {
	var zero ChangeFeedPage

	if !req.Latest && req.After == nil {
		return zero, errors.New("read change feed: no cursor and not latest")
	}
	if s.tenantID == "" {
		return zero, errors.New("read change feed: no tenant")
	}

	// The cursor parameter. req.After is read only on the non-Latest path (after=latest passes nil). A cursor above MaxInt64 is clamped here and refused later by the
	// XID > hi check, which comes AFTER the enabled check, so a disabled feed answers ErrChangeFeedDisabled for every cursor.
	var afterPos ChangeFeedPosition
	afterParam := int64(0)
	limit := req.Limit
	if req.Latest {
		limit = 0
	} else {
		afterPos = req.After.Pos
		if afterPos.XID > math.MaxInt64 {
			afterParam = math.MaxInt64
		} else {
			afterParam = int64(afterPos.XID)
		}
	}

	stmt := mssqlFeedDefaultProbe
	if req.mssqlIdentitySQL != "" {
		stmt = req.mssqlIdentitySQL
	}
	identity, branch, err := probeMSSQLChangeFeedIdentity(ctx, s.db, stmt)
	if err != nil {
		return zero, fmt.Errorf("read change feed: epoch probe: %w", err)
	}
	if prev, loaded := changeFeedProbeLogged.Swap(s.db, branch); !loaded || prev != branch {
		if branch == "allowed" {
			s.log().InfoContext(ctx, "change feed epoch probe: allowed")
		} else {
			s.log().InfoContext(ctx, fmt.Sprintf("change feed epoch probe: %s: the epoch is the feed's own UUID, and a restore is not detected", branch))
		}
	}

	// Pinned READ COMMITTED, so the transaction can never be SNAPSHOT. ReadOnly is not set (go-mssqldb does not support read-only transactions).
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return zero, fmt.Errorf("read change feed: begin: %w", err)
	}
	defer tx.Rollback()
	if err := s.setSessionContext(tx); err != nil {
		return zero, fmt.Errorf("read change feed: %w", err)
	}

	// Statement 1: the bound, ALONE.
	var bound int64
	if err := tx.QueryRowContext(ctx, `SELECT CONVERT(bigint, MIN_ACTIVE_ROWVERSION())`).Scan(&bound); err != nil {
		return zero, fmt.Errorf("read change feed: bound: %w", err)
	}
	if bound <= 0 {
		return zero, fmt.Errorf("read change feed: MIN_ACTIVE_ROWVERSION() returned %d", bound)
	}
	if req.mssqlAfterBound != nil {
		req.mssqlAfterBound(uint64(bound))
	}

	// Statement 2: the page, with the bound as a parameter.
	rows, err := tx.QueryContext(ctx, mssqlReadChangesSQL, s.tenantID, req.DefName, afterParam, bound, limit)
	if err != nil {
		return zero, fmt.Errorf("read change feed: %w", err)
	}
	var src feedRowSource = rows
	if req.wrapRows != nil {
		src = req.wrapRows(rows)
	}

	var (
		out          []ChangeFeedRow
		epoch        string
		hi           uint64
		used, opened int
		first        = true
		cutByBudget  bool
	)
	for src.Next() {
		var (
			enabled                 bool
			metaEpoch               string
			hiN, lw                 sql.NullInt64
			runID, status, kind, st sql.NullString
			changeSeq, stateVersion sql.NullInt64
			pos                     sql.NullInt64
			createdAt, changedAt    sql.NullTime
		)
		if err := src.Scan(&enabled, &metaEpoch, &hiN, &lw, &runID, &changeSeq, &stateVersion, &status, &kind, &createdAt, &changedAt, &st, &pos); err != nil {
			src.Close()
			return zero, fmt.Errorf("read change feed: scan: %w", err)
		}
		if first {
			first = false
			if !enabled {
				src.Close()
				return zero, ErrChangeFeedDisabled
			}
			hi = uint64(hiN.Int64)
			epoch = effectiveEpoch(metaEpoch, identity)
			if !req.Latest {
				if req.After.Epoch != epoch || req.After.Pos.Seq != 0 || req.After.Pos.XID > hi {
					src.Close()
					if req.afterPage != nil {
						req.afterPage(uint64(bound), hi, 0)
					}
					return zero, ErrChangeFeedCursorExpired
				}
				// Strictly below the tenant's low-water mark: the sweeper deleted rows at or below it. A cursor AT the mark has consumed it.
				if lw.Valid && req.After.Pos.XID < uint64(lw.Int64) {
					src.Close()
					if req.afterPage != nil {
						req.afterPage(uint64(bound), hi, 0)
					}
					return zero, ErrChangeFeedCursorExpired
				}
			}
		}
		if !runID.Valid {
			continue // the meta-only row: nothing in the window
		}
		row := ChangeFeedRow{
			RunID:     runID.String,
			ChangeSeq: changeSeq.Int64,
			Kind:      kind.String,
			ChangedAt: changedAt.Time,
			Pos:       ChangeFeedPosition{XID: uint64(pos.Int64), Seq: 0},
		}
		if stateVersion.Valid {
			v := stateVersion.Int64
			row.StateVersion = &v
		}
		if status.Valid {
			v := status.String
			row.Status = &v
		}
		if createdAt.Valid {
			v := createdAt.Time
			row.CreatedAt = &v
		}
		if row.Kind != "deleted" { // a tombstone carries no state and is never opened (it would read as {})
			m, derr := decodeQueryState(st)
			if derr != nil {
				row.Unreadable = true
			} else {
				row.State = m
			}
		}
		opened++
		size := queryStateBytes(row.State)
		if req.MaxStateBytes > 0 && len(out) > 0 && used+size > req.MaxStateBytes {
			cutByBudget = true
			break
		}
		out = append(out, row)
		used += size
	}
	src.Close()
	if err := src.Err(); err != nil {
		return zero, fmt.Errorf("read change feed: rows: %w", err)
	}
	if first {
		return zero, errors.New("read change feed: change_feed_meta has no row")
	}

	if req.afterPage != nil {
		req.afterPage(uint64(bound), hi, opened)
	}

	// next: the bound minus one (every position below the bound is committed), unless a full or budget-cut page ends earlier, at its last row. Never below the cursor.
	next := ChangeFeedPosition{XID: uint64(bound - 1), Seq: 0}
	if !req.Latest && (cutByBudget || (len(out) > 0 && len(out) == req.Limit)) {
		next = out[len(out)-1].Pos
	}
	if !req.Latest && afterPos.XID > next.XID {
		next = afterPos
	}
	if err := tx.Commit(); err != nil {
		return zero, fmt.Errorf("read change feed: commit: %w", err)
	}
	return ChangeFeedPage{Rows: out, Next: ChangeFeedCursor{Epoch: epoch, Pos: next}}, nil
}
