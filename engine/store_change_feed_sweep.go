package engine

// cleat#4553, slice 3a: the change feed's sweeper (PostgreSQL; MySQL's is in mysql_change_feed_sweep.go). docs/design/change-feed.md section 6 is the
// specification and docs/operations/change-feed.md says what an operator sees.
//
// THE RULE: the mark is a POSITION, never "the minimum retained position". On PostgreSQL time order and xid order can
// disagree (a row with a later time and a lower xid, a row with an earlier time and a higher xid), so the sweep finds P,
// the highest position among the tenant's rows that are both older than the cutoff and below the visibility bound,
// deletes EVERY row of the tenant at or below P (newer by time or not), and sets the mark to P, in one transaction. A
// cursor strictly below the mark is then refused by ReadChanges, so no cursor sits between a deleted row and a kept one.
//
// COST OF THE TRANSACTION (measured at 1,000,000 rows for one tenant: 154 ms for steps 2, 3 and 6 together, and
// docs/benchmarks/change-feed-sweeper-scan.md carries the method and the plans. The visibility effect below is INFERRED
// from PostgreSQL's lock and visibility semantics and is UNMEASURED). From its first write to its commit the sweep holds a transaction id. While it is open the
// cluster-wide visibility bound cannot pass that id, so every consumer on the server gets an empty page with an
// unchanged `next` (the effect docs/reference/change-feed.md already describes for a long transaction). And
// admin.change_feed_disable / _enable TRUNCATE the feed's tables, which waits for a sweep in progress, so every write
// that emits a feed row waits behind that TRUNCATE.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// changeFeedSweepHooks is set only by engine tests (the pattern of ChangeFeedRead.afterPage).
type changeFeedSweepHooks struct {
	beforeMark func(tx *sql.Tx) error // after the DELETE, before the mark's upsert; an error aborts the sweep
}

// SweepChangeFeed implements ChangeFeedSweeper, for this store's tenant only.
func (s *PostgresStore) SweepChangeFeed(ctx context.Context) (ChangeFeedSweep, error) {
	return s.sweepChangeFeed(ctx, changeFeedSweepHooks{})
}

func (s *PostgresStore) sweepChangeFeed(ctx context.Context, h changeFeedSweepHooks) (ChangeFeedSweep, error) {
	var out ChangeFeedSweep
	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return out, fmt.Errorf("sweep change feed: begin: %w", err)
	}
	defer tx.Rollback()

	// 1. The switch, the cutoff and the bound (the read's own expression, readChangesSQL CTE b).
	var boundS string
	err = tx.QueryRowContext(ctx,
		`SELECT enabled, now() - retention, pg_snapshot_xmin(pg_current_snapshot())::text FROM change_feed_meta`).
		Scan(&out.Enabled, &out.Cutoff, &boundS)
	if errors.Is(err, sql.ErrNoRows) {
		return out, errors.New("sweep change feed: change_feed_meta has no row")
	}
	if err != nil {
		return out, fmt.Errorf("sweep change feed: read switch: %w", err)
	}
	if !out.Enabled {
		if err := tx.Commit(); err != nil {
			return out, fmt.Errorf("sweep change feed: commit: %w", err)
		}
		return out, nil
	}
	if out.Bound, err = strconv.ParseUint(boundS, 10, 64); err != nil {
		return out, fmt.Errorf("sweep change feed: bound %q: %w", boundS, err)
	}

	// 2. P: the highest eligible position, compared as a tuple.
	// MEASURED by TestASweepPicksTheNumericallyHighestEligiblePositionNotInDecimalStringOrder:
	// the bare ORDER BY xid sorts the xid::text output label ('9' > '100').
	// Keep the numeric round-trip expression to retain the sort plan measured at the bar case
	// (MEASURED 2026-12-05; docs/benchmarks/change-feed-sweeper-scan.md, section 0b).
	var pXID sql.NullString
	var pSeq sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT xid::text, seq FROM workflow_changes
		  WHERE tenant_id = $1 AND changed_at < $2 AND xid < $3::text::xid8
		  ORDER BY (xid::text)::xid8 DESC, seq DESC LIMIT 1`, s.tenantID, out.Cutoff, boundS).Scan(&pXID, &pSeq)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, fmt.Errorf("sweep change feed: find P: %w", err)
	}
	if err == nil {
		x, perr := strconv.ParseUint(pXID.String, 10, 64)
		if perr != nil {
			return out, fmt.Errorf("sweep change feed: P xid %q: %w", pXID.String, perr)
		}
		out.P = ChangeFeedPosition{XID: x, Seq: pSeq.Int64}

		// 3. Delete the prefix: every row of the tenant at or below P, newer by time or not.
		res, derr := tx.ExecContext(ctx,
			`DELETE FROM workflow_changes WHERE tenant_id = $1 AND (xid, seq) <= ($2::text::xid8, $3::bigint)`,
			s.tenantID, pXID.String, pSeq.Int64)
		if derr != nil {
			return out, fmt.Errorf("sweep change feed: delete rows: %w", derr)
		}
		if out.RowsDeleted, derr = res.RowsAffected(); derr != nil {
			return out, fmt.Errorf("sweep change feed: rows affected: %w", derr)
		}

		// 4. The mark, in the same transaction, never lowered: a sweep that began earlier has an earlier cutoff and a
		// smaller P, and if it commits after a faster one an unconditional upsert would put the mark below rows that
		// are already deleted.
		if h.beforeMark != nil {
			if herr := h.beforeMark(tx); herr != nil {
				return out, herr
			}
		}
		if _, merr := tx.ExecContext(ctx,
			`INSERT INTO workflow_change_marks AS k (tenant_id, low_water_xid, low_water_seq, updated_at)
			 VALUES ($1, $2::text::xid8, $3, now())
			 ON CONFLICT (tenant_id) DO UPDATE
			    SET low_water_xid = EXCLUDED.low_water_xid, low_water_seq = EXCLUDED.low_water_seq, updated_at = EXCLUDED.updated_at
			  WHERE (EXCLUDED.low_water_xid, EXCLUDED.low_water_seq) > (k.low_water_xid, k.low_water_seq)`,
			s.tenantID, pXID.String, pSeq.Int64); merr != nil {
			return out, fmt.Errorf("sweep change feed: write mark: %w", merr)
		}
		out.Swept = true
	}

	// 5. Read the stored mark back, whether or not a P was found, so LowWater is always the tenant's actual mark.
	var lwX sql.NullString
	var lwS sql.NullInt64
	err = tx.QueryRowContext(ctx,
		`SELECT low_water_xid::text, low_water_seq FROM workflow_change_marks WHERE tenant_id = $1`, s.tenantID).Scan(&lwX, &lwS)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return out, fmt.Errorf("sweep change feed: read mark: %w", err)
	}
	if err == nil {
		x, perr := strconv.ParseUint(lwX.String, 10, 64)
		if perr != nil {
			return out, fmt.Errorf("sweep change feed: mark xid %q: %w", lwX.String, perr)
		}
		out.LowWater = ChangeFeedPosition{XID: x, Seq: lwS.Int64}
	}

	// 6. Tombstone heads. workflow_change_heads has no `deleted` column: a head is a tombstone when its run no longer
	// exists. Deleting a LIVE run's head would restart its change_seq. The delete that removed the payload fired the
	// trigger, which set changed_at = now(), so `changed_at < cutoff` keeps that head until the cutoff passes it; the
	// trigger's INSERT ... ON CONFLICT DO NOTHING / SELECT ... FOR UPDATE pair therefore cannot find its head deleted.
	hres, err := tx.ExecContext(ctx,
		`DELETE FROM workflow_change_heads h
		  WHERE h.tenant_id = $1 AND h.changed_at < $2
		    AND NOT EXISTS (SELECT 1 FROM workflow_payloads p WHERE p.tenant_id = h.tenant_id AND p.id = h.run_id)`,
		s.tenantID, out.Cutoff)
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
