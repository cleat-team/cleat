package testutil

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestMSSQLPlainPredicateReplayFilesMatchesTheRealTree is the anti-vacuity
// check: the derivation must agree with the one case whose right answer is
// already known. cleat#3171 added migrations/mssql/013, which redefined
// finalize_workflow_status -- a routine 003_procedures.sql also defines --
// and the want list here used to carry that filename as the live case.
// cleat#3349 (the SQL Server re-compaction) folded 013's effect into the
// regenerated 003_procedures.sql itself, so 013 no longer exists as a
// separate file and nothing in the tree redefines a 003-bundled routine
// (checked 2026-10-13; re-derive with the command TestProcedureMigrationListsAreComplete's
// own sibling check uses, grepping migrations/mssql/*.sql for
// finalize_workflow_status/fn_tenant_filter/drop_tenant). If this starts
// failing because a later migration legitimately redefines a bundled
// routine, the fix is to update the want list here, not the derivation.
//
// 005_workflow_libraries.sql is the live case for the OTHER half of the rule
// (cleat#3540): it redefines no routine, but it creates a security policy,
// TenantFilter_LibraryInstalls, bound to dbo.fn_tenant_filter. Replaying 003
// over a database that has it fails with error 3729, and a restore that dropped
// the policy to get past that would leave the table without one. So it is
// replayed after 003.
func TestMSSQLPlainPredicateReplayFilesMatchesTheRealTree(t *testing.T) {
	root := repoRootForMSSQLTestutil(t)
	dir := filepath.Join(root, "migrations", "mssql")

	got, err := mssqlPlainPredicateReplayFiles(dir)
	if err != nil {
		t.Fatalf("mssqlPlainPredicateReplayFiles(%s): %v", dir, err)
	}

	want := []string{
		"002_defaults.sql",
		"003_procedures.sql",
		"005_workflow_libraries.sql",
		// cleat#4552: redefines finalize_workflow_status (the two query_state assignments gain the version bump), so a restore that stopped at 003 would
		// put the pre-version body back over a database whose column and writers already carry the version. Replaying it is safe: the column is added behind
		// a COL_LENGTH guard and the backfill touches only a run still at 0.
		"022_query_state_carries_a_version.sql",
		// cleat#4553: creates three security policies on dbo.fn_tenant_filter and redefines admin.drop_tenant (to delete the
		// feed tables after workflow_instances). Both are what the derivation selects on, and both are why it must be
		// replayed: a restore that dropped the policies to let 003 run would otherwise leave the three tables unprotected.
		// Every statement in 026 that would fail on a second run is guarded (IF OBJECT_ID/IF NOT EXISTS/sys.indexes/
		// CREATE OR ALTER, plus the guarded DROP + CREATE for admin.drop_tenant), so the replay is a no-op, which
		// TestTheChangeFeedMigrationAppliesToSQLServerAndIsRerunnable also exercises from the migration's side.
		"026_the_change_feed_tables_exist_and_are_off.sql",
		"029_a_retention_sweep_leaves_a_cutoff_record.sql",
		"046_workflow_state_sort.sql",
	}
	if len(got) != len(want) {
		t.Fatalf("mssqlPlainPredicateReplayFiles(%s) = %v, want %v", dir, got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("mssqlPlainPredicateReplayFiles(%s) = %v, want %v", dir, got, want)
		}
	}
}

// TestMSSQLPlainPredicateReplayFilesCatchesALaterRoutineRedefinition is the
// mechanism test: a synthetic tree, standing in for "the next migration
// cleat#3173 was filed to anticipate", proving the derivation includes a
// later file that redefines a bundled routine, excludes one that does not,
// and is not fooled by a redefinition that appears only in a comment -- the
// same "text search cannot tell a thing from a sentence about the thing"
// trap engine/procedure_migration_list_test.go guards against, checked here
// independently because that file's stripper is not reachable from this
// package.
func TestMSSQLPlainPredicateReplayFilesCatchesALaterRoutineRedefinition(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	write("002_defaults.sql", "-- the MERGE that seeds admin.rls_predicate_form; irrelevant here\n")
	write("003_procedures.sql", `
CREATE PROCEDURE admin.drop_tenant
AS
BEGIN
    SELECT 1;
END;
CREATE OR ALTER FUNCTION dbo.fn_tenant_filter(@tenant_id UNIQUEIDENTIFIER)
RETURNS TABLE
AS RETURN SELECT 1 AS fn_result;
`)
	write("004_unrelated_data_migration.sql", `
UPDATE workflow_instances SET priority = 0 WHERE priority IS NULL;
`)
	write("005_redefines_drop_tenant.sql", `
-- cleat#9999 (synthetic): drop_tenant now also clears a cache.
CREATE OR ALTER PROCEDURE admin.drop_tenant
AS
BEGIN
    SELECT 2;
END;
`)
	write("006_only_mentions_drop_tenant_in_a_comment.sql", `
-- admin.drop_tenant already handles this; see 005.
-- CREATE OR ALTER PROCEDURE admin.drop_tenant
SELECT 1;
`)
	write("007_defines_an_unbundled_routine.sql", `
CREATE PROCEDURE admin.some_other_routine
AS
BEGIN
    SELECT 3;
END;
`)

	got, err := mssqlPlainPredicateReplayFiles(dir)
	if err != nil {
		t.Fatalf("mssqlPlainPredicateReplayFiles(%s): %v", dir, err)
	}

	want := []string{
		"002_defaults.sql",
		"003_procedures.sql",
		"005_redefines_drop_tenant.sql",
	}
	if len(got) != len(want) {
		t.Fatalf("mssqlPlainPredicateReplayFiles(synthetic tree) = %v, want %v\n\n"+
			"004 touches no bundled routine, 006 mentions one only in a comment, and 007 "+
			"redefines a routine 003 does not define -- none of the three should appear",
			got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("mssqlPlainPredicateReplayFiles(synthetic tree)[%d] = %q, want %q (full: %v)",
				i, got[i], want[i], got)
		}
	}
}

// TestMSSQLPlainPredicateReplayFilesCatchesALaterSecurityPolicy is the mechanism
// test for the policy half of the rule: a later file that creates a security
// policy is replayed, including one written as EXEC(N'CREATE SECURITY POLICY ...')
// the way a guarded migration has to, and a file that only mentions the words in a
// comment, or touches nothing, is not.
func TestMSSQLPlainPredicateReplayFilesCatchesALaterSecurityPolicy(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("002_defaults.sql", "-- seed\n")
	write("003_procedures.sql", "CREATE PROCEDURE admin.drop_tenant\nAS SELECT 1;\n")
	write("004_creates_a_policy_directly.sql", `
CREATE SECURITY POLICY dbo.TenantFilter_Direct
    ADD FILTER PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.t1;
`)
	write("005_creates_a_policy_in_exec.sql", `
IF OBJECT_ID(N'dbo.TenantFilter_InExec', N'SP') IS NULL
    EXEC(N'create   security   policy dbo.TenantFilter_InExec
        ADD FILTER PREDICATE dbo.fn_tenant_filter(tenant_id) ON dbo.t2');
`)
	write("006_only_discusses_a_policy.sql", `
-- CREATE SECURITY POLICY is not needed here; see 005.
SELECT 1;
`)
	write("007_touches_nothing.sql", "UPDATE t SET x = 1;\n")

	got, err := mssqlPlainPredicateReplayFiles(dir)
	if err != nil {
		t.Fatalf("mssqlPlainPredicateReplayFiles(%s): %v", dir, err)
	}
	want := []string{
		"002_defaults.sql",
		"003_procedures.sql",
		"004_creates_a_policy_directly.sql",
		"005_creates_a_policy_in_exec.sql",
	}
	if len(got) != len(want) {
		t.Fatalf("mssqlPlainPredicateReplayFiles(synthetic tree) = %v, want %v\n\n"+
			"006 mentions a policy only in a comment and 007 touches nothing -- neither should appear",
			got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("mssqlPlainPredicateReplayFiles(synthetic tree)[%d] = %q, want %q (full: %v)",
				i, got[i], want[i], got)
		}
	}
}

// TestMSSQLStripSQLCommentsDefeatsACommentedOutRedefinition is the narrower,
// string-level version of the same check: a CREATE statement commented out
// with -- or wrapped in /* */ must not be seen as a definition, and a real
// one, including one on the same line text a comment could plausibly
// contain, must still be seen.
func TestMSSQLStripSQLCommentsDefeatsACommentedOutRedefinition(t *testing.T) {
	for _, tc := range []struct {
		name  string
		sql   string
		match bool
	}{
		{"real procedure", "CREATE PROCEDURE admin.drop_tenant\nAS SELECT 1;", true},
		{"real function, OR ALTER", "CREATE OR ALTER FUNCTION dbo.fn_tenant_filter(@t UNIQUEIDENTIFIER)\nRETURNS TABLE", true},
		{"line comment", "-- CREATE PROCEDURE admin.drop_tenant\nSELECT 1;", false},
		{"block comment", "/*\nCREATE PROCEDURE admin.drop_tenant\n*/\nSELECT 1;", false},
		{"discussed in prose", "-- 003 defines admin.drop_tenant as a two-step delete.\nSELECT 1;", false},
		{"named without defining", "EXEC admin.drop_tenant @tenant_id;", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mssqlRoutineDefRe.MatchString(mssqlStripSQLComments(tc.sql))
			if got != tc.match {
				t.Errorf("match = %v, want %v, for:\n%s", got, tc.match, tc.sql)
			}
		})
	}
}

// TestMSSQLAdminDBRestoreSurvivesTheRealFinalizeWorkflowStatusRedefinition is
// cleat#3173's own regression test, using cleat#3171's real incident as its
// fixture rather than a synthetic one -- the literal scenario that found this
// gap: the admin pool's refcount drops to zero (a subtest's Cleanup runs),
// restoreMSSQLPlainPredicate replays its list, and finalize_workflow_status
// must still read the POST-013 body afterward, not the pre-013 one 003 alone
// would restore.
//
// cleat#3349 (the SQL Server re-compaction) made this test temporarily
// VACUOUS on the real tree, and it is worth saying so rather than leaving a
// green result to be read as continued coverage of cleat#3171's gap.
// 013_a_promise_resolved_mid_segment_wakes_the_workflow.sql no longer exists
// as a file -- its redefinition is baked into the regenerated
// 003_procedures.sql -- so there is no longer a pre-013/post-013 difference
// for a wrong replay list to fail to produce: replaying 002+003 ALONE now
// gives the same body SetupMSSQLFullSchema builds, which is exactly the
// hardcoded, pre-cleat#3173 behaviour this test was written to catch failing.
// The mechanism itself is still exercised, non-vacuously, by
// TestMSSQLPlainPredicateReplayFilesCatchesALaterRoutineRedefinition's
// synthetic tree above -- this test regains its own teeth the next time a
// real migration redefines a 003-bundled routine, the way 013 once did.
func TestMSSQLAdminDBRestoreSurvivesTheRealFinalizeWorkflowStatusRedefinition(t *testing.T) {
	if os.Getenv("CLEAT_TEST_MSSQL") == "" {
		t.Skip("CLEAT_TEST_MSSQL not set, skipping SQL Server tests")
	}
	db := MSSQLTestDB(t)
	SetupMSSQLFullSchema(t, db)

	definitionContainsPromiseSeq := func(t *testing.T) bool {
		t.Helper()
		var def string
		if err := db.QueryRow(
			`SELECT OBJECT_DEFINITION(OBJECT_ID('dbo.finalize_workflow_status'))`,
		).Scan(&def); err != nil {
			t.Fatalf("read finalize_workflow_status's definition: %v", err)
		}
		return strings.Contains(def, "promise_seq")
	}

	if !definitionContainsPromiseSeq(t) {
		t.Fatalf("finalize_workflow_status does not mention promise_seq right after " +
			"SetupMSSQLFullSchema -- the post-013 definition cleat#3349 folded into " +
			"003_procedures.sql is not what this database was built from, so this test " +
			"cannot exercise the scenario it names")
	}

	// A subtest that acquires the admin pool and releases it (its Cleanup
	// runs before this t.Run call returns) -- the exact lifecycle cleat#3171
	// hit: the FIRST MSSQL caller in the process to touch this path.
	t.Run("a subtest that calls MSSQLAdminDB and releases it", func(t *testing.T) {
		_ = MSSQLAdminDB(t, db)
	})

	// restoreMSSQLPlainPredicate has now run. Before cleat#3173's fix it
	// replayed 002+003 only, and 003 alone carries finalize_workflow_status's
	// PRE-013 body -- so this is exactly the assertion that failed, reverted,
	// mid-suite, the first time cleat#3171 hit it.
	if !definitionContainsPromiseSeq(t) {
		t.Fatalf("finalize_workflow_status reverted to its pre-013 body after the admin pool's " +
			"last caller released it -- restoreMSSQLPlainPredicate's replay list is missing a " +
			"later migration that redefines a routine 003_procedures.sql also defines (cleat#3171's " +
			"own regression, which cleat#3173 exists to prevent happening again for any OTHER routine)")
	}
}
