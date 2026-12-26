package schedulecoverage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// MarkWriter records one engine database's mark.
type MarkWriter interface {
	RecordMark(ctx context.Context, lineage, eventID uuid.UUID, ev Evidence) error
}

// SQLMarkWriter calls admin.record_schedule_coverage_mark (PostgreSQL 034, SQL Server
// 049) on a connection that logs in as cleat_coverage_mark_writer.
type SQLMarkWriter struct {
	DB      *sql.DB
	Dialect string
}

// RecordMark is idempotent on (lineage, eventID) when the evidence is byte-identical.
func (w SQLMarkWriter) RecordMark(ctx context.Context, lineage, eventID uuid.UUID, ev Evidence) error {
	var scheduler any
	if ev.Scheduler != "" {
		scheduler = ev.Scheduler
	}
	args := []any{lineage.String(), eventID.String(), ev.IsSharded, ev.IsSplit, ev.Affected, ev.Destinations, scheduler}
	switch w.Dialect {
	case DialectPostgres:
		_, err := w.DB.ExecContext(ctx, "SELECT admin.record_schedule_coverage_mark($1, $2, $3, $4, $5, $6, $7)", args...)
		return sanitize("record mark", err)
	case DialectSQLServer:
		// The procedure THROWs 51000 unless the caller holds an open transaction.
		tx, err := w.DB.BeginTx(ctx, nil)
		if err != nil {
			return sanitize("begin", err)
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "EXEC admin.record_schedule_coverage_mark @p1, @p2, @p3, @p4, @p5, @p6, @p7", args...); err != nil {
			return sanitize("record mark", err)
		}
		return sanitize("commit", tx.Commit())
	}
	return errors.New("unknown dialect")
}

var coverageTables = []string{"schedule_coverage_state", "schedule_coverage_marks"}

// ProbeEvidenceReadable checks that both evidence tables exist and are readable as the
// connection's login (the runtime role, SELECT only). The error names the table and the
// database's own error code; it never carries the driver's message.
func ProbeEvidenceReadable(ctx context.Context, db *sql.DB, dialect string) error {
	if dialect != DialectPostgres && dialect != DialectSQLServer {
		return errors.New("unknown dialect")
	}
	for _, t := range coverageTables {
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM admin."+t).Scan(&n); err != nil {
			return fmt.Errorf("admin.%s: %s", t, DescribeDBError(err))
		}
	}
	return nil
}

// MarkPresent reports whether the database shows the mark (lineage, eventID) to the
// connection's login.
func MarkPresent(ctx context.Context, db *sql.DB, dialect string, lineage, eventID uuid.UUID) (bool, error) {
	q := "SELECT count(*) FROM admin.schedule_coverage_marks WHERE engine_lineage_id = $1 AND event_id = $2"
	switch dialect {
	case DialectPostgres:
	case DialectSQLServer:
		q = "SELECT count(*) FROM admin.schedule_coverage_marks WHERE engine_lineage_id = @p1 AND event_id = @p2"
	default:
		return false, errors.New("unknown dialect")
	}
	var n int
	if err := db.QueryRowContext(ctx, q, lineage.String(), eventID.String()).Scan(&n); err != nil {
		return false, fmt.Errorf("admin.schedule_coverage_marks: %s", DescribeDBError(err))
	}
	return n > 0, nil
}

// DescribeDBError reduces a driver error to its code. Driver messages can carry host
// names and role names, so the text is never passed on.
func DescribeDBError(err error) string {
	var pg interface{ SQLState() string }
	var ms interface{ SQLErrorNumber() int32 }
	switch {
	case err == nil:
		return "no error"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case errors.As(err, &pg):
		return "SQLSTATE " + pg.SQLState()
	case errors.As(err, &ms):
		return fmt.Sprintf("SQL Server error %d", ms.SQLErrorNumber())
	}
	return "connection or driver error"
}

func sanitize(what string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %s", what, DescribeDBError(err))
}
