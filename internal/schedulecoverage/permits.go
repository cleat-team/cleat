package schedulecoverage

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

// Permit is the live controller permit for one engine lineage: the only positive
// evidence. A task-5 reader matches all four ids and a mark always vetoes.
type Permit struct {
	Deployment, Lineage, Incarnation, Generation uuid.UUID
}

// PermitRow is one admin.schedule_coverage_state row.
type PermitRow = Permit

// MarkRow is the key of one admin.schedule_coverage_marks row.
type MarkRow struct{ Lineage, Event uuid.UUID }

// PermitPublisher writes the state table through the cleat_coverage_publisher login.
type PermitPublisher interface {
	// Publish inserts the permit; a row already present for (deployment, lineage) fails.
	Publish(ctx context.Context, p Permit) error
	// Withdraw deletes the row for (deployment, lineage), whatever its ids. It is
	// idempotent: no row is success.
	Withdraw(ctx context.Context, deployment, lineage uuid.UUID) error
}

// EvidenceReader reads both evidence tables through a runtime-role login (SELECT only).
type EvidenceReader interface {
	Marks(ctx context.Context) ([]MarkRow, error)
	Permits(ctx context.Context) ([]PermitRow, error)
}

// SQLPermitPublisher is the PermitPublisher over database/sql. Plain statements, no
// procedure: the grant is table-level (034, 049).
type SQLPermitPublisher struct {
	DB      *sql.DB
	Dialect string
}

// Each statement is a whole literal per dialect: nothing is spliced into SQL text, so there is no
// fragment for a taint scan to follow and the placeholder style cannot drift from the text.
const (
	publishPermitPostgres   = "INSERT INTO admin.schedule_coverage_state (deployment_id, engine_lineage_id, destination_incarnation_id, generation_id) VALUES ($1, $2, $3, $4)"
	publishPermitSQLServer  = "INSERT INTO admin.schedule_coverage_state (deployment_id, engine_lineage_id, destination_incarnation_id, generation_id) VALUES (@p1, @p2, @p3, @p4)"
	withdrawPermitPostgres  = "DELETE FROM admin.schedule_coverage_state WHERE deployment_id = $1 AND engine_lineage_id = $2"
	withdrawPermitSQLServer = "DELETE FROM admin.schedule_coverage_state WHERE deployment_id = @p1 AND engine_lineage_id = @p2"
)

// Publish implements PermitPublisher.
func (p SQLPermitPublisher) Publish(ctx context.Context, permit Permit) error {
	var q string
	switch p.Dialect {
	case DialectPostgres:
		q = publishPermitPostgres
	case DialectSQLServer:
		q = publishPermitSQLServer
	default:
		return errors.New("unknown dialect")
	}
	_, err := p.DB.ExecContext(ctx, q, permit.Deployment.String(), permit.Lineage.String(), permit.Incarnation.String(), permit.Generation.String())
	return sanitize("publish permit", err)
}

// Withdraw implements PermitPublisher.
func (p SQLPermitPublisher) Withdraw(ctx context.Context, deployment, lineage uuid.UUID) error {
	var q string
	switch p.Dialect {
	case DialectPostgres:
		q = withdrawPermitPostgres
	case DialectSQLServer:
		q = withdrawPermitSQLServer
	default:
		return errors.New("unknown dialect")
	}
	_, err := p.DB.ExecContext(ctx, q, deployment.String(), lineage.String())
	return sanitize("withdraw permit", err)
}

// SQLEvidenceReader is the EvidenceReader over database/sql. Ids are read as text: the
// SQL Server driver scans a uniqueidentifier as mixed-endian bytes.
type SQLEvidenceReader struct {
	DB      *sql.DB
	Dialect string
}

// The evidence reads are whole literals per dialect, like the permit writes: ids are read as text
// (::text, CONVERT(varchar(36), ...)) and nothing is spliced into the SQL.
const (
	readMarksPostgres    = "SELECT engine_lineage_id::text, event_id::text FROM admin.schedule_coverage_marks"
	readMarksSQLServer   = "SELECT CONVERT(varchar(36), engine_lineage_id), CONVERT(varchar(36), event_id) FROM admin.schedule_coverage_marks"
	readPermitsPostgres  = "SELECT deployment_id::text, engine_lineage_id::text, destination_incarnation_id::text, generation_id::text FROM admin.schedule_coverage_state"
	readPermitsSQLServer = "SELECT CONVERT(varchar(36), deployment_id), CONVERT(varchar(36), engine_lineage_id), CONVERT(varchar(36), destination_incarnation_id), CONVERT(varchar(36), generation_id) FROM admin.schedule_coverage_state"
)

func (r SQLEvidenceReader) read(ctx context.Context, what, postgres, sqlserver string, ncols int) ([][]string, error) {
	var q string
	switch r.Dialect {
	case DialectPostgres:
		q = postgres
	case DialectSQLServer:
		q = sqlserver
	default:
		return nil, errors.New("unknown dialect")
	}
	rows, err := r.DB.QueryContext(ctx, q)
	if err != nil {
		return nil, sanitize(what, err)
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		vals := make([]string, ncols)
		ptrs := make([]any, ncols)
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, sanitize(what, err)
		}
		out = append(out, vals)
	}
	return out, sanitize(what, rows.Err())
}

func parseAll(vals []string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, len(vals))
	for i, v := range vals {
		id, err := uuid.Parse(v)
		if err != nil {
			return nil, errors.New("a stored id is not a UUID")
		}
		out[i] = id
	}
	return out, nil
}

// Marks implements EvidenceReader.
func (r SQLEvidenceReader) Marks(ctx context.Context) ([]MarkRow, error) {
	rows, err := r.read(ctx, "read marks", readMarksPostgres, readMarksSQLServer, 2)
	if err != nil {
		return nil, err
	}
	var out []MarkRow
	for _, row := range rows {
		ids, err := parseAll(row)
		if err != nil {
			return nil, err
		}
		out = append(out, MarkRow{Lineage: ids[0], Event: ids[1]})
	}
	return out, nil
}

// Permits implements EvidenceReader.
func (r SQLEvidenceReader) Permits(ctx context.Context) ([]PermitRow, error) {
	rows, err := r.read(ctx, "read permits", readPermitsPostgres, readPermitsSQLServer, 4)
	if err != nil {
		return nil, err
	}
	var out []PermitRow
	for _, row := range rows {
		ids, err := parseAll(row)
		if err != nil {
			return nil, err
		}
		out = append(out, PermitRow{Deployment: ids[0], Lineage: ids[1], Incarnation: ids[2], Generation: ids[3]})
	}
	return out, nil
}
