package auth_test

// cleat#3552 S5e-1, (o8). admin.lock_tenant_incarnation takes no tenant: the only row it can lock is the row
// of the tenant the session's context names. Four things are measured, each against a case that would pass
// if the function were wrong:
//
//   - catalog: no parameter (PostgreSQL pronargs = 0; SQL Server one OUTPUT parameter), no PUBLIC EXECUTE;
//   - which row: in A's context it locks A's row and not B's, seen by a second session running the DROP's own
//     lock statement without waiting;
//   - no context: it errors, and a second session can lock both rows;
//   - no row: a context naming no tenant row returns NULL, not an error and not a lock.
//
// Every session is the runtime role. Reading the owner back out of the catalog is the owner's job.

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
)

// discard closes conn and tells the pool to drop the physical connection instead of reusing it. These tests set
// a tenant on the SESSION (SQL Server's sp_set_session_context, and SET LOCK_TIMEOUT), and a connection handed
// back to the pool with that state intermittently failed its next use with "Read: EOF" (measured 2026-12-28:
// 4 runs of 6 when run together, none alone). A connection nobody reuses cannot carry state into the next case.
func discard(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	_ = conn.Close()
}

// lockSession is one connection of the runtime pool with a transaction open, as a guarded route would hold.
type lockSession struct {
	f  *checkedDropDB
	tx *sql.Tx
}

// beginLockSession opens a transaction on a pinned runtime connection, in tenant's context when tenant is not
// uuid.Nil. PostgreSQL sets the transaction-local setting the way the engine does (set_config, is_local true);
// SQL Server sets the connection's session context before the transaction, as its pool does at connect.
func (f *checkedDropDB) beginLockSession(t *testing.T, tenant uuid.UUID) *lockSession {
	t.Helper()
	ctx := t.Context()
	conn, err := f.runtime.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { discard(conn) })
	if f.dialect == plugin.DialectMSSQL && tenant != uuid.Nil {
		if _, err := conn.ExecContext(ctx, "EXEC sp_set_session_context @key=N'tenant_id', @value=N'"+tenant.String()+"'"); err != nil {
			t.Fatalf("set the session context: %v", err)
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	if f.dialect == plugin.DialectPostgres && tenant != uuid.Nil {
		if _, err := tx.ExecContext(ctx, "SELECT set_config('cleat.tenant_id', $1, true)", tenant.String()); err != nil {
			t.Fatalf("set cleat.tenant_id: %v", err)
		}
	}
	return &lockSession{f: f, tx: tx}
}

// lock calls the function in the open transaction.
func (s *lockSession) lock(ctx context.Context) (sql.NullInt64, error) {
	var n sql.NullInt64
	stmt := "SELECT admin.lock_tenant_incarnation()"
	if s.f.dialect == plugin.DialectMSSQL {
		stmt = "DECLARE @i BIGINT; EXEC admin.lock_tenant_incarnation @incarnation = @i OUTPUT; SELECT @i"
	}
	err := s.tx.QueryRowContext(ctx, stmt).Scan(&n)
	return n, err
}

// dropLock runs the DROP's lock statement for id without waiting, in a fresh transaction on its own
// connection. A nil error means it got the row; the lock error means someone else holds it.
func (f *checkedDropDB) dropLock(t *testing.T, id uuid.UUID) error {
	t.Helper()
	ctx := t.Context()
	conn, err := f.runtime.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer discard(conn)
	stmt := auth.DropLockTenantStatement(string(f.dialect))
	if f.dialect == plugin.DialectMSSQL {
		if _, err := conn.ExecContext(ctx, "SET LOCK_TIMEOUT 0"); err != nil {
			t.Fatal(err)
		}
	} else {
		stmt += " NOWAIT"
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	rows, err := tx.QueryContext(ctx, stmt, id.String())
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n != 1 {
		t.Fatalf("the drop's lock statement returned %d rows for %s, want 1", n, id)
	}
	return nil
}

// isLockError says whether err is the refusal of a lock that could not be taken at once: PostgreSQL 55P03,
// SQL Server 1222.
func (f *checkedDropDB) isLockError(err error) bool {
	if err == nil {
		return false
	}
	if f.dialect == plugin.DialectMSSQL {
		return hasDropMSSQLError(err, 1222)
	}
	var s interface{ SQLState() string }
	return errors.As(err, &s) && s.SQLState() == "55P03"
}

func TestTheTenantIncarnationLockTakesNoTenant(t *testing.T) {
	for _, dialect := range drainedDialects {
		t.Run(string(dialect), func(t *testing.T) {
			f := newIncarnationDB(t, dialect)
			a, b := uuid.New(), uuid.New()
			_, ha := f.keyFor(t, a)
			_, hb := f.keyFor(t, b)
			if ha.Incarnation == hb.Incarnation {
				t.Fatalf("UNMEASURED: two tenants share incarnation %d", ha.Incarnation)
			}

			t.Run("catalog", func(t *testing.T) {
				ctx := t.Context()
				if dialect == plugin.DialectPostgres {
					var n, args int
					var definer bool
					var owner string
					var oid uint32
					err := f.owner.QueryRowContext(ctx, `SELECT count(*) OVER (), p.pronargs, p.prosecdef, pg_get_userbyid(p.proowner), p.oid
						FROM pg_proc p JOIN pg_namespace s ON s.oid = p.pronamespace
						WHERE s.nspname = 'admin' AND p.proname = 'lock_tenant_incarnation'`).Scan(&n, &args, &definer, &owner, &oid)
					if err != nil || n != 1 {
						t.Fatalf("UNMEASURED: the function is not in the catalog exactly once (%d, %v)", n, err)
					}
					var public, app bool
					if err := f.owner.QueryRowContext(ctx, `SELECT has_function_privilege('public', $1::oid, 'EXECUTE'),
						has_function_privilege('cleat_app', $1::oid, 'EXECUTE')`, oid).Scan(&public, &app); err != nil {
						t.Fatal(err)
					}
					t.Logf("MEASURED: pronargs=%d security definer=%v owner=%s PUBLIC execute=%v cleat_app execute=%v", args, definer, owner, public, app)
					if args != 0 {
						t.Errorf("pronargs = %d: the function takes a tenant argument", args)
					}
					if !definer {
						t.Errorf("the function is not SECURITY DEFINER")
					}
					if public {
						t.Errorf("PUBLIC holds EXECUTE on admin.lock_tenant_incarnation()")
					}
					if !app {
						t.Errorf("cleat_app lacks EXECUTE on admin.lock_tenant_incarnation()")
					}
					return
				}
				rows, err := f.owner.QueryContext(ctx, `SELECT is_output FROM sys.parameters WHERE object_id = OBJECT_ID(N'admin.lock_tenant_incarnation')`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				var outs []bool
				for rows.Next() {
					var o bool
					if err := rows.Scan(&o); err != nil {
						t.Fatal(err)
					}
					outs = append(outs, o)
				}
				if len(outs) != 1 || !outs[0] {
					t.Errorf("sys.parameters rows (is_output) = %v, want exactly one OUTPUT parameter", outs)
				}
				var public int
				if err := f.owner.QueryRowContext(ctx, `SELECT count(*) FROM sys.database_permissions
					WHERE class = 1 AND major_id = OBJECT_ID(N'admin.lock_tenant_incarnation') AND grantee_principal_id = 0
					  AND permission_name = N'EXECUTE' AND state IN ('G', 'W')`).Scan(&public); err != nil {
					t.Fatal(err)
				}
				var owner string
				if err := f.owner.QueryRowContext(ctx, `SELECT ISNULL(USER_NAME(o.principal_id), USER_NAME(s.principal_id)) FROM sys.objects o
					JOIN sys.schemas s ON s.schema_id = o.schema_id WHERE o.object_id = OBJECT_ID(N'admin.lock_tenant_incarnation')`).Scan(&owner); err != nil {
					t.Fatal(err)
				}
				t.Logf("MEASURED: parameters=%d owner=%s PUBLIC object-level EXECUTE grants=%d", len(outs), owner, public)
				if public != 0 {
					t.Errorf("PUBLIC holds EXECUTE on admin.lock_tenant_incarnation")
				}
			})

			t.Run("which row", func(t *testing.T) {
				ctx := t.Context()
				// CONTROL, before anything is held: the drop's own statement gets both rows.
				for _, id := range []uuid.UUID{a, b} {
					if err := f.dropLock(t, id); err != nil {
						t.Fatalf("CONTROL: the drop's lock statement for %s failed with nothing held: %v", id, err)
					}
				}
				s1 := f.beginLockSession(t, a)
				got, err := s1.lock(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if !got.Valid || got.Int64 != ha.Incarnation {
					t.Fatalf("returned %+v, want A's incarnation %d read from admin.tenants", got, ha.Incarnation)
				}
				// A held: the drop's statement cannot take it. B untouched: it can.
				if err := f.dropLock(t, b); err != nil {
					t.Errorf("B's row is locked by a session in A's context: %v", err)
				}
				if err := f.dropLock(t, a); !f.isLockError(err) {
					t.Errorf("A's row is not locked by the function: the drop's statement returned %v, want the lock error", err)
				}
			})

			t.Run("no context", func(t *testing.T) {
				s1 := f.beginLockSession(t, uuid.Nil)
				got, err := s1.lock(t.Context())
				if err == nil {
					t.Fatalf("with no tenant context the call returned %+v and no error", got)
				}
				want := "cleat.tenant_id is not set"
				if dialect == plugin.DialectMSSQL {
					want = "no tenant context"
				}
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want one containing %q (the refusal, not some other failure)", err, want)
				}
				// Nothing was locked: a second session gets both rows.
				_ = s1.tx.Rollback()
				for _, id := range []uuid.UUID{a, b} {
					if err := f.dropLock(t, id); err != nil {
						t.Errorf("after the refused call %s is still locked: %v", id, err)
					}
				}
			})

			t.Run("no row", func(t *testing.T) {
				// A context naming a tenant that was never inserted: the same branch as a deleted row, with no
				// foreign keys to unwind.
				s1 := f.beginLockSession(t, uuid.New())
				got, err := s1.lock(t.Context())
				if err != nil || got.Valid {
					t.Fatalf("a context with no tenant row returned %+v, %v, want NULL and no error", got, err)
				}
			})

			if dialect == plugin.DialectMSSQL {
				t.Run("outside a transaction", func(t *testing.T) {
					// Under autocommit the lock would be released as the EXEC ends, so the caller would hold an
					// incarnation it believes is locked. The procedure refuses instead.
					ctx := t.Context()
					conn, err := f.runtime.Conn(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer discard(conn)
					if _, err := conn.ExecContext(ctx, "EXEC sp_set_session_context @key=N'tenant_id', @value=N'"+a.String()+"'"); err != nil {
						t.Fatal(err)
					}
					var n sql.NullInt64
					err = conn.QueryRowContext(ctx, "DECLARE @i BIGINT; EXEC admin.lock_tenant_incarnation @incarnation = @i OUTPUT; SELECT @i").Scan(&n)
					if err == nil || !hasDropMSSQLError(err, 50052) {
						t.Fatalf("outside a transaction the call returned %+v, %v, want error 50052", n, err)
					}
				})
			}
		})
	}
}
