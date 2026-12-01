package engine

import (
	"context"
	"database/sql"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4552, found in review of the first two pushes. On SQL Server the tenant filter is `tenant_id = SESSION_CONTEXT('tenant_id')` with no exemption for a privileged login
// (migrations/mssql/011 measured that sa sees 0 rows without it), and a migration runs with no tenant context, so a backfill that is a plain UPDATE matches NOTHING there. The
// test that was written for it passed, because the harness holds the cross-tenant ('admin') form for the length of a test and its pool sees every row.
//
// This test is therefore built the other way round: the schema is set up inside a subtest, so the harness restores the plain form when that subtest ends; the runs are seeded
// through a tenant-scoped store, which is how production reaches the database; and migration 022 is then applied from a FRESH connection that has no session context, which is a
// migration run. Preconditions are checked and reported as UNMEASURED rather than assumed: the form is plain, that connection is not a cleat_admin member, and it sees none of the
// seeded rows. Each application gets its own connection because the driver resets session state when a pooled connection is reused.
func TestTheSQLServerBackfillReachesRowsFromASessionWithNoTenantContext(t *testing.T) {
	var b MSSQLBackend
	if !b.Enabled() {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping SQL Server tests")
	}
	ctx := context.Background()

	var dbName string
	t.Run("schema", func(t *testing.T) {
		db := testutil.MSSQLTestDB(t)
		testutil.SetupMSSQLFullSchema(t, db)
		applyMSSQLProcedures(t, db)
		testutil.CleanupMSSQLTestData(t, db) // takes the cross-tenant form for this subtest only
		if err := db.QueryRowContext(ctx, "SELECT DB_NAME()").Scan(&dbName); err != nil {
			t.Fatalf("PRECONDITION FAILED: DB_NAME(): %v", err)
		}
	})
	t.Cleanup(func() { testutil.CleanupMSSQLTestData(t, testutil.MSSQLTestDB(t)) })

	store := openMSSQLTenantStore(t, DefaultTenantUUID)
	withState := newIntentWorkflow(t, ctx, store, "bf-sqlsrv-state")
	wf, err := claimSpecific(t, ctx, store, withState, "w-bf-sqlsrv")
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: claim: %v", err)
	}
	if err := store.PublishQueryState(ctx, withState, "w-bf-sqlsrv", wf.Generation, map[string]string{"status": "in_review"}); err != nil {
		t.Fatalf("PRECONDITION FAILED: publish: %v", err)
	}
	empty := newIntentWorkflow(t, ctx, store, "bf-sqlsrv-empty") // never publishes anything
	if _, err := store.db.ExecContext(ctx, "UPDATE workflow_instances SET query_state_version = 0"); err != nil {
		t.Fatalf("PRECONDITION FAILED: zero the versions: %v", err)
	}

	u, err := url.Parse(os.Getenv("CLEAT_TEST_MSSQL"))
	if err != nil || u.Host == "" {
		t.Fatalf("PRECONDITION FAILED: CLEAT_TEST_MSSQL is not a sqlserver:// URL: %v", err)
	}
	q := u.Query()
	q.Set("database", dbName)
	u.RawQuery = q.Encode()
	fresh := func() *sql.DB {
		raw, err := sql.Open("sqlserver", u.String())
		if err != nil {
			t.Fatalf("PRECONDITION FAILED: opening the no-context connection: %v", err)
		}
		raw.SetMaxOpenConns(1)
		t.Cleanup(func() { _ = raw.Close() })
		return raw
	}

	// What a migration run is, checked.
	var form string
	var member sql.NullInt64
	var seen int
	probe := fresh()
	if err := probe.QueryRowContext(ctx, "SELECT form FROM admin.rls_predicate_form").Scan(&form); err != nil {
		t.Fatalf("PRECONDITION FAILED: read the predicate form: %v", err)
	}
	_ = probe.QueryRowContext(ctx, "SELECT IS_ROLEMEMBER(N'cleat_admin')").Scan(&member)
	_ = probe.QueryRowContext(ctx, "SELECT COUNT(*) FROM workflow_instances").Scan(&seen)
	if form != "plain" || (member.Valid && member.Int64 == 1) || seen != 0 {
		t.Fatalf("UNMEASURED: the connection a migration would use reports predicate form %q, cleat_admin member %v, and sees %d workflow_instances rows; want form plain, not a member, 0 rows. "+
			"This is a failure of the check, not a finding about the migration: it would not be measuring a migration run.", form, member, seen)
	}
	var visible int
	if err := fresh().QueryRowContext(ctx, "EXEC sp_set_session_context N'tenant_id', '"+DefaultTenantUUID+"'; SELECT COUNT(*) FROM workflow_instances").Scan(&visible); err != nil || visible < 2 {
		t.Fatalf("UNMEASURED: with the default tenant's context only %d seeded workflow_instances rows are visible (err %v), want 2: the seed did not reach the table", visible, err)
	}

	src, err := fs.ReadFile(os.DirFS(filepath.Join("..", "migrations")), "mssql/022_query_state_carries_a_version.sql")
	if err != nil {
		t.Fatalf("read migration: %v", err)
	}
	apply := func() {
		t.Helper()
		raw := fresh()
		for _, batch := range splitOnGo(string(src)) {
			if _, err := raw.ExecContext(ctx, batch); err != nil {
				t.Fatalf("apply the migration: %v\nbatch:\n%s", err, batch)
			}
		}
	}
	apply()
	if got := versionOf(t, ctx, store, withState); got != 1 {
		t.Errorf("a run that holds state reads version %d after the backfill, applied from a session with no tenant context, want 1: the backfill reached nothing", got)
	}
	if got := versionOf(t, ctx, store, empty); got != 0 {
		t.Errorf("a run that holds no state reads version %d after the backfill, want 0", got)
	}

	if _, err := store.db.ExecContext(ctx, "UPDATE workflow_instances SET query_state_version = 7 WHERE id = "+quotedID("mssql", withState)); err != nil {
		t.Fatalf("PRECONDITION FAILED: move one version by hand: %v", err)
	}
	apply()
	if got := versionOf(t, ctx, store, withState); got != 7 {
		t.Errorf("a second application moved a run at version 7 to %d: the backfill must leave a run that is no longer at 0 alone", got)
	}
}
