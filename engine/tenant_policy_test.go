package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

// The tenant policy's storage tests: round trip, the two directions of
// independence from the execution limits, the revision guard, the upgrade
// default, and the table's CHECKs.
//
// Every test name contains "TenantPolicy" so one stable selector covers the
// set. Each per-dialect test is a registeredBackends test: it runs on
// PostgreSQL locally and on MySQL and SQL Server in CI, and skips (inside the
// backend's Setup) only when that dialect's DSN is absent.

// policyWriterReader asserts the two capabilities and returns them, so a store
// that stopped implementing one is a named failure rather than a panic.
func policyWriterReader(t *testing.T, store WorkflowStore) (TenantPolicyWriter, TenantPolicyReader) {
	t.Helper()
	w, ok := store.(TenantPolicyWriter)
	if !ok {
		t.Fatalf("%T does not implement TenantPolicyWriter: a tenant on this store cannot set a policy", store)
	}
	r, ok := store.(TenantPolicyReader)
	if !ok {
		t.Fatalf("%T does not implement TenantPolicyReader: a tenant on this store silently resolves to no policy", store)
	}
	return w, r
}

// TestATenantPolicyRoundTripsOnEveryStore is (a). It reads back every value:
// both levels, each arm unset, a number of days, and forever, and finally a
// write that clears everything again.
//
// Known-positive: on the tree before this slice only PostgresStore had a
// policy writer, so the MySQL and SQL Server arms failed on the capability
// assertion. The PR body records that as the writer-removal mutant.
func TestATenantPolicyRoundTripsOnEveryStore(t *testing.T) {
	for _, b := range registeredBackends {
		b := b
		t.Run(b.Name(), func(t *testing.T) {
			store, teardown := b.Setup(t)
			defer teardown()
			ctx := context.Background()
			clearTenantSettingsRow(t, store, ctx)

			writer, reader := policyWriterReader(t, store)

			_, rev, err := writer.ReadTenantPolicyForUpdate(ctx)
			if err != nil {
				t.Fatalf("initial read: %v", err)
			}
			if rev.Existed {
				t.Fatalf("expected no row to start from, got one")
			}

			want := TenantPolicy{
				ReadLogging:         ReadLoggingAll,
				RetentionEvents:     RetentionWindow{Days: 30},
				RetentionCompleted:  RetentionWindow{Forever: true},
				RetentionDeadLetter: RetentionWindow{},
			}
			if err := writer.WriteTenantPolicy(ctx, want, rev); err != nil {
				t.Fatalf("first write: %v", err)
			}
			got, err := reader.GetTenantPolicy(ctx)
			if err != nil {
				t.Fatalf("read back: %v", err)
			}
			if got != want {
				t.Fatalf("round trip = %+v, want %+v", got, want)
			}

			// A second write through the revision the first left behind, with
			// every arm in a different combination.
			_, rev2, err := writer.ReadTenantPolicyForUpdate(ctx)
			if err != nil {
				t.Fatalf("second read: %v", err)
			}
			if !rev2.Existed {
				t.Fatalf("expected the row written above to exist")
			}
			want2 := TenantPolicy{
				ReadLogging:         ReadLoggingWritesOnly,
				RetentionEvents:     RetentionWindow{Forever: true},
				RetentionCompleted:  RetentionWindow{Days: 7},
				RetentionDeadLetter: RetentionWindow{Days: 365},
			}
			if err := writer.WriteTenantPolicy(ctx, want2, rev2); err != nil {
				t.Fatalf("second write: %v", err)
			}
			if got, err := reader.GetTenantPolicy(ctx); err != nil {
				t.Fatalf("read back after second write: %v", err)
			} else if got != want2 {
				t.Fatalf("second round trip = %+v, want %+v", got, want2)
			}

			// Clearing back to the zero value must store NULL/false, not zeros
			// that the positive CHECKs would refuse.
			_, rev3, err := writer.ReadTenantPolicyForUpdate(ctx)
			if err != nil {
				t.Fatalf("third read: %v", err)
			}
			if err := writer.WriteTenantPolicy(ctx, TenantPolicy{}, rev3); err != nil {
				t.Fatalf("clearing write: %v", err)
			}
			if got, err := reader.GetTenantPolicy(ctx); err != nil {
				t.Fatalf("read back after clearing: %v", err)
			} else if got != (TenantPolicy{}) {
				t.Fatalf("after clearing, read = %+v, want the zero value", got)
			}
		})
	}
}

// TestATenantPolicyWriteLeavesTheExecutionLimitsAlone is (b) direction 1: a
// policy write names only the policy columns. The limits row is seeded by raw
// SQL because only PostgresStore has a limits WRITER; the policy writer is the
// code under test on all three dialects.
func TestATenantPolicyWriteLeavesTheExecutionLimitsAlone(t *testing.T) {
	for _, b := range registeredBackends {
		b := b
		t.Run(b.Name(), func(t *testing.T) {
			store, teardown := b.Setup(t)
			defer teardown()
			ctx := context.Background()
			clearTenantSettingsRow(t, store, ctx)
			seedTenantLimitsRow(t, store, ctx)

			writer, _ := policyWriterReader(t, store)
			limits, ok := store.(TenantSettingsReader)
			if !ok {
				t.Fatalf("%T does not implement TenantSettingsReader", store)
			}

			_, rev, err := writer.ReadTenantPolicyForUpdate(ctx)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if !rev.Existed {
				t.Fatalf("the seeded limits row did not exist")
			}
			if err := writer.WriteTenantPolicy(ctx,
				TenantPolicy{ReadLogging: ReadLoggingAll, RetentionEvents: RetentionWindow{Days: 30}}, rev); err != nil {
				t.Fatalf("policy write: %v", err)
			}

			got, err := limits.GetTenantSettings(ctx)
			if err != nil {
				t.Fatalf("reading the limits after a policy write: %v", err)
			}
			if got.WasmWallClockCeiling != 5*time.Second || got.HostRetryBudget != 9*time.Second {
				t.Errorf("the policy write changed the execution limits: got %+v, want "+
					"wall clock 5s and retry budget 9s", got)
			}
			if got.WasmInstanceTimeout != 0 || got.MaxWorkflowDuration != 0 {
				t.Errorf("the policy write invented a limit: got %+v", got)
			}
		})
	}
}

// TestALimitsWriteLeavesTheTenantPolicyAlone is (b) direction 2.
//
// postgresOnly BY NECESSITY, not by convenience: WriteTenantSettings exists on
// PostgresStore alone (engine/store_tenant_settings_write.go), so there is no
// limits writer on MySQL or SQL Server to write through. The MySQL/SQL Server
// policy writer is still exercised by direction 1 above; this direction has no
// counterpart there and the PR must not imply one.
func TestALimitsWriteLeavesTheTenantPolicyAlone(t *testing.T) {
	store, teardown := postgresOnly(t)
	defer teardown()
	ctx := context.Background()
	clearTenantSettingsRow(t, store, ctx)

	want := TenantPolicy{
		ReadLogging:         ReadLoggingWritesOnly,
		RetentionEvents:     RetentionWindow{Days: 14},
		RetentionCompleted:  RetentionWindow{Forever: true},
		RetentionDeadLetter: RetentionWindow{Days: 90},
	}
	_, rev, err := store.ReadTenantPolicyForUpdate(ctx)
	if err != nil {
		t.Fatalf("policy read: %v", err)
	}
	if err := store.WriteTenantPolicy(ctx, want, rev); err != nil {
		t.Fatalf("policy write: %v", err)
	}

	_, limitsRev, err := store.ReadTenantSettingsForUpdate(ctx)
	if err != nil {
		t.Fatalf("limits read: %v", err)
	}
	if err := store.WriteTenantSettings(ctx,
		TenantSettings{WasmWallClockCeiling: 30 * time.Second, HostRetryBudget: 5 * time.Second}, limitsRev); err != nil {
		t.Fatalf("limits write: %v", err)
	}

	got, err := store.GetTenantPolicy(ctx)
	if err != nil {
		t.Fatalf("policy read after a limits write: %v", err)
	}
	if got != want {
		t.Fatalf("a limits write changed the policy: got %+v, want %+v", got, want)
	}
}

// TestAStaleTenantPolicyWriteIsRefused is (c), the stale case: a write
// presenting a revision from before another write must be refused rather than
// applied.
func TestAStaleTenantPolicyWriteIsRefused(t *testing.T) {
	for _, b := range registeredBackends {
		b := b
		t.Run(b.Name(), func(t *testing.T) {
			store, teardown := b.Setup(t)
			defer teardown()
			ctx := context.Background()
			clearTenantSettingsRow(t, store, ctx)
			writer, _ := policyWriterReader(t, store)

			_, rev0, err := writer.ReadTenantPolicyForUpdate(ctx)
			if err != nil {
				t.Fatalf("initial read: %v", err)
			}
			if err := writer.WriteTenantPolicy(ctx,
				TenantPolicy{ReadLogging: ReadLoggingAll}, rev0); err != nil {
				t.Fatalf("first write: %v", err)
			}

			_, aRev, err := writer.ReadTenantPolicyForUpdate(ctx)
			if err != nil {
				t.Fatalf("A read: %v", err)
			}
			_, bRev, err := writer.ReadTenantPolicyForUpdate(ctx)
			if err != nil {
				t.Fatalf("B read: %v", err)
			}
			if err := writer.WriteTenantPolicy(ctx,
				TenantPolicy{ReadLogging: ReadLoggingWritesOnly}, bRev); err != nil {
				t.Fatalf("B write: %v", err)
			}

			err = writer.WriteTenantPolicy(ctx,
				TenantPolicy{RetentionEvents: RetentionWindow{Days: 3}}, aRev)
			if !errors.Is(err, ErrTenantSettingsConflict) {
				t.Fatalf("A's stale write returned %v, want ErrTenantSettingsConflict.\n\n"+
					"Without this the write is last-write-wins and loses B's decision in silence.", err)
			}
		})
	}
}

// TestAFirstTenantPolicyWriteRacedByAnotherIsRefused is (c), the race case: a
// caller that read "there was no row" and writes after another caller created
// one must be told, not merged.
func TestAFirstTenantPolicyWriteRacedByAnotherIsRefused(t *testing.T) {
	for _, b := range registeredBackends {
		b := b
		t.Run(b.Name(), func(t *testing.T) {
			store, teardown := b.Setup(t)
			defer teardown()
			ctx := context.Background()
			clearTenantSettingsRow(t, store, ctx)
			writer, _ := policyWriterReader(t, store)

			_, rev0, err := writer.ReadTenantPolicyForUpdate(ctx)
			if err != nil {
				t.Fatalf("initial read: %v", err)
			}
			if rev0.Existed {
				t.Fatalf("expected no row to start from")
			}
			// The other writer wins the race with the same "no row" revision.
			if err := writer.WriteTenantPolicy(ctx,
				TenantPolicy{ReadLogging: ReadLoggingAll}, rev0); err != nil {
				t.Fatalf("the winning first write: %v", err)
			}
			// The loser now writes with the revision it read before that.
			err = writer.WriteTenantPolicy(ctx,
				TenantPolicy{ReadLogging: ReadLoggingWritesOnly}, rev0)
			if !errors.Is(err, ErrTenantSettingsConflict) {
				t.Fatalf("the raced first write returned %v, want ErrTenantSettingsConflict", err)
			}
		})
	}
}

// TestATenantWithNoTenantPolicyWrittenReadsTheZeroValue is (e): a row written
// by the limits path -- which names no policy column -- reads the zero policy.
// This is the upgrade case, and it is what the column-default mutant turns red:
// a live DEFAULT of 'writes_only' on audit_read_logging would make the read
// return a value nobody wrote.
func TestATenantWithNoTenantPolicyWrittenReadsTheZeroValue(t *testing.T) {
	for _, b := range registeredBackends {
		b := b
		t.Run(b.Name(), func(t *testing.T) {
			store, teardown := b.Setup(t)
			defer teardown()
			ctx := context.Background()
			clearTenantSettingsRow(t, store, ctx)
			seedTenantLimitsRow(t, store, ctx)

			reader, ok := store.(TenantPolicyReader)
			if !ok {
				t.Fatalf("%T does not implement TenantPolicyReader", store)
			}
			limits, ok := store.(TenantSettingsReader)
			if !ok {
				t.Fatalf("%T does not implement TenantSettingsReader", store)
			}

			got, err := reader.GetTenantPolicy(ctx)
			if err != nil {
				t.Fatalf("reading a policy nobody wrote: %v", err)
			}
			if got != (TenantPolicy{}) {
				t.Fatalf("a tenant with no policy got %+v, want the zero value.\n\n"+
					"An upgrade must change nothing: no value written is 'all' with no retention "+
					"override, resolved by S4/S6, not whatever a column default invents here.", got)
			}
			// Prove the row is real and the policy read did not confuse columns.
			if l, err := limits.GetTenantSettings(ctx); err != nil {
				t.Fatalf("reading the seeded limits: %v", err)
			} else if l.WasmWallClockCeiling != 5*time.Second {
				t.Fatalf("the seeded limits row read back %+v, want a 5s wall clock ceiling", l)
			}
		})
	}
}

// TestTheTenantPolicyChecksRefuseImpossibleValues is (d). It writes raw SQL, so
// the table is the layer under test: a Go-side guard in the writer could not
// make these pass.
//
// Every case asserts the CONSTRAINT NAME in the error text, not merely that an
// error occurred -- a different constraint failing would otherwise read as a
// pass, and SQL Server's error 547 is shared by every FK and CHECK.
func TestTheTenantPolicyChecksRefuseImpossibleValues(t *testing.T) {
	for _, b := range registeredBackends {
		b := b
		t.Run(b.Name(), func(t *testing.T) {
			store, teardown := b.Setup(t)
			defer teardown()
			ctx := context.Background()
			clearTenantSettingsRow(t, store, ctx)

			bounds := tenantPolicyBoundsTable(store)
			// Each case runs in its own rolled-back transaction, so a mutant
			// that lets one through cannot corrupt the next case.
			caseErr := func(raw string, args ...any) error {
				tx, done, err := tenantPolicyCaseTx(t, store, ctx)
				if err != nil {
					t.Fatalf("begin case transaction: %v", err)
				}
				defer done()
				_, execErr := tx.ExecContext(ctx, raw, args...)
				return execErr
			}

			tenant := tenantPolicyStoreTenantID(store)
			ph := func(n int) string { return tenantPolicyPlaceholder(t, store, n) }
			tsTable := tenantPolicySettingsTable(store)

			requireCheckViolation(t, caseErr(
				`INSERT INTO `+tsTable+` (tenant_id, audit_read_logging) VALUES (`+ph(1)+`, 'none')`,
				tenant), b.Name(), "ck_tenant_settings_audit_read_logging")

			requireCheckViolation(t, caseErr(
				`INSERT INTO `+tsTable+` (tenant_id, retention_events_days) VALUES (`+ph(1)+`, -1)`,
				tenant), b.Name(), "ck_tenant_settings_ret_events_days_positive")

			foreverTrue := "true"
			if b.Name() != "postgres" {
				foreverTrue = "1"
			}
			requireCheckViolation(t, caseErr(
				`INSERT INTO `+tsTable+` (tenant_id, retention_events_forever, retention_events_days)
				 VALUES (`+ph(1)+`, `+foreverTrue+`, 5)`, tenant), b.Name(),
				"ck_tenant_settings_ret_events_not_forever_and_days")

			requireCheckViolation(t, caseErr(
				`UPDATE `+bounds+` SET audit_read_floor = 'none'`), b.Name(),
				"ck_tenant_policy_bounds_read_floor")

			requireCheckViolation(t, caseErr(
				`UPDATE `+bounds+` SET retention_events_floor_days = 10, retention_events_ceiling_days = 5`),
				b.Name(), "ck_tenant_policy_bounds_events_floor_le_ceiling")

			// A second row. PostgreSQL's key is boolean, so 0 there is a TYPE
			// error rather than a CHECK violation and would fail for the wrong
			// reason; false is the value its CHECK refuses.
			secondID := "0"
			if b.Name() == "postgres" {
				secondID = "false"
			}
			requireCheckViolation(t, caseErr(
				`INSERT INTO `+bounds+` (id) VALUES (`+secondID+`)`), b.Name(),
				"ck_tenant_policy_bounds_single_row")
		})
	}
}

// tenantPolicyCaseTx begins a transaction for one raw-SQL case. On SQL Server
// it is beginTxWithContext, so the tenant_settings block predicate sees a
// matching session context; the transaction is always rolled back.
func tenantPolicyCaseTx(t *testing.T, store WorkflowStore, ctx context.Context) (*sql.Tx, func(), error) {
	t.Helper()
	var (
		tx  *sql.Tx
		err error
	)
	switch s := store.(type) {
	case *PostgresStore:
		tx, err = s.db.BeginTx(ctx, nil)
	case *MySQLStore:
		tx, err = s.db.BeginTx(ctx, nil)
	case *MSSQLStore:
		tx, err = s.beginTxWithContext(ctx)
	default:
		t.Fatalf("tenantPolicyCaseTx: %T is not a dialect store", store)
	}
	if err != nil {
		return nil, func() {}, err
	}
	return tx, func() { _ = tx.Rollback() }, nil
}

func tenantPolicyStoreTenantID(store WorkflowStore) string {
	switch s := store.(type) {
	case *PostgresStore:
		return s.tenantID
	case *MySQLStore:
		return s.tenantID
	case *MSSQLStore:
		return s.tenantID
	}
	return ""
}

func tenantPolicySettingsTable(store WorkflowStore) string {
	if _, ok := store.(*MSSQLStore); ok {
		return "dbo.tenant_settings"
	}
	return "tenant_settings"
}

func tenantPolicyPlaceholder(t *testing.T, store WorkflowStore, n int) string {
	t.Helper()
	switch store.(type) {
	case *PostgresStore:
		return fmt.Sprintf("$%d", n)
	case *MySQLStore:
		return "?"
	case *MSSQLStore:
		return fmt.Sprintf("@p%d", n)
	}
	t.Fatalf("tenantPolicyPlaceholder: unknown store %T", store)
	return ""
}
