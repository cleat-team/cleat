package plugin

// cleat#1290. Migration.Down was populated by 18 plugins across 29 sites,
// asserted non-empty by 14 of their test suites across 21 assertions, and read
// by nothing. These tests are the caller's contract.
//
// THE TWO REFUSALS ARE THE POINT, not the happy path. Reversing some of a
// plugin's migrations and not the rest leaves a schema that is neither the old
// shape nor the new one, and no later run can tell which half it is looking
// at. So both checks run BEFORE any statement executes, and each test below
// asserts that nothing was touched when the check fires -- which is the part a
// "returns an error" assertion would miss.

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"

	_ "github.com/lib/pq"
)

// downTestDB returns an EMPTY database of its own, via the package's existing
// newPluginScratchDB. Two reasons that is better than a shared one:
//
//   - No skip of my own. newPluginScratchDB already gates on "was PostgreSQL
//     requested" and FATALS on configured-but-unreachable, which is what
//     scripts/check-skips.sh asks for -- a second env check here would be a
//     new conditional skip guarding the same thing.
//   - These tests CREATE and DROP tables. On a shared database a failure
//     leaves debris that makes the next run's precondition lie.
func downTestDB(t *testing.T, name string) *sql.DB {
	t.Helper()
	// LOWERCASED. PostgreSQL folds an unquoted identifier, so
	// CREATE DATABASE cleat_down_ReversesNewestFirst creates
	// cleat_down_reversesnewestfirst -- and connecting to the mixed-case name
	// then fails with 3D000 "database does not exist", which reads as the
	// create having failed rather than as a case difference.
	db := newPluginScratchDB(t, strings.ToLower(name))
	// THE CORE SCHEMA IS REQUIRED, not incidental. A migration declaring
	// TenantScoped makes applyTenantScoping create a policy calling
	// cleat.assert_tenant_set() and a second one granted to the cleat_sweep
	// role (cleat#1490), so an empty database fails with
	//
	//	pq: schema "cleat" does not exist (3F000)
	//
	// which reads as a fixture problem rather than a missing precondition.
	testutil.SetupFullSchema(t, db, testutil.DialectPostgres)
	// NO plugin_migrations CREATED HERE. Doing it on this pool handle put the
	// table in whatever schema the pool resolves -- and RunMigrations and
	// RunDownMigrations both create it on their own pinned session. A second
	// copy in a different schema is what made CI fail while three local
	// databases passed (cleat#1290).
	return db
}

func loaded(name string, migs ...Migration) *LoadedPlugin {
	// Healthy: true is required -- RunMigrations skips an unhealthy plugin
	// (migration.go:308), so without it the fixture applies nothing and every
	// assertion below would measure an empty database. The precondition check
	// in the first test is what caught that.
	return &LoadedPlugin{Healthy: true, Plugin: &testMigrationPlugin{
		info:       PluginInfo{Name: name, Version: "1.0.0"},
		migrations: migs,
	}}
}

// tableExists is the observation that separates "refused" from "partly done".
//
// RESOLVED BY search_path, NOT BY current_schema(). The first version asked
//
//	WHERE table_schema = current_schema()
//
// and passed locally while failing CI's Tier 1 gate with "PRECONDITION FAILED:
// the migrations did not create their tables" -- my own assertion, reporting
// that RunMigrations had run without error and created nothing findable.
//
// It had created them, in `public`. RunMigrations pins `SET search_path =
// <schema>, pg_temp` on ITS OWN connection (schema defaults to public, see
// pluginMigrationSession), and plugin DDL is unqualified, so that pin decides
// where the tables land. This query runs on a POOL connection, whose
// current_schema() is the first entry of its own search_path -- `"$user",
// public`. Locally the role is postgres and no schema of that name exists, so
// current_schema() falls through to public and the two agree by accident. In
// CI the role is `cleat` against a database where 001 created a schema called
// `cleat`, so current_schema() returns `cleat` and the tables are invisible.
//
// That is the same call-time-versus-migration-time trap cleat#1287 records on
// admin.create_tenant_role, arriving in a test rather than in a function.
// to_regclass resolves the unqualified name the way an unqualified query would,
// which is the question this test actually means to ask.
func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var found bool
	if err := db.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, name).Scan(&found); err != nil {
		t.Fatalf("check table %s: %v", name, err)
	}
	return found
}

func TestRunDownMigrationsReversesNewestFirst(t *testing.T) {
	db := downTestDB(t, "cleat_down_"+t.Name()[len("TestRunDownMigrations"):])
	defer db.Close()
	ctx := context.Background()

	p := loaded("down-order",
		Migration{Version: 1, Up: `CREATE TABLE down_one (id INT, tenant_id UUID)`, Down: `DROP TABLE down_one`,
			TenantScoped: []string{"down_one"}},
		Migration{Version: 2, Up: `CREATE TABLE down_two (id INT, tenant_id UUID)`, Down: `DROP TABLE down_two`,
			TenantScoped: []string{"down_two"}},
	)

	if err := RunMigrations(ctx, db, DialectPostgres, nil, []*LoadedPlugin{p}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !tableExists(t, db, "down_one") || !tableExists(t, db, "down_two") {
		t.Fatal("PRECONDITION FAILED: the migrations did not create their tables, so the " +
			"reversal below would report success against nothing")
	}

	res, err := RunDownMigrations(ctx, db, DialectPostgres, p, []*LoadedPlugin{p})
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}

	// Newest first: 2 before 1, so a migration is undone before whatever it
	// was built on top of.
	if len(res.Reversed) != 2 || res.Reversed[0] != 2 || res.Reversed[1] != 1 {
		t.Errorf("reversed %v, want [2 1] -- applied order backwards", res.Reversed)
	}
	if tableExists(t, db, "down_one") || tableExists(t, db, "down_two") {
		t.Error("a table survived the reversal; the Down SQL did not run")
	}
	// Un-tracked, so the migration can be applied again. A Down that ran while
	// its tracking row survived would make the migration un-re-appliable.
	var tracked int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_migrations WHERE plugin_name = $1`,
		"down-order").Scan(&tracked); err != nil {
		t.Fatalf("count tracking rows: %v", err)
	}
	if tracked != 0 {
		t.Errorf("%d tracking rows survive; the migration cannot be re-applied", tracked)
	}
	// cleat#2343: the registry rows registerTenantScopedTables wrote must go
	// with the tables, or admin.drop_tenant and admin.grant_plugin_to_tenant
	// would read a stale row naming a table the reversal just dropped.
	var regRows int
	if err := db.QueryRow(`SELECT count(*) FROM admin.plugin_tables WHERE plugin_name = $1`,
		"down-order").Scan(&regRows); err != nil {
		t.Fatalf("count plugin_tables rows: %v", err)
	}
	if regRows != 0 {
		t.Errorf("%d plugin_tables rows survive the uninstall; the registry names dropped tables", regRows)
	}
}

// A declaration-only migration (TenantScoped, no Up/Down -- kvstore v2's shape,
// cleat#1277) un-scopes its tables on reversal just like a DDL migration does,
// and those tables must be recorded in the result the same way. The first
// version of RunDownMigrations untracked the migration and called
// unregisterTenantScopedTables/unapplyTenantScoping but never appended
// m.TenantScoped to res.TenantScopedTables, so a caller reading
// TenantScopedTables (--uninstall-plugin's un-scope report) under-reported every
// declaration-only plugin.
func TestRunDownMigrationsRecordsDeclarationOnlyTenantScopedTables(t *testing.T) {
	db := downTestDB(t, "cleat_down_declonly")
	defer db.Close()
	ctx := context.Background()

	p := loaded("decl-only",
		Migration{Version: 1, Up: `CREATE TABLE decl_tbl (id INT, tenant_id UUID)`, Down: `DROP TABLE decl_tbl`},
		Migration{Version: 2, TenantScoped: []string{"decl_tbl"}},
	)

	if err := RunMigrations(ctx, db, DialectPostgres, nil, []*LoadedPlugin{p}); err != nil {
		t.Fatalf("apply: %v", err)
	}

	res, err := RunDownMigrations(ctx, db, DialectPostgres, p, []*LoadedPlugin{p})
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}

	if len(res.TenantScopedTables) != 1 || res.TenantScopedTables[0] != "decl_tbl" {
		t.Errorf("TenantScopedTables = %v, want [decl_tbl]: a declaration-only "+
			"migration's tables are dropped from the un-scope report", res.TenantScopedTables)
	}
}

// TestRunDownMigrationsDropsMSSQLSecurityPolicyBeforeTheTable is cleat#2342: a
// SQL Server SECURITY POLICY is a separate object holding a dependency on the
// table it filters, so RunDownMigrations' old order -- run the Down SQL, which
// DROPs the table -- failed with Msg 3729 before it ever reached a policy drop,
// because there was none. unapplyTenantScoping drops the policy first.
func TestRunDownMigrationsDropsMSSQLSecurityPolicyBeforeTheTable(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectMSSQL)
	ctx := context.Background()
	testutil.SetupFullSchema(t, db, testutil.DialectMSSQL)

	p := loaded("mssql-scoping",
		Migration{Version: 1,
			UpMSSQL:      `CREATE TABLE scoped_one (id INT, tenant_id UNIQUEIDENTIFIER)`,
			DownMSSQL:    `DROP TABLE scoped_one`,
			TenantScoped: []string{"scoped_one"},
		},
	)

	if err := RunMigrations(ctx, db, DialectMSSQL, nil, []*LoadedPlugin{p}); err != nil {
		t.Fatalf("apply: %v", err)
	}

	res, err := RunDownMigrations(ctx, db, DialectMSSQL, p, []*LoadedPlugin{p})
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	if len(res.Reversed) != 1 {
		t.Fatalf("Reversed = %v, want [1]", res.Reversed)
	}
}

// A GAP IS A REFUSAL, and nothing is touched.
func TestRunDownMigrationsRefusesWhenAnAppliedVersionHasNoDown(t *testing.T) {
	db := downTestDB(t, "cleat_down_"+t.Name()[len("TestRunDownMigrations"):])
	defer db.Close()
	ctx := context.Background()

	p := loaded("down-gap",
		Migration{Version: 1, Up: `CREATE TABLE down_gap_one (id INT)`, Down: ``},
		Migration{Version: 2, Up: `CREATE TABLE down_gap_two (id INT)`, Down: `DROP TABLE down_gap_two`},
	)

	if err := RunMigrations(ctx, db, DialectPostgres, nil, []*LoadedPlugin{p}); err != nil {
		t.Fatalf("apply: %v", err)
	}

	_, err := RunDownMigrations(ctx, db, DialectPostgres, p, []*LoadedPlugin{p})
	if err == nil {
		t.Fatal("reversing a plugin with a Down-less applied version returned no error")
	}

	// THE ASSERTION THAT MATTERS. Version 2 HAS a Down, so a check that ran
	// per-migration instead of up front would have dropped down_gap_two before
	// discovering version 1's gap -- leaving a schema that is neither shape.
	if !tableExists(t, db, "down_gap_two") {
		t.Error("down_gap_two was dropped despite the refusal.\n\n" +
			"The gap check must run before ANY statement: a partial teardown leaves a " +
			"schema no later run can identify (cleat#1290).")
	}
	if !tableExists(t, db, "down_gap_one") {
		t.Error("down_gap_one was dropped despite the refusal")
	}
}

// A SHARED TABLE IS A REFUSAL, for the same reason and also nothing is touched.
func TestRunDownMigrationsRefusesATableAnotherPluginAlsoDeclares(t *testing.T) {
	db := downTestDB(t, "cleat_down_"+t.Name()[len("TestRunDownMigrations"):])
	defer db.Close()
	ctx := context.Background()

	mine := loaded("down-mine",
		Migration{Version: 1, Up: `CREATE TABLE down_shared (id INT, tenant_id UUID)`,
			Down: `DROP TABLE down_shared`, TenantScoped: []string{"down_shared"}},
	)
	theirs := loaded("down-theirs",
		Migration{Version: 1, Up: `SELECT 1`, Down: `SELECT 1`,
			TenantScoped: []string{"down_shared"}},
	)

	if err := RunMigrations(ctx, db, DialectPostgres, nil, []*LoadedPlugin{mine}); err != nil {
		t.Fatalf("apply: %v", err)
	}

	_, err := RunDownMigrations(ctx, db, DialectPostgres, mine, []*LoadedPlugin{mine, theirs})
	if err == nil {
		t.Fatal("reversing a plugin whose table another plugin also declares returned no error")
	}
	if !tableExists(t, db, "down_shared") {
		t.Error("down_shared was dropped despite the refusal.\n\n" +
			"Plugin tables share one flat namespace (cleat#1288), so dropping a table two " +
			"plugins declare would take the other plugin's rows with it.")
	}

	// The negative control: without the colliding plugin in the set, the same
	// reversal succeeds. Without it, a function that refused everything would
	// pass both refusal tests.
	if _, err := RunDownMigrations(ctx, db, DialectPostgres, mine, []*LoadedPlugin{mine}); err != nil {
		t.Fatalf("reversal refused with no collision present: %v", err)
	}
	if tableExists(t, db, "down_shared") {
		t.Error("down_shared survived a reversal that reported success")
	}
}

// Nothing applied is not an error, and must not be reported as work done.
func TestRunDownMigrationsOnAnUnappliedPluginIsANoop(t *testing.T) {
	db := downTestDB(t, "cleat_down_noop")
	defer db.Close()

	p := loaded("down-never-applied",
		Migration{Version: 1, Up: `CREATE TABLE down_never (id INT)`, Down: `DROP TABLE down_never`},
	)
	res, err := RunDownMigrations(context.Background(), db, DialectPostgres, p, nil)
	if err != nil {
		t.Fatalf("reversing an unapplied plugin errored: %v", err)
	}
	if len(res.Reversed) != 0 {
		t.Errorf("reported %v reversed for a plugin that was never applied", res.Reversed)
	}
}

// TestRunDownMigrationsRollsBackAPartiallyFailedMultiStatementDown is
// cleat#2850's regression test: the FIRST statement of a two-statement Down
// succeeds, the second fails outright, and on a dialect that supports
// transactional DDL (PostgreSQL, tested here) the first statement's effect
// must not survive either. Before this fix, Phase 2 ran each statement via
// execSQLStatements(ctx, session.ExecContext, ...) with no transaction at
// all, so the first DROP committed immediately and stood on its own --
// cleat#2822's Version 8 hit exactly this shape on MSSQL (an index dropped, a
// column not).
func TestRunDownMigrationsRollsBackAPartiallyFailedMultiStatementDown(t *testing.T) {
	db := downTestDB(t, "cleat_down_"+t.Name()[len("TestRunDownMigrations"):])
	defer db.Close()
	ctx := context.Background()

	p := loaded("down-atomic",
		Migration{
			Version: 1,
			Up: `CREATE TABLE down_atomic_one (id INT, tenant_id UUID); ` +
				`CREATE TABLE down_atomic_two (id INT, tenant_id UUID)`,
			// The second statement fails outright (no such table), so a
			// non-transactional Down leaves the first DROP committed and
			// down_atomic_two standing -- this is cleat#2822's shape, minus
			// the SQL Server default-constraint specifics.
			Down: `DROP TABLE down_atomic_one; ` +
				`DROP TABLE down_atomic_table_that_does_not_exist`,
			TenantScoped: []string{"down_atomic_one", "down_atomic_two"},
		},
	)

	if err := RunMigrations(ctx, db, DialectPostgres, nil, []*LoadedPlugin{p}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !tableExists(t, db, "down_atomic_one") {
		t.Fatal("PRECONDITION FAILED: down_atomic_one was not created, so the reversal " +
			"below would report success against nothing")
	}

	if _, err := RunDownMigrations(ctx, db, DialectPostgres, p, []*LoadedPlugin{p}); err == nil {
		t.Fatal("reversing a Down whose second statement fails must return an error")
	}

	// THE ATOMICITY PROPERTY. PostgreSQL supports transactional DDL, so
	// wrapping the whole version's Down in one transaction means the first
	// DROP must roll back with the second statement's failure -- an
	// all-or-nothing reversal, not a partial teardown.
	if !tableExists(t, db, "down_atomic_one") {
		t.Error("down_atomic_one was dropped even though this version's Down failed overall -- " +
			"a partial teardown, not the atomic reversal this function's doc comment promises " +
			"on PostgreSQL (cleat#2850)")
	}

	// And the tracking row must still say "applied": untracking only happens
	// after the whole transaction, including the Down SQL, commits. A Down
	// that fails partway and gets untracked anyway could never be retried.
	var tracked int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_migrations WHERE plugin_name = $1 AND version = 1`,
		"down-atomic").Scan(&tracked); err != nil {
		t.Fatalf("count tracking rows: %v", err)
	}
	if tracked != 1 {
		t.Errorf("tracking row count for the failed version = %d, want 1 -- a failed Down "+
			"must stay tracked as applied so it can be retried", tracked)
	}
}

// TestRunDownMigrationsRollsBackAPartiallyFailedMultiStatementDownOnMSSQL is
// the MSSQL arm of the PostgreSQL test above -- SQL Server is the dialect
// cleat#2822's Version 8 actually hit (DownMSSQL dropped an index, then
// failed on a DROP COLUMN blocked by an unnamed default constraint), and
// SQL Server supports transactional DDL, so the same atomicity property
// applies here and is worth its own permanent check rather than only
// cleat-review's one-off scratch probe during this fix's review.
func TestRunDownMigrationsRollsBackAPartiallyFailedMultiStatementDownOnMSSQL(t *testing.T) {
	db := testutil.TestDB(t, testutil.DialectMSSQL)
	ctx := context.Background()
	testutil.SetupFullSchema(t, db, testutil.DialectMSSQL)

	p := loaded("down-atomic-mssql",
		Migration{
			Version: 1,
			UpMSSQL: `CREATE TABLE down_atomic_mssql_one (id INT, tenant_id UNIQUEIDENTIFIER); ` +
				`CREATE TABLE down_atomic_mssql_two (id INT, tenant_id UNIQUEIDENTIFIER)`,
			// The second statement fails outright (no such table), the same
			// shape as the PostgreSQL test above and as cleat#2822's real
			// index-then-column sequence.
			DownMSSQL: `DROP TABLE down_atomic_mssql_one; ` +
				`DROP TABLE down_atomic_mssql_table_that_does_not_exist`,
			TenantScoped: []string{"down_atomic_mssql_one", "down_atomic_mssql_two"},
		},
	)
	// cleat-review's N3: this runs on the SHARED CLEAT_TEST_MSSQL database
	// (testutil.TestDB, not a per-test scratch DB -- MSSQL has none here, see
	// downTestDB's own doc comment, which is Postgres-only), and the Down
	// under test is DESIGNED to fail, so nothing above ever cleans up
	// down_atomic_mssql_one/_two, their security policies, or the tracking
	// row. IF EXISTS and a direct DELETE rather than another RunDownMigrations
	// call: the point is leaving the database as this test found it, not
	// exercising the function under test a second time.
	t.Cleanup(func() {
		if err := unapplyTenantScoping(ctx, db.ExecContext, DialectMSSQL,
			[]string{"down_atomic_mssql_one", "down_atomic_mssql_two"}); err != nil {
			t.Logf("cleanup: unapply tenant scoping: %v", err)
		}
		if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS down_atomic_mssql_one`); err != nil {
			t.Logf("cleanup: drop down_atomic_mssql_one: %v", err)
		}
		if _, err := db.ExecContext(ctx, `DROP TABLE IF EXISTS down_atomic_mssql_two`); err != nil {
			t.Logf("cleanup: drop down_atomic_mssql_two: %v", err)
		}
		if _, err := db.ExecContext(ctx,
			deletePluginMigrationSQL(DialectMSSQL), "down-atomic-mssql", 1); err != nil {
			t.Logf("cleanup: delete tracking row: %v", err)
		}
	})

	if err := RunMigrations(ctx, db, DialectMSSQL, nil, []*LoadedPlugin{p}); err != nil {
		t.Fatalf("apply: %v", err)
	}

	var precondition bool
	if err := db.QueryRow(
		`SELECT CASE WHEN OBJECT_ID('down_atomic_mssql_one', 'U') IS NOT NULL THEN 1 ELSE 0 END`,
	).Scan(&precondition); err != nil {
		t.Fatalf("check precondition table: %v", err)
	}
	if !precondition {
		t.Fatal("PRECONDITION FAILED: down_atomic_mssql_one was not created, so the reversal " +
			"below would report success against nothing")
	}

	if _, err := RunDownMigrations(ctx, db, DialectMSSQL, p, []*LoadedPlugin{p}); err == nil {
		t.Fatal("reversing a Down whose second statement fails must return an error")
	}

	// THE ATOMICITY PROPERTY, on the dialect the discovered instance actually
	// hit: SQL Server supports transactional DDL, so the first DROP must
	// roll back with the second statement's failure.
	var stillExists bool
	if err := db.QueryRow(
		`SELECT CASE WHEN OBJECT_ID('down_atomic_mssql_one', 'U') IS NOT NULL THEN 1 ELSE 0 END`,
	).Scan(&stillExists); err != nil {
		t.Fatalf("check table after failed reversal: %v", err)
	}
	if !stillExists {
		t.Error("down_atomic_mssql_one was dropped even though this version's Down failed " +
			"overall -- a partial teardown, not the atomic reversal this function's doc " +
			"comment promises on SQL Server (cleat#2850, the dialect cleat#2822's Version 8 hit)")
	}

	var trackedApplied bool
	if err := db.QueryRow(checkPluginMigrationSQL(DialectMSSQL), "down-atomic-mssql", 1).
		Scan(&trackedApplied); err != nil {
		t.Fatalf("check tracking row: %v", err)
	}
	if !trackedApplied {
		t.Error("tracking row for the failed version is gone -- a failed Down must stay " +
			"tracked as applied so it can be retried")
	}
}

// cleat#3890: a migration with SQL for another dialect and none for this one is
// recorded as applied WITHOUT running (RunMigrations' "no ... migration --
// skipping" path), so on this dialect it created nothing. RunDownMigrations used
// to run its Down anyway, because downFor falls back to the generic Down, which
// is written for the dialect whose Up DID run. pgvector's version 2 is an ALTER
// TABLE of a table that exists only on PostgreSQL; run on MySQL or SQL Server,
// that Down failed the whole uninstall.
//
// This is the same shape on PostgreSQL, mirrored: version 2 carries UpMySQL
// only, so PostgreSQL skips it, and its Down names a table that does not exist.
// The three-dialect proof for pgvector itself is
// TestUninstallDownChainIsClassifiedOnEveryDialect.
func TestRunDownMigrationsDoesNotRunADownWhereItsUpDidNothing(t *testing.T) {
	db := downTestDB(t, "cleat_down_updidnothing")
	defer db.Close()
	ctx := context.Background()

	p := loaded("down-skipped",
		Migration{Version: 1, Up: `CREATE TABLE down_skip_one (id INT)`, Down: `DROP TABLE down_skip_one`},
		Migration{Version: 2,
			UpMySQL: `ALTER TABLE down_skip_one ADD COLUMN only_on_mysql INT`,
			// The Down for the dialect that ran the Up. It names a relation that does
			// not exist here, so running it fails: that failure is the finding.
			Down: `ALTER TABLE down_skip_missing DROP COLUMN only_on_mysql`,
		},
	)

	if err := RunMigrations(ctx, db, DialectPostgres, nil, []*LoadedPlugin{p}); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if !tableExists(t, db, "down_skip_one") {
		t.Fatal("PRECONDITION FAILED: version 1 did not create its table, so the reversal below would report success against nothing")
	}
	var tracked int
	if err := db.QueryRow(`SELECT count(*) FROM plugin_migrations WHERE plugin_name = $1`, "down-skipped").Scan(&tracked); err != nil || tracked != 2 {
		t.Fatalf("PRECONDITION FAILED: %d tracking rows (err %v), want both versions recorded, the skipped one included", tracked, err)
	}

	res, err := RunDownMigrations(ctx, db, DialectPostgres, p, []*LoadedPlugin{p})
	if err != nil {
		t.Fatalf("reverse: %v", err)
	}
	if len(res.Reversed) != 2 || res.Reversed[0] != 2 || res.Reversed[1] != 1 {
		t.Errorf("reversed %v, want [2 1]", res.Reversed)
	}
	if len(res.TenantScopedTables) != 0 {
		t.Errorf("TenantScopedTables = %v: the skipped Up scoped nothing, so there is nothing to report", res.TenantScopedTables)
	}
	if tableExists(t, db, "down_skip_one") {
		t.Error("version 1's table survived the reversal")
	}
	if err := db.QueryRow(`SELECT count(*) FROM plugin_migrations WHERE plugin_name = $1`, "down-skipped").Scan(&tracked); err != nil || tracked != 0 {
		t.Errorf("%d tracking rows survive (err %v); the skipped version must be untracked too", tracked, err)
	}
}
