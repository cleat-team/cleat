package engine

// cleat#4553, slice 2: the read side of the change feed (PostgreSQL here; MySQL's read is engine/mysql_change_feed_read.go; SQL Server's is engine/mssql_change_feed_read.go). Slice 1 wrote the rows, with
// triggers; this reads a page of them after a cursor. docs/design/change-feed.md sections 4 and 7 are the specification, and
// docs/reference/change-feed.md says what a consumer may rely on.
//
// ON POSTGRESQL, THE ONE RULE OF THE READ: a page holds only rows whose transaction is older than every transaction still open on the
// cluster (xid < pg_snapshot_xmin(pg_current_snapshot())), and `next` never passes that bound. A writer's row is
// inserted before it commits, so a position the database could hand out to a transaction that has not committed yet
// would be skipped for ever by a consumer that moved past it. The bound is read in the SAME statement as the rows, from
// the same snapshot, so a commit that lands between "the page" and "the bound" cannot move one without the other.
//
// A cursor strictly below the tenant's low-water mark (workflow_change_marks, written by the sweeper in
// store_change_feed_sweep.go) is refused with ErrChangeFeedCursorExpired. The mark is read in the same statement as the
// bound and the rows, so all three come from one snapshot.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/lib/pq"
)

// ChangeFeedPosition is a place in the feed: the transaction id (xid8) of the writer and the row's sequence within the
// outbox. Compared as (XID, Seq), never as text.
//
// On PostgreSQL XID is the writer's xid8 and Seq the outbox sequence. On MySQL XID is change_feed_counter.pos and Seq is always 0 (a counter position needs no
// second key). On SQL Server XID is CONVERT(bigint, workflow_changes.pos), a rowversion, and Seq is always 0.
type ChangeFeedPosition struct {
	XID uint64
	Seq int64
}

// ChangeFeedCursor is a position bound to the feed's epoch. A cursor from another epoch is refused.
type ChangeFeedCursor struct {
	Epoch string
	Pos   ChangeFeedPosition
}

// ChangeFeedRow is one feed row as a consumer sees it.
type ChangeFeedRow struct {
	RunID        string
	ChangeSeq    int64
	StateVersion *int64
	Status       *string // nil on a tombstone
	Kind         string  // created | changed | deleted
	CreatedAt    *time.Time
	ChangedAt    time.Time
	State        map[string]string // nil on a tombstone, and when Unreadable
	Unreadable   bool              // the stored state would not open (D11): delivered, marked, never skipped
	Pos          ChangeFeedPosition
}

// ChangeFeedPage is a page of rows and the cursor to read the next one from.
type ChangeFeedPage struct {
	Rows []ChangeFeedRow
	Next ChangeFeedCursor
}

// ChangeFeedRead is one read.
type ChangeFeedRead struct {
	DefName       string
	After         *ChangeFeedCursor // nil only when Latest
	Latest        bool
	Limit         int // 1..1000, set by the caller
	MaxStateBytes int // 0 = no budget

	// afterPage, when non-nil, is called once per read after the scan stops and before `next` is computed, with the
	// bound and high-water the statement itself returned and the number of rows OPENED. On MySQL, bound and hi are both the counter value the statement
	// read (there is no visibility bound). On SQL Server, bound is MIN_ACTIVE_ROWVERSION() read in its own statement BEFORE the page, and hi is @@DBTS read
	// in the page's statement; the two differ. Only engine tests set it.
	afterPage func(bound, hi uint64, opened int)
	// wrapRows, when non-nil, wraps the statement's result set before the scan loop reads it. Only engine tests set it.
	wrapRows func(feedRowSource) feedRowSource
	// mysqlIdentitySQL, when non-empty, replaces the MySQL epoch probe's statement (`SELECT @@server_uuid`). PostgreSQL ignores it. Only engine tests set it.
	mysqlIdentitySQL string
	// mssqlIdentitySQL, when non-empty, replaces the SQL Server epoch probe's statement. Other dialects ignore it. Only engine tests set it.
	mssqlIdentitySQL string
	// mssqlAfterBound, when non-nil, is called exactly once on SQL Server, after the bound statement and before the page statement, with the bound. Only engine
	// tests set it; it is how a test commits a writer between the two statements.
	mssqlAfterBound func(bound uint64)
}

// feedRowSource is the part of *sql.Rows the scan loop uses.
type feedRowSource interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close() error
}

// ErrChangeFeedDisabled is returned by a read while the per-database switch is off.
var ErrChangeFeedDisabled = errors.New("change_feed_disabled")

// ErrChangeFeedCursorExpired is returned for a cursor of another epoch, one above the feed's high-water mark, or one
// below the tenant's low-water mark (the retention sweeper deleted rows at or below that mark).
var ErrChangeFeedCursorExpired = errors.New("change_feed_cursor_expired")

// SQL SERVER HAS THE TABLES, THE SWITCH, THE TRIGGER, THE READ, THE SWEEPER AND THE RETENTION SETTER (cleat#4553: producers, read, then sweeper and setter).
// migration 026 creates dbo.workflow_changes, dbo.workflow_change_heads, dbo.workflow_change_marks and the one-row
// dbo.change_feed_meta switch, with their TenantFilter_* policies and admin.change_feed_enable / admin.change_feed_disable;
// migration 031 adds the statement trigger on dbo.workflow_instances; migration 032 adds admin.change_feed_set_retention and admin.change_feed_reset_epoch.
// *MSSQLStore implements ChangeFeedReader (mssql_change_feed_read.go) and ChangeFeedSweeper (mssql_change_feed_sweep.go). THE FEED IS STILL OFF: the switch
// ships disabled, and the read route answers 409 change_feed_disabled on SQL Server, not 501 (READ: the route's type assertion and writeChangeFeedReadError).
// Whether the dialect is supported is tiers.yaml's to say, not this comment's.

// MYSQL HAS THE COUNTER, SWITCH, TABLES, ROW TRIGGERS, THE READ, THE SWEEPER AND THE RETENTION SETTER (cleat#4553: producers, read, then sweeper and setter).
// migration 018 creates change_feed_counter, change_feed_switch, workflow_changes, workflow_change_heads and workflow_change_marks, with change_feed_capture
// and three row triggers on workflow_instances; migration 021 adds change_feed_set_retention and change_feed_reset_epoch. *MySQLStore implements
// ChangeFeedReader (mysql_change_feed_read.go) and ChangeFeedSweeper (mysql_change_feed_sweep.go). THE FEED IS STILL OFF: the switch ships disabled, and the
// read route answers 409 change_feed_disabled on MySQL, not 501 (READ: the route's type assertion and writeChangeFeedReadError). Whether the dialect is
// supported is tiers.yaml's to say, not this comment's.

// ChangeFeedReader is implemented by *PostgresStore, *MySQLStore and *MSSQLStore. ShardedStore does not implement it.
type ChangeFeedReader interface {
	ReadChanges(ctx context.Context, req ChangeFeedRead) (ChangeFeedPage, error)
}

var _ ChangeFeedReader = (*PostgresStore)(nil)

// ChangeFeedSweep is what one sweep of one tenant did.
type ChangeFeedSweep struct {
	Enabled      bool               // false: the feed is off; nothing was deleted
	Cutoff       time.Time          // now() - the retention, read in the sweep's transaction (PostgreSQL: change_feed_meta.retention; MySQL: change_feed_switch.retention_days, in UTC; SQL Server: change_feed_meta.retention_days, in UTC)
	Bound        uint64             // PostgreSQL: pg_snapshot_xmin(pg_current_snapshot()) read at the start; only rows with xid < Bound are eligible. MySQL: always 0, there is no visibility bound (the position is the counter). SQL Server: CONVERT(bigint, MIN_ACTIVE_ROWVERSION()) read at the start; only rows with pos below it are eligible
	Swept        bool               // a position P was found, and the rows at or below it were deleted
	P            ChangeFeedPosition // the highest eligible position this sweep found, when Swept, else zero
	LowWater     ChangeFeedPosition // the tenant's STORED mark after this sweep, read back in the same transaction. It can be above P (the upsert never lowers it). Zero when the tenant has no mark row.
	RowsDeleted  int64
	HeadsDeleted int64
}

// ChangeFeedSweeper is implemented by *PostgresStore, *MySQLStore and *MSSQLStore. The worker reaches it by a type
// assertion. ShardedStore does not implement it. On MySQL the position is the counter, carried in XID with Seq 0; on SQL Server it is CONVERT(bigint, pos) of a rowversion, in XID with Seq 0.
type ChangeFeedSweeper interface {
	SweepChangeFeed(ctx context.Context) (ChangeFeedSweep, error)
}

var _ ChangeFeedSweeper = (*PostgresStore)(nil)

// changeFeedProbeLogged remembers, per connection pool, the probe branch last logged for it.
var changeFeedProbeLogged sync.Map // *sql.DB -> string

// probeChangeFeedIdentity returns "<system_identifier>/<timeline>", or "" with refused=true when the role may not read
// pg_control_* (SQLSTATE 42501, as on a managed service). Any other error is returned.
func probeChangeFeedIdentity(ctx context.Context, db *sql.DB) (identity string, refused bool, err error) {
	var sysID, tl string
	err = db.QueryRowContext(ctx,
		`SELECT s.system_identifier::text, c.timeline_id::text FROM pg_control_system() s, pg_control_checkpoint() c`).Scan(&sysID, &tl)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "42501" {
			return "", true, nil
		}
		return "", false, err
	}
	return sysID + "/" + tl, false, nil
}

// effectiveEpoch combines the feed's own UUID with the server identity. With no identity (the probe was refused) it is
// the feed's own UUID, and a restore is not detected.
func effectiveEpoch(metaEpoch, identity string) string {
	if identity == "" {
		return metaEpoch
	}
	sum := sha256.Sum256([]byte(metaEpoch + "/" + identity))
	return hex.EncodeToString(sum[:])[:32]
}

const readChangesSQL = `
WITH b AS (SELECT m.enabled, m.epoch::text AS epoch,
                  pg_snapshot_xmin(pg_current_snapshot()) AS bound,
                  pg_snapshot_xmax(pg_current_snapshot()) AS hi,
                  k.low_water_xid AS lw_xid, k.low_water_seq AS lw_seq
             FROM change_feed_meta m
             LEFT JOIN workflow_change_marks k ON k.tenant_id = $1),
     p AS (SELECT c.run_id, c.change_seq, c.state_version, c.status, c.kind,
                  c.run_created_at, c.changed_at, c.state::text AS state, c.xid, c.seq
             FROM workflow_changes c, b
            WHERE b.enabled AND c.tenant_id = $1 AND c.def_name = $2
              AND (c.xid, c.seq) > ($3::text::xid8, $4::bigint)
              AND c.xid < b.bound
            ORDER BY c.xid, c.seq
            LIMIT $5)
SELECT b.enabled, b.epoch, b.bound::text, b.hi::text, b.lw_xid::text, b.lw_seq,
       p.run_id, p.change_seq, p.state_version, p.status, p.kind,
       p.run_created_at, p.changed_at, p.state, p.xid::text AS xid_text, p.seq
  FROM b LEFT JOIN p ON true
 ORDER BY p.xid, p.seq`

// ReadChanges implements ChangeFeedReader.
func (s *PostgresStore) ReadChanges(ctx context.Context, req ChangeFeedRead) (ChangeFeedPage, error) {
	var zero ChangeFeedPage

	identity, refused, err := probeChangeFeedIdentity(ctx, s.db)
	if err != nil {
		return zero, fmt.Errorf("read change feed: epoch probe: %w", err)
	}
	branch := "allowed"
	if refused {
		branch = "refused"
	}
	if prev, loaded := changeFeedProbeLogged.Swap(s.db, branch); !loaded || prev != branch {
		if refused {
			s.log().InfoContext(ctx, "change feed epoch probe: refused (42501): the epoch is the feed's own UUID, and a restore is not detected")
		} else {
			s.log().InfoContext(ctx, "change feed epoch probe: allowed")
		}
	}

	tx, err := s.beginTxWithRLS(ctx)
	if err != nil {
		return zero, fmt.Errorf("read change feed: begin: %w", err)
	}
	defer tx.Rollback()

	afterXID, afterSeq, limit := "0", int64(0), req.Limit
	var afterPos ChangeFeedPosition
	if req.Latest {
		limit = 0
	} else {
		if req.After == nil {
			return zero, errors.New("read change feed: no cursor and not latest")
		}
		afterPos = req.After.Pos
		afterXID, afterSeq = strconv.FormatUint(afterPos.XID, 10), afterPos.Seq
	}
	rows, err := tx.QueryContext(ctx, readChangesSQL, s.tenantID, req.DefName, afterXID, afterSeq, limit)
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
		bound, hi    uint64
		used, opened int
		first        = true
		cutByBudget  bool
	)
	for src.Next() {
		var (
			enabled                          bool
			metaEpoch, boundS, hiS           string
			lwXIDS                           sql.NullString
			lwSeq                            sql.NullInt64
			runID, status, kind, state, xidS sql.NullString
			changeSeq, stateVersion, seq     sql.NullInt64
			createdAt, changedAt             sql.NullTime
		)
		if err := src.Scan(&enabled, &metaEpoch, &boundS, &hiS, &lwXIDS, &lwSeq, &runID, &changeSeq, &stateVersion, &status, &kind,
			&createdAt, &changedAt, &state, &xidS, &seq); err != nil {
			src.Close()
			return zero, fmt.Errorf("read change feed: scan: %w", err)
		}
		if first {
			first = false
			if !enabled {
				src.Close()
				return zero, ErrChangeFeedDisabled
			}
			var perr error
			if bound, perr = strconv.ParseUint(boundS, 10, 64); perr != nil {
				src.Close()
				return zero, fmt.Errorf("read change feed: bound %q: %w", boundS, perr)
			}
			if hi, perr = strconv.ParseUint(hiS, 10, 64); perr != nil {
				src.Close()
				return zero, fmt.Errorf("read change feed: high-water %q: %w", hiS, perr)
			}
			epoch = effectiveEpoch(metaEpoch, identity)
			if !req.Latest {
				if req.After.Epoch != epoch || req.After.Pos.XID > hi {
					src.Close()
					if req.afterPage != nil {
						req.afterPage(bound, hi, 0) // an expired cursor still reports the bound and high-water it was judged against
					}
					return zero, ErrChangeFeedCursorExpired
				}
				// Below the tenant's low-water mark: the sweeper deleted rows at or below it. A cursor AT the mark has consumed it.
				if lwXIDS.Valid && lwSeq.Valid {
					lwXID, lerr := strconv.ParseUint(lwXIDS.String, 10, 64)
					if lerr != nil {
						src.Close()
						return zero, fmt.Errorf("read change feed: low-water %q: %w", lwXIDS.String, lerr)
					}
					if p := req.After.Pos; p.XID < lwXID || (p.XID == lwXID && p.Seq < lwSeq.Int64) {
						src.Close()
						if req.afterPage != nil {
							req.afterPage(bound, hi, 0)
						}
						return zero, ErrChangeFeedCursorExpired
					}
				}
			}
		}
		if !runID.Valid {
			continue // the meta-only row: nothing in the window
		}
		xid, perr := strconv.ParseUint(xidS.String, 10, 64)
		if perr != nil {
			src.Close()
			return zero, fmt.Errorf("read change feed: xid %q: %w", xidS.String, perr)
		}
		row := ChangeFeedRow{
			RunID:     runID.String,
			ChangeSeq: changeSeq.Int64,
			Kind:      kind.String,
			ChangedAt: changedAt.Time,
			Pos:       ChangeFeedPosition{XID: xid, Seq: seq.Int64},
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
			st, oerr := s.openQueryStateErr(sql.NullString{String: state.String, Valid: state.Valid})
			if oerr != nil {
				row.Unreadable = true
			} else {
				row.State = st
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
		req.afterPage(bound, hi, opened)
	}

	next := ChangeFeedPosition{XID: bound, Seq: 0}
	if !req.Latest && (cutByBudget || (len(out) > 0 && len(out) == req.Limit)) {
		next = out[len(out)-1].Pos
	}
	if !req.Latest && (afterPos.XID > next.XID || (afterPos.XID == next.XID && afterPos.Seq > next.Seq)) {
		next = afterPos
	}
	if err := tx.Commit(); err != nil {
		return zero, fmt.Errorf("read change feed: commit: %w", err)
	}
	return ChangeFeedPage{Rows: out, Next: ChangeFeedCursor{Epoch: epoch, Pos: next}}, nil
}
