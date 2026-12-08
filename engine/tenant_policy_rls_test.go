package engine

import (
	"context"
	"os"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// TestATenantPolicyIsIsolatedByTheStorePolicy is (f), the cross-tenant
// known-positive, on the two dialects where D1 grants multi-tenancy.
//
// MySQL is single-tenant (tiers.yaml D1; the unique key
// uq_tenants_mysql_is_single_tenant_only_see_tiers_yaml_d1 on tenants(singleton)
// refuses a second tenant outright), so there is no isolation question there
// and no MySQL arm.
//
// The evidence is in two parts, and neither works alone:
//
//   - tenant B's policy WRITE does not change what tenant A reads, and B reads
//     its own values rather than A's;
//   - a query that names NO tenant_id sees exactly one row, and sees both when
//     the policy is disabled -- so the policy, not the query's own predicate,
//     is what hides B's row. A filtering predicate that happened to be there
//     would make the first part pass on its own.
func TestATenantPolicyIsIsolatedByTheStorePolicy(t *testing.T) {
	const (
		tenantA = "dddddddd-0000-0000-0000-00000000000d"
		tenantB = "eeeeeeee-0000-0000-0000-00000000000e"
	)

	t.Run("postgres", func(t *testing.T) {
		owner := testutil.TestDB(t, testutil.DialectPostgres)
		testutil.SetupFullSchema(t, owner, testutil.DialectPostgres)
		defer owner.Close()
		ctx := context.Background()

		applyAppRoleMigration(t, owner)
		appDB := appRoleDB(t, owner)

		resetSettingsFixture(t, owner, tenantA, tenantB)
		for _, id := range []string{tenantA, tenantB} {
			if _, err := owner.Exec(
				`INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES ($1, $2, $2)`,
				id, "policy-rls-"+id[:8]); err != nil {
				t.Fatalf("seeding tenant %s: %v", id, err)
			}
		}
		if _, err := owner.Exec(`
			INSERT INTO tenant_settings (tenant_id, audit_read_logging, retention_events_days)
			VALUES ($1, 'all', 30), ($2, 'writes_only', 7)`,
			tenantA, tenantB); err != nil {
			t.Fatalf("seeding policy rows: %v", err)
		}

		storeA := NewPostgresStore(appDB).WithTenant(tenantA)
		storeB := NewPostgresStore(appDB).WithTenant(tenantB)

		gotA, err := storeA.GetTenantPolicy(ctx)
		if err != nil {
			t.Fatalf("tenant A read: %v", err)
		}
		gotB, err := storeB.GetTenantPolicy(ctx)
		if err != nil {
			t.Fatalf("tenant B read: %v", err)
		}
		wantA := TenantPolicy{ReadLogging: ReadLoggingAll, RetentionEvents: RetentionWindow{Days: 30}}
		wantB := TenantPolicy{ReadLogging: ReadLoggingWritesOnly, RetentionEvents: RetentionWindow{Days: 7}}
		if gotA != wantA || gotB != wantB {
			t.Fatalf("A read %+v (want %+v), B read %+v (want %+v)", gotA, wantA, gotB, wantB)
		}

		// B writes; A must not move.
		_, revB, err := storeB.ReadTenantPolicyForUpdate(ctx)
		if err != nil {
			t.Fatalf("tenant B read for update: %v", err)
		}
		if err := storeB.WriteTenantPolicy(ctx,
			TenantPolicy{ReadLogging: ReadLoggingAll, RetentionEvents: RetentionWindow{Forever: true}}, revB); err != nil {
			t.Fatalf("tenant B write: %v", err)
		}
		if got, err := storeA.GetTenantPolicy(ctx); err != nil || got != wantA {
			t.Fatalf("after B's write, A read %+v (err %v), want %+v", got, err, wantA)
		}

		// The policy-only observation: no tenant_id in the query text.
		countVisible := func(t *testing.T, tenantID string) int {
			t.Helper()
			tx, err := appDB.Begin()
			if err != nil {
				t.Fatalf("begin as cleat_app: %v", err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.Exec(`SELECT set_config('cleat.tenant_id', $1, true)`, tenantID); err != nil {
				t.Fatalf("setting the RLS tenant context: %v", err)
			}
			var n int
			if err := tx.QueryRow(`SELECT count(*) FROM tenant_settings`).Scan(&n); err != nil {
				t.Fatalf("counting settings rows as cleat_app: %v", err)
			}
			return n
		}
		if n := countVisible(t, tenantA); n != 1 {
			t.Fatalf("tenant A sees %d settings rows, want exactly 1 (its own)", n)
		}

		// Break the layer and watch: widen the policy and the same query sees both.
		if _, err := owner.Exec(`DROP POLICY tenant_isolation_settings ON tenant_settings`); err != nil {
			t.Fatalf("widening the policy: %v", err)
		}
		if _, err := owner.Exec(
			`CREATE POLICY tenant_isolation_settings ON tenant_settings FOR ALL USING (true)`); err != nil {
			t.Fatalf("widening the policy: %v", err)
		}
		unfiltered := countVisible(t, tenantA)
		if _, err := owner.Exec(`DROP POLICY tenant_isolation_settings ON tenant_settings`); err != nil {
			t.Fatalf("restoring the policy: %v -- LEAVING THE TABLE WIDE OPEN, recreate the test database", err)
		}
		if _, err := owner.Exec(`
			CREATE POLICY tenant_isolation_settings ON tenant_settings
				FOR ALL USING (tenant_id = cleat.assert_tenant_set())`); err != nil {
			t.Fatalf("restoring the policy: %v -- LEAVING THE TABLE UNPROTECTED, recreate the test database", err)
		}
		if unfiltered < 2 {
			t.Fatalf("with tenant_isolation_settings widened to USING (true), tenant A still saw %d row(s); "+
				"the count above proved nothing about the policy", unfiltered)
		}
	})

	t.Run("mssql", func(t *testing.T) {
		ctx := context.Background()
		// testutil.TestDB owns the skip decision (it is the helper the skip
		// guard recognises); the factory needs the DSN as well, which is the
		// same variable TestDB just read.
		adminDB := testutil.TestDB(t, testutil.DialectMSSQL)
		t.Cleanup(func() { adminDB.Close() })
		testutil.SetupMSSQLFullSchema(t, adminDB)
		dsn := os.Getenv("CLEAT_TEST_MSSQL")
		if dsn == "" {
			t.Fatalf("TestDB returned a SQL Server handle but CLEAT_TEST_MSSQL is empty")
		}
		admin := testutil.MSSQLAdminDB(t, adminDB)

		for _, id := range []string{tenantA, tenantB} {
			if _, err := admin.ExecContext(ctx,
				`DELETE FROM dbo.tenant_settings WHERE tenant_id = @p1`, id); err != nil {
				t.Fatalf("clearing settings for %s: %v", id, err)
			}
			if _, err := admin.ExecContext(ctx,
				`DELETE FROM admin.tenants WHERE tenant_id = @p1`, id); err != nil {
				t.Fatalf("clearing tenant %s: %v", id, err)
			}
		}
		for i, id := range []string{tenantA, tenantB} {
			if _, err := admin.ExecContext(ctx,
				`INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES (@p1, @p2, @p2)`,
				id, "policy-mssql-"+string(rune('a'+i))); err != nil {
				t.Fatalf("seeding tenant %s: %v", id, err)
			}
		}
		if _, err := admin.ExecContext(ctx, `
			INSERT INTO dbo.tenant_settings (tenant_id, audit_read_logging, retention_events_days)
			VALUES (@p1, N'all', 30), (@p2, N'writes_only', 7)`, tenantA, tenantB); err != nil {
			t.Fatalf("seeding policy rows: %v", err)
		}

		factory := NewMSSQLStoreFactory(dsn)
		defer factory.Close()
		storeA, closerA, err := factory.OpenStore(ctx, tenantA)
		if err != nil {
			t.Fatalf("OpenStore(A): %v", err)
		}
		defer closerA.Close()
		storeB, closerB, err := factory.OpenStore(ctx, tenantB)
		if err != nil {
			t.Fatalf("OpenStore(B): %v", err)
		}
		defer closerB.Close()

		readerA, ok := storeA.(TenantPolicyReader)
		if !ok {
			t.Fatalf("the SQL Server store no longer implements TenantPolicyReader")
		}
		readerB := storeB.(TenantPolicyReader)
		writerB := storeB.(TenantPolicyWriter)

		wantA := TenantPolicy{ReadLogging: ReadLoggingAll, RetentionEvents: RetentionWindow{Days: 30}}
		wantB := TenantPolicy{ReadLogging: ReadLoggingWritesOnly, RetentionEvents: RetentionWindow{Days: 7}}
		gotA, err := readerA.GetTenantPolicy(ctx)
		if err != nil {
			t.Fatalf("tenant A read: %v", err)
		}
		gotB, err := readerB.GetTenantPolicy(ctx)
		if err != nil {
			t.Fatalf("tenant B read: %v", err)
		}
		if gotA != wantA || gotB != wantB {
			t.Fatalf("A read %+v (want %+v), B read %+v (want %+v)", gotA, wantA, gotB, wantB)
		}

		_, revB, err := writerB.ReadTenantPolicyForUpdate(ctx)
		if err != nil {
			t.Fatalf("tenant B read for update: %v", err)
		}
		if err := writerB.WriteTenantPolicy(ctx,
			TenantPolicy{ReadLogging: ReadLoggingAll, RetentionEvents: RetentionWindow{Forever: true}}, revB); err != nil {
			t.Fatalf("tenant B write: %v", err)
		}
		if got, err := readerA.GetTenantPolicy(ctx); err != nil || got != wantA {
			t.Fatalf("after B's write, A read %+v (err %v), want %+v", got, err, wantA)
		}

		poolA, err := tenantPoolDB(ctx, factory, tenantA)
		if err != nil {
			t.Fatalf("getOrCreateTenantPool(A): %v", err)
		}
		var enabled bool
		if err := adminDB.QueryRowContext(ctx,
			`SELECT is_enabled FROM sys.security_policies WHERE name = N'TenantFilter_Settings'`,
		).Scan(&enabled); err != nil {
			t.Fatalf("looking up TenantFilter_Settings: %v", err)
		}
		if !enabled {
			t.Fatal("TenantFilter_Settings exists but is disabled, so it filters nothing")
		}
		countVisible := func(t *testing.T) int {
			t.Helper()
			var n int
			// No tenant_id in the query text: the policy is the only layer.
			if err := poolA.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.tenant_settings`).Scan(&n); err != nil {
				t.Fatalf("counting settings rows on tenant A's pool: %v", err)
			}
			return n
		}
		if n := countVisible(t); n != 1 {
			t.Fatalf("tenant A sees %d settings rows, want exactly 1 (its own)", n)
		}
		if _, err := adminDB.ExecContext(ctx,
			`ALTER SECURITY POLICY dbo.TenantFilter_Settings WITH (STATE = OFF)`); err != nil {
			t.Fatalf("disabling the policy for the negative control: %v", err)
		}
		unfiltered := countVisible(t)
		if _, err := adminDB.ExecContext(ctx,
			`ALTER SECURITY POLICY dbo.TenantFilter_Settings WITH (STATE = ON)`); err != nil {
			t.Fatalf("re-enabling the policy: %v -- LEAVING dbo.tenant_settings UNPROTECTED, recreate the test database", err)
		}
		if unfiltered < 2 {
			t.Fatalf("with TenantFilter_Settings disabled, tenant A's pool still saw only %d row(s); "+
				"the count above proved nothing about the policy", unfiltered)
		}
	})
}
