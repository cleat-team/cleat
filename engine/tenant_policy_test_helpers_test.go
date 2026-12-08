package engine

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

// Helpers shared by the tenant-policy tests. They live in one file so a test
// can reach its dialect's handle without repeating the type switch, and so a
// new dialect store is a compile error here rather than a silent skip.

// tenantPolicyStoreDB returns the *sql.DB behind a store, for the raw-SQL
// assertions (the CHECK tests, the bounds row count) that must not go through
// the code under test.
func tenantPolicyStoreDB(t *testing.T, store WorkflowStore) *sql.DB {
	t.Helper()
	switch s := store.(type) {
	case *PostgresStore:
		return s.db
	case *MySQLStore:
		return s.db
	case *MSSQLStore:
		return s.db
	}
	t.Fatalf("tenantPolicyStoreDB: %T is not a dialect store", store)
	return nil
}

// tenantPolicyBoundsTable names the bounds table for a store: SQL Server needs
// its schema, the other two do not.
func tenantPolicyBoundsTable(store WorkflowStore) string {
	if _, ok := store.(*MSSQLStore); ok {
		return "dbo.tenant_policy_bounds"
	}
	return "tenant_policy_bounds"
}

// clearTenantSettingsRow removes the store's tenant's tenant_settings row, so a
// test that needs a known first-write state is not at the mercy of a row an
// earlier test left behind.
func clearTenantSettingsRow(t *testing.T, store WorkflowStore, ctx context.Context) {
	t.Helper()
	switch s := store.(type) {
	case *PostgresStore:
		if _, err := s.db.ExecContext(ctx, `DELETE FROM tenant_settings WHERE tenant_id = $1`, s.tenantID); err != nil {
			t.Fatalf("clearing tenant_settings: %v", err)
		}
	case *MySQLStore:
		if _, err := s.db.ExecContext(ctx, `DELETE FROM tenant_settings WHERE tenant_id = ?`, s.tenantID); err != nil {
			t.Fatalf("clearing tenant_settings: %v", err)
		}
	case *MSSQLStore:
		// Through a transaction: the FILTER predicate hides rows whose tenant
		// does not match SESSION_CONTEXT, and a plain pooled DELETE would clear
		// zero rows while reporting success.
		tx, err := s.beginTxWithContext(ctx)
		if err != nil {
			t.Fatalf("clearing tenant_settings: begin: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM dbo.tenant_settings WHERE tenant_id = @p1`, s.tenantID); err != nil {
			_ = tx.Rollback()
			t.Fatalf("clearing tenant_settings: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("clearing tenant_settings: commit: %v", err)
		}
	default:
		t.Fatalf("clearTenantSettingsRow: %T is not a dialect store", store)
	}
}

// seedTenantLimitsRow inserts a tenant_settings row carrying ONLY the two
// execution limits this test distinguishes, by raw SQL.
//
// Raw SQL because on MySQL and SQL Server there is no limits writer:
// WriteTenantSettings exists on PostgresStore alone. On SQL Server it runs
// through beginTxWithContext so the AFTER INSERT block predicate sees a
// matching SESSION_CONTEXT (cleat#2205), and the transaction is committed and
// closed before this returns -- an uncommitted INSERT would be invisible to
// the store's own pooled connection and its lock would block the policy write.
func seedTenantLimitsRow(t *testing.T, store WorkflowStore, ctx context.Context) {
	t.Helper()
	switch s := store.(type) {
	case *PostgresStore:
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO tenant_settings (tenant_id, wasm_wall_clock_ceiling_ms, host_retry_budget_ms)
			 VALUES ($1, 5000, 9000)`, s.tenantID); err != nil {
			t.Fatalf("seeding the limits row: %v", err)
		}
	case *MySQLStore:
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO tenant_settings (tenant_id, wasm_wall_clock_ceiling_ms, host_retry_budget_ms)
			 VALUES (?, 5000, 9000)`, s.tenantID); err != nil {
			t.Fatalf("seeding the limits row: %v", err)
		}
	case *MSSQLStore:
		tx, err := s.beginTxWithContext(ctx)
		if err != nil {
			t.Fatalf("seeding the limits row: begin: %v", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO dbo.tenant_settings (tenant_id, wasm_wall_clock_ceiling_ms, host_retry_budget_ms)
			 VALUES (@p1, 5000, 9000)`, s.tenantID); err != nil {
			_ = tx.Rollback()
			t.Fatalf("seeding the limits row: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("seeding the limits row: commit: %v", err)
		}
	default:
		t.Fatalf("seedTenantLimitsRow: %T is not a dialect store", store)
	}
}

// requireCheckViolation asserts that err is the refusal of the named CHECK
// constraint, not merely "an error". A different constraint failing would
// otherwise read as a pass, and on SQL Server 547 is shared by every FOREIGN
// KEY and CHECK, so the name is what discriminates.
func requireCheckViolation(t *testing.T, err error, dialect, name string) {
	t.Helper()
	if err == nil {
		t.Fatalf("the statement was accepted; CHECK %s did not fire", name)
	}
	if !strings.Contains(err.Error(), name) {
		t.Fatalf("error does not name constraint %s: %v", name, err)
	}
	switch dialect {
	case "postgres":
		if got := sqlState(err); got != "23514" {
			t.Fatalf("SQLSTATE = %q, want 23514 (check_violation); error: %v", got, err)
		}
	case "mysql":
		var me *mysql.MySQLError
		if !errors.As(err, &me) || me.Number != mysqlCheckConstraintViolated {
			t.Fatalf("error is not MySQL %d (check constraint violated): %v", mysqlCheckConstraintViolated, err)
		}
	case "mssql":
		if !hasNumber(err, mssqlErrForeignKeyRef) {
			t.Fatalf("error is not SQL Server %d (constraint conflict): %v", mssqlErrForeignKeyRef, err)
		}
	default:
		t.Fatalf("requireCheckViolation: unknown dialect %q", dialect)
	}
}

// policyBoundsWantUnset is the migrated bounds row: writes_only on the read
// floor and no retention bound on any arm. It is the shape the seed test
// asserts and the shape an upgrade leaves.
var policyBoundsWantUnset = TenantPolicyBounds{ReadFloor: ReadLoggingWritesOnly}
