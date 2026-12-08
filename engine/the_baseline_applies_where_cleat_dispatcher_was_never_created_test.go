package engine

import (
	"database/sql"
	"os"
	"testing"
)

// rolelessDSNVariable names a cluster on which nothing has created
// cleat_dispatcher. cleat#4683.
const rolelessDSNVariable = "CLEAT_TEST_POSTGRES_ROLELESS"

// TestTheMigrationSetAppliesWhereCleatDispatcherWasNeverCreated is the managed-
// PostgreSQL case TestTheMigrationSetAppliesWithoutASuperuser could not measure:
// that test passes in CI only because its cluster is shared with earlier tests
// that created cleat_dispatcher as a superuser, so the role it cannot create was
// already there (READ: bootstrapScratchDB creates the role, and the KNOWN LIMIT
// comment in that test says so; MEASURED 2026-12-01 that it passes on a cluster
// where the role exists). On a role-less cluster the old 001_schema.sql granted
// to a role that did not exist and (MEASURED 2026-12-01) stopped at `role "cleat_dispatcher" does not exist (42704)` (cleat#4683).
//
// It needs a cluster on which that role was never created, and nothing in a
// shared CI cluster provides one: any test that calls bootstrapScratchDB creates
// it. So it runs only where CLEAT_TEST_POSTGRES_ROLELESS names such a cluster, and
// is otherwise UNMEASURED. A manual recipe, on a new container:
//
//	docker run -d --name pg -e POSTGRES_PASSWORD=postgres -p 127.0.0.1::5432 postgres:16
//	CLEAT_TEST_POSTGRES_ROLELESS='postgres://postgres:postgres@127.0.0.1:<port>/postgres?sslmode=disable' \
//	  go test ./engine/ -run '^TestTheMigrationSetAppliesWhereCleatDispatcherWasNeverCreated$' -count=1
//
// A variable that is set and does not meet the precondition FAILS rather than
// skips: someone asked for this measurement, and a skip there is the false green
// this test exists to remove. The test never creates, alters or drops
// cleat_dispatcher.
func TestTheMigrationSetAppliesWhereCleatDispatcherWasNeverCreated(t *testing.T) {
	adminDSN := os.Getenv(rolelessDSNVariable)
	if adminDSN == "" {
		t.Skipf("UNMEASURED: %s is not set. This test measures whether the migration set applies as "+
			"a role that cannot create cleat_dispatcher, on a cluster where it was never created "+
			"(a new PostgreSQL container nothing has migrated); see the test's doc comment.",
			rolelessDSNVariable)
	}
	admin, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatalf("opening the admin connection: %v", err)
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		t.Fatalf("%s is set and its cluster at %s is unreachable: %v",
			rolelessDSNVariable, redactPostgresDSN(adminDSN), err)
	}

	roleCount := func() int {
		t.Helper()
		var n int
		if err := admin.QueryRow(`SELECT count(*) FROM pg_roles WHERE rolname = 'cleat_dispatcher'`).Scan(&n); err != nil {
			t.Fatalf("counting cleat_dispatcher: %v", err)
		}
		return n
	}
	if roleCount() != 0 {
		t.Fatalf("the precondition is false: cleat_dispatcher already exists on the cluster %s names, so this run "+
			"would measure nothing. Either the variable points at a shared cluster, or something else in the same "+
			"`go test` run migrated it first (any test that calls bootstrapScratchDB creates the role as a "+
			"superuser). Run this test alone, "+
			"`-run '^TestTheMigrationSetAppliesWhereCleatDispatcherWasNeverCreated$'`, on a cluster nothing has "+
			"migrated yet. This test does not drop or alter the role.", rolelessDSNVariable)
	}

	applyTheMigrationSetAsAManagedRole(t, admin, adminDSN)

	// The run measured the absent case, and took the NOTICE path rather than
	// creating the role some other way.
	if n := roleCount(); n != 0 {
		t.Errorf("cleat_dispatcher exists after the run: the migration set created it, so the absent case was not what ran")
	}
}

// TestTheBaselineStillGrantsCleatDispatcherWhereTheRoleExists is the known-positive
// for over-guarding. A guard that never fires would pass the test above, so this
// one applies the shipped files as a superuser (which always creates the role) and
// asserts each guarded GRANT actually ran. cleat#4683.
//
// The schema grant is read from the ACL entry, not has_schema_privilege: PUBLIC
// holds USAGE on schema public by default and 001 never revokes it, so
// has_schema_privilege answers true whether or not the GRANT ran.
func TestTheBaselineStillGrantsCleatDispatcherWhereTheRoleExists(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_dispatcher_grants_test")

	var n int
	if err := db.QueryRow(`
		SELECT count(*)
		  FROM pg_namespace n, aclexplode(n.nspacl) a
		 WHERE n.nspname = 'public'
		   AND a.privilege_type = 'USAGE'
		   AND a.grantee = (SELECT oid FROM pg_roles WHERE rolname = 'cleat_dispatcher')`).Scan(&n); err != nil {
		t.Fatalf("reading the schema ACL: %v", err)
	}
	if n != 1 {
		t.Errorf("no explicit USAGE grant to cleat_dispatcher on schema public (the guarded GRANT in 001 did not run): %d entries", n)
	}

	for _, g := range []struct{ table, priv string }{
		{"public.workflow_instances", "SELECT"},
		{"public.workflow_instances", "UPDATE"},
		{"public.workflow_leases", "SELECT"},
		{"public.workflow_leases", "UPDATE"},
		{"public.workflow_schedules", "SELECT"},
	} {
		var has bool
		if err := db.QueryRow(`SELECT has_table_privilege('cleat_dispatcher', $1, $2)`, g.table, g.priv).Scan(&has); err != nil {
			t.Fatalf("reading %s on %s: %v", g.priv, g.table, err)
		}
		if !has {
			t.Errorf("cleat_dispatcher lacks %s on %s (the guarded GRANT in 001 did not run)", g.priv, g.table)
		}
	}
}
