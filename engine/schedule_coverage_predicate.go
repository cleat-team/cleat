package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
)

// This file is the runtime coverage predicate of the schedule coverage guard (cleat#5142 D-I
// task 5, r2 in docs/design/schedule-coverage-guard.md). It answers one question through the
// engine's own pool, as the runtime role: may THIS database hold positive coverage for the
// binding the controller issued? It is a READ. It writes nothing and never marks. Until
// S5e-4 (2026-12-28) no listing handler consulted it; both schedule listings consult it now,
// through the gate (internal/schedulecoverage), to decide X-Cleat-Schedules-Guarded.

// ScheduleCoverageBinding is the four ids a controller-issued admission carries. All four
// must match the live permit row; a zero id withholds.
type ScheduleCoverageBinding struct {
	Deployment, Lineage, Incarnation, Generation uuid.UUID
}

// ErrScheduleCoverageWithheld is wrapped by every reason coverage is withheld. It is
// sentinel text plus a SQLSTATE or SQL Server error number: never a driver message, which
// can carry a host or a role name.
var ErrScheduleCoverageWithheld = errors.New("schedule coverage is withheld")

// Each statement is a whole literal per dialect (nothing is spliced), with two scalar
// subqueries so the permit count and the mark count come from one statement under one
// serializable transaction. A mark for the lineage vetoes beside a live permit.
const (
	coveragePredicatePostgres = `SELECT
	(SELECT COUNT(*) FROM admin.schedule_coverage_state WHERE deployment_id = $1 AND engine_lineage_id = $2 AND destination_incarnation_id = $3 AND generation_id = $4),
	(SELECT COUNT(*) FROM admin.schedule_coverage_marks WHERE engine_lineage_id = $2)`
	coveragePredicateSQLServer = `SELECT
	(SELECT COUNT(*) FROM admin.schedule_coverage_state WHERE deployment_id = @p1 AND engine_lineage_id = @p2 AND destination_incarnation_id = @p3 AND generation_id = @p4),
	(SELECT COUNT(*) FROM admin.schedule_coverage_marks WHERE engine_lineage_id = @p2)`
)

// ReadScheduleCoverage returns nil only when exactly one admin.schedule_coverage_state row
// matches all four ids of b and no admin.schedule_coverage_marks row exists for the lineage.
// dialect is "postgres" or "sqlserver" (the schedulecoverage package's names). Every other
// outcome, a read error, a timeout, an absent schema or a denied SELECT included, wraps
// ErrScheduleCoverageWithheld: it never guesses and never retries. The caller bounds ctx.
func ReadScheduleCoverage(ctx context.Context, db *sql.DB, dialect string, b ScheduleCoverageBinding) error {
	var q string
	switch dialect {
	case "postgres":
		q = coveragePredicatePostgres
	case "sqlserver":
		q = coveragePredicateSQLServer
	default:
		return fmt.Errorf("%w: unknown dialect", ErrScheduleCoverageWithheld)
	}
	if db == nil {
		return fmt.Errorf("%w: no engine pool", ErrScheduleCoverageWithheld)
	}
	for _, id := range []uuid.UUID{b.Deployment, b.Lineage, b.Incarnation, b.Generation} {
		if id == uuid.Nil {
			return fmt.Errorf("%w: the binding carries a zero id", ErrScheduleCoverageWithheld)
		}
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable, ReadOnly: dialect == "postgres"})
	if err != nil {
		return fmt.Errorf("%w: coverage evidence unreadable: %s", ErrScheduleCoverageWithheld, describeCoverageDBError(ctx, err))
	}
	defer func() { _ = tx.Rollback() }()
	var permits, marks int
	if err := tx.QueryRowContext(ctx, q, b.Deployment.String(), b.Lineage.String(), b.Incarnation.String(), b.Generation.String()).Scan(&permits, &marks); err != nil {
		return fmt.Errorf("%w: coverage evidence unreadable: %s", ErrScheduleCoverageWithheld, describeCoverageDBError(ctx, err))
	}
	switch {
	case marks > 0:
		return fmt.Errorf("%w: the lineage carries a mark", ErrScheduleCoverageWithheld)
	case permits != 1:
		return fmt.Errorf("%w: no live permit matches the binding", ErrScheduleCoverageWithheld)
	}
	return nil
}

// describeCoverageDBError reduces a driver error to its code, as the controller's mark
// routine does (internal/schedulecoverage/marks.go): driver text can carry host and role
// names, so it is never passed on.
func describeCoverageDBError(ctx context.Context, err error) string {
	// A query cancelled by its context comes back as the driver's own "canceling statement"
	// error, which says nothing about why: the context does.
	if cerr := ctx.Err(); cerr != nil && err != nil {
		err = cerr
	}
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
