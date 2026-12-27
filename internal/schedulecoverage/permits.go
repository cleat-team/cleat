package schedulecoverage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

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

func (p SQLPermitPublisher) param(n int) (string, error) {
	switch p.Dialect {
	case DialectPostgres:
		return fmt.Sprintf("$%d", n), nil
	case DialectSQLServer:
		return fmt.Sprintf("@p%d", n), nil
	}
	return "", errors.New("unknown dialect")
}

// Publish implements PermitPublisher.
func (p SQLPermitPublisher) Publish(ctx context.Context, permit Permit) error {
	if _, err := p.param(1); err != nil {
		return err
	}
	q := "INSERT INTO admin.schedule_coverage_state (deployment_id, engine_lineage_id, destination_incarnation_id, generation_id) VALUES (" +
		mustParam(p, 1) + ", " + mustParam(p, 2) + ", " + mustParam(p, 3) + ", " + mustParam(p, 4) + ")"
	_, err := p.DB.ExecContext(ctx, q, permit.Deployment.String(), permit.Lineage.String(), permit.Incarnation.String(), permit.Generation.String())
	return sanitize("publish permit", err)
}

// Withdraw implements PermitPublisher.
func (p SQLPermitPublisher) Withdraw(ctx context.Context, deployment, lineage uuid.UUID) error {
	if _, err := p.param(1); err != nil {
		return err
	}
	q := "DELETE FROM admin.schedule_coverage_state WHERE deployment_id = " + mustParam(p, 1) + " AND engine_lineage_id = " + mustParam(p, 2)
	_, err := p.DB.ExecContext(ctx, q, deployment.String(), lineage.String())
	return sanitize("withdraw permit", err)
}

func mustParam(p SQLPermitPublisher, n int) string {
	s, _ := p.param(n)
	return s
}

// SQLEvidenceReader is the EvidenceReader over database/sql. Ids are read as text: the
// SQL Server driver scans a uniqueidentifier as mixed-endian bytes.
type SQLEvidenceReader struct {
	DB      *sql.DB
	Dialect string
}

func (r SQLEvidenceReader) cast(col string) (string, error) {
	switch r.Dialect {
	case DialectPostgres:
		return col + "::text", nil
	case DialectSQLServer:
		return "CONVERT(varchar(36), " + col + ")", nil
	}
	return "", errors.New("unknown dialect")
}

func (r SQLEvidenceReader) read(ctx context.Context, what, table string, cols ...string) ([][]string, error) {
	sel := ""
	for i, c := range cols {
		x, err := r.cast(c)
		if err != nil {
			return nil, err
		}
		if i > 0 {
			sel += ", "
		}
		sel += x
	}
	rows, err := r.DB.QueryContext(ctx, "SELECT "+sel+" FROM admin."+table)
	if err != nil {
		return nil, sanitize(what, err)
	}
	defer rows.Close()
	var out [][]string
	for rows.Next() {
		vals := make([]string, len(cols))
		ptrs := make([]any, len(cols))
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
	rows, err := r.read(ctx, "read marks", "schedule_coverage_marks", "engine_lineage_id", "event_id")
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
	rows, err := r.read(ctx, "read permits", "schedule_coverage_state", "deployment_id", "engine_lineage_id", "destination_incarnation_id", "generation_id")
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
