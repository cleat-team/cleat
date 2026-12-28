package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrIncarnationMoved is what a GUARDED write returns when the tenant the request authenticated as is not the
// tenant now holding its id: the locked admin.tenants row has another incarnation, or there is no row at all
// (cleat#3552 S5e). Nothing was written. It wraps nothing, so it can never be reported as a conflict of
// another kind.
var ErrIncarnationMoved = errors.New("tenant incarnation moved")

// ErrIncarnationLockUnavailable is what a GUARDED write returns when admin.lock_tenant_incarnation (or the
// table it reads) does not exist in the database the write ran in. The worker answers it with 501, and never
// falls back to the unguarded write: the lock is the whole point of the route.
var ErrIncarnationLockUnavailable = errors.New("tenant incarnation lock unavailable")

// isUndefinedRoutineOrRelation reports the "this routine or its table is not here" errors, by CODE and never
// by driver text: PostgreSQL 42883 (undefined_function) and 42P01 (undefined_table); SQL Server 2812 (could not
// find stored procedure) and 208 (invalid object name). Both drivers expose the code through a structural
// method, as describeCoverageDBError reads it.
func isUndefinedRoutineOrRelation(err error) bool {
	var pg interface{ SQLState() string }
	var ms interface{ SQLErrorNumber() int32 }
	switch {
	case errors.As(err, &pg):
		s := pg.SQLState()
		return s == "42883" || s == "42P01"
	case errors.As(err, &ms):
		n := ms.SQLErrorNumber()
		return n == 2812 || n == 208
	}
	return false
}

// pgLockTenantIncarnation takes the row lock of the tenant in tx's own RLS context and returns that row's
// incarnation. tx must be open and carry the tenant (beginTxWithRLS): the function takes no tenant argument,
// so the transaction's context names it. ok=false means there is no such row (the function returned NULL).
func pgLockTenantIncarnation(ctx context.Context, tx *sql.Tx) (inc int64, ok bool, err error) {
	var n sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT admin.lock_tenant_incarnation()`).Scan(&n); err != nil {
		if isUndefinedRoutineOrRelation(err) {
			return 0, false, ErrIncarnationLockUnavailable
		}
		return 0, false, fmt.Errorf("lock tenant incarnation: %w", err)
	}
	return n.Int64, n.Valid, nil
}

// mssqlLockTenantIncarnation is pgLockTenantIncarnation on SQL Server: the procedure returns the incarnation
// in its one OUTPUT parameter. The batch runs on tx's pinned connection, whose session context carries the
// tenant (beginTxWithContext).
func mssqlLockTenantIncarnation(ctx context.Context, tx *sql.Tx) (inc int64, ok bool, err error) {
	var n sql.NullInt64
	if err := tx.QueryRowContext(ctx,
		`DECLARE @i BIGINT; EXEC admin.lock_tenant_incarnation @incarnation = @i OUTPUT; SELECT @i;`).Scan(&n); err != nil {
		if isUndefinedRoutineOrRelation(err) {
			return 0, false, ErrIncarnationLockUnavailable
		}
		return 0, false, fmt.Errorf("lock tenant incarnation: %w", err)
	}
	return n.Int64, n.Valid, nil
}
