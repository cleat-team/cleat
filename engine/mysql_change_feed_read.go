package engine

// cleat#4553 (MySQL, read): MySQLStore.ReadChanges. docs/design/change-feed.md sections 4 and 7 are the specification.
//
// THE POSITION IS THE COUNTER. A MySQL feed row's position is change_feed_counter.pos, stored as workflow_changes.pos; it is carried in
// ChangeFeedPosition.XID with Seq always 0. A writer takes its position with `UPDATE change_feed_counter SET pos = pos + 1` and holds that row's lock until it
// commits, so when a consistent read sees the counter at c, every position at or below c belongs to a committed transaction. There is therefore NO visibility
// bound: `next` is the counter the statement read. (INFERRED from InnoDB row locking; the tests of this change measure the behaviour.)
//
// THE READ IS PINNED TO READ COMMITTED. Under READ UNCOMMITTED a plain SELECT has no read view: it would read an open writer's bumped counter and its
// uncommitted row, hand a consumer position c+1, and then a rollback would let the NEXT writer take c+1 and commit, which a consumer already holding c+1 skips
// for ever. Nothing in the tree sets the session isolation, so a server-wide default would reach an unpinned read. READ COMMITTED (and REPEATABLE READ) give
// one InnoDB read view per statement, so the switch, the counter, the low-water mark and the rows all come from one committed snapshot.
//
// There is no FOR SHARE or FOR UPDATE anywhere in the read: a locking read of the counter would wait on an open writer's lock and defeat the design.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/go-sql-driver/mysql"
)

var _ ChangeFeedReader = (*MySQLStore)(nil)

// probeMySQLChangeFeedIdentity returns @@server_uuid, or "" with refusedCode set to the MySQL error number (1142 or 1227) when the server refuses the statement
// with an access-denied error. Any other error is returned. UNMEASURED: which code a real refusal of `SELECT @@server_uuid` returns; stock MySQL 8.4 answers it for a login with no global
// privilege. A managed service that refuses it with another code gets an error from the read, not the fallback: the loud direction.
func probeMySQLChangeFeedIdentity(ctx context.Context, db *sql.DB, stmt string) (identity string, refusedCode uint16, err error) {
	err = db.QueryRowContext(ctx, stmt).Scan(&identity)
	if err != nil {
		var me *mysql.MySQLError
		if errors.As(err, &me) && (me.Number == 1142 || me.Number == 1227) {
			return "", me.Number, nil
		}
		return "", 0, err
	}
	return identity, 0, nil
}

// mysqlReadChangesSQL reads the switch, the counter, the tenant's low-water mark and one page of rows in ONE statement. Arguments, in order of appearance (MySQL
// binds ? by appearance): tenant, tenant, def_name, after position, limit.
const mysqlReadChangesSQL = `
WITH b AS (SELECT w.enabled, w.epoch, k.pos AS hi, m.low_water_pos AS lw
             FROM change_feed_switch w
             JOIN change_feed_counter k ON k.id = 1
             LEFT JOIN workflow_change_marks m ON m.tenant_id = ?
            WHERE w.id = 1),
     p AS (SELECT c.run_id, c.change_seq, c.state_version, c.status, c.kind,
                  c.run_created_at, c.changed_at, c.state, c.pos
             FROM workflow_changes c, b
            WHERE b.enabled = 1 AND c.tenant_id = ? AND c.def_name = ?
              AND c.pos > ? AND c.pos <= b.hi
            ORDER BY c.pos
            LIMIT ?)
SELECT b.enabled, b.epoch, b.hi, b.lw,
       p.run_id, p.change_seq, p.state_version, p.status, p.kind,
       p.run_created_at, p.changed_at, p.state, p.pos
  FROM b LEFT JOIN p ON TRUE
 ORDER BY p.pos`

// ReadChanges implements ChangeFeedReader.
func (s *MySQLStore) ReadChanges(ctx context.Context, req ChangeFeedRead) (ChangeFeedPage, error) {
	var zero ChangeFeedPage

	if !req.Latest && req.After == nil {
		return zero, errors.New("read change feed: no cursor and not latest")
	}
	if err := s.requireTenant("read change feed"); err != nil {
		return zero, err
	}

	stmt := "SELECT @@server_uuid"
	if req.mysqlIdentitySQL != "" {
		stmt = req.mysqlIdentitySQL
	}
	identity, refusedCode, err := probeMySQLChangeFeedIdentity(ctx, s.db, stmt)
	if err != nil {
		return zero, fmt.Errorf("read change feed: epoch probe: %w", err)
	}
	branch := "allowed"
	if refusedCode != 0 {
		branch = "refused"
	}
	if prev, loaded := changeFeedProbeLogged.Swap(s.db, branch); !loaded || prev != branch {
		if refusedCode != 0 {
			s.log().InfoContext(ctx, fmt.Sprintf("change feed epoch probe: refused (MySQL error %d): the epoch is the feed's own UUID, and a restore is not detected", refusedCode))
		} else {
			s.log().InfoContext(ctx, "change feed epoch probe: allowed")
		}
	}

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true})
	if err != nil {
		return zero, fmt.Errorf("read change feed: begin: %w", err)
	}
	defer tx.Rollback()

	var afterPos ChangeFeedPosition
	limit := req.Limit
	if req.Latest {
		limit = 0
	} else {
		afterPos = req.After.Pos
	}
	rows, err := tx.QueryContext(ctx, mysqlReadChangesSQL, s.tenantID, s.tenantID, req.DefName, afterPos.XID, limit)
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
			enabled                 int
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
			if enabled != 1 {
				src.Close()
				return zero, ErrChangeFeedDisabled
			}
			hi = uint64(hiN.Int64)
			epoch = effectiveEpoch(metaEpoch, identity)
			if !req.Latest {
				if req.After.Epoch != epoch || req.After.Pos.Seq != 0 || req.After.Pos.XID > hi {
					src.Close()
					if req.afterPage != nil {
						req.afterPage(hi, hi, 0)
					}
					return zero, ErrChangeFeedCursorExpired
				}
				// Below the tenant's low-water mark: the sweeper deleted rows at or below it. A cursor AT the mark has consumed it.
				if lw.Valid && req.After.Pos.XID < uint64(lw.Int64) {
					src.Close()
					if req.afterPage != nil {
						req.afterPage(hi, hi, 0)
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
			// Nothing is sealed on MySQL, so there is no decrypt step: the state is decoded the way ListQueryState decodes it.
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
		return zero, errors.New("read change feed: change_feed_switch or change_feed_counter has no row")
	}

	if req.afterPage != nil {
		req.afterPage(hi, hi, opened)
	}

	next := ChangeFeedPosition{XID: hi, Seq: 0}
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
