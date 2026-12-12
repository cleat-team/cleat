package main

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/go-sql-driver/mysql"
)

// cleat#3994: `cleatctl deploy` was declared PostgreSQL-only as ONE key covering TWO commands, and
// they are not equally portable. `deploy workflow` and `versions` go entirely through the store and
// engine.PluginNameRegistry, both of which take a dialect; `deploy plugin` goes to
// engine.PluginLoader, whose `ON CONFLICT` is PostgreSQL-shaped and which fails on MySQL with
// Error 1064. Measured 2026-11-17 against real MySQL 8.4 and SQL Server 2022 databases.
//
// These tests hold both halves of that split: the workflow half runs on every dialect a DSN is
// provided for, and the plugin half refuses with a message that names what does work.

// TestDeployPluginRefusesOutsidePostgresForADialectReason pins the REFUSAL, which is the half that
// sends a MySQL user somewhere useful. The message must name `deploy workflow`; without that a
// reader concludes the whole command is unavailable and reaches for a lower-level tool.
func TestDeployPluginRefusesOutsidePostgresForADialectReason(t *testing.T) {
	for _, tc := range []struct {
		dialect engine.Dialect
		refused bool
	}{
		{engine.DialectPostgres, false},
		{engine.DialectMySQL, true},
		{engine.DialectMSSQL, true},
	} {
		t.Run(string(tc.dialect), func(t *testing.T) {
			// Asserted on the MESSAGE rather than on an exit code, because the message is the whole
			// contract here: an exit a user cannot read sends them nowhere. withExitPanicOutput turns
			// osExit into a panic it recovers, so a refusal returns its text like any other run.
			_, stderr := withExitPanicOutput(t, func() { requireDeployPluginPorted(tc.dialect) })

			if !tc.refused {
				if strings.Contains(stderr, "has not been ported") {
					t.Fatalf("deploy plugin refused on %s, which it is written for; stderr:\n%s", tc.dialect, stderr)
				}
				return
			}
			if !strings.Contains(stderr, "has not been ported") {
				t.Fatalf("deploy plugin did not refuse on %s. The plugin loader's SQL is PostgreSQL-only: "+
					"reaching it there fails at `ON CONFLICT (name, version)` with Error 1064", tc.dialect)
			}
			for _, want := range []string{"deploy plugin", "deploy workflow", string(tc.dialect)} {
				if !strings.Contains(stderr, want) {
					t.Errorf("the refusal does not name %q.\n\nstderr:\n%s\n\n"+
						"It must say that `deploy workflow` does work there, or a reader concludes the whole "+
						"command is unavailable. cleat#3994.", want, stderr)
				}
			}
		})
	}
}

// TestDeployPluginRefusalHasNoBrokenSentence pins the RENDERED refusal, byte for byte, and then
// checks its shape independently. cleat#4011: the line naming the commands that do work ended
// "... DO work on mysql -- deploy the module" and the next began "Use those, ...", so the message
// read as a sentence cut off in the middle. The substring assertions above cannot see that: every
// word they look for was present in the broken text.
//
// The exact pin catches any change to the message and the structural check catches the SHAPE of this
// defect, so a later rewording that reintroduces a dangling line fails even if someone updates the
// pin to match it.
func TestDeployPluginRefusalHasNoBrokenSentence(t *testing.T) {
	const tail = "in a state no one asked for.\n\n"
	for _, tc := range []struct {
		d    engine.Dialect
		want string
	}{
		{engine.DialectMySQL, "error: `cleatctl deploy plugin` has not been ported to mysql.\n\n" +
			"It is written for: postgres.\n\n" +
			"The plugin loader it uses issues SQL that is not re-bound or upserted for mysql\n" +
			"(`ON CONFLICT (name, version)`), so failing partway through would leave the database\n" +
			tail +
			"`cleatctl deploy workflow` and `cleatctl versions` DO work on mysql.\n" +
			"Use those, or run this command against PostgreSQL.\n"},
		{engine.DialectMSSQL, "error: `cleatctl deploy plugin` has not been ported to mssql.\n\n" +
			"It is written for: postgres.\n\n" +
			"The plugin loader it uses issues SQL that is not re-bound or upserted for mssql\n" +
			"(`ON CONFLICT (name, version)`), so failing partway through would leave the database\n" +
			tail +
			"`cleatctl deploy workflow` and `cleatctl versions` DO work on mssql.\n" +
			"Use those, or run this command against PostgreSQL.\n"},
	} {
		t.Run(string(tc.d), func(t *testing.T) {
			_, stderr := withExitPanicOutput(t, func() { requireDeployPluginPorted(tc.d) })
			if stderr != tc.want {
				t.Errorf("the rendered refusal changed.\n--- got ---\n%s\n--- want ---\n%s", stderr, tc.want)
			}

			// Structural: two ADJACENT non-empty lines where the first does not end a sentence and the
			// second opens one. A blank line resets the pair, so a paragraph break is not a cut.
			lines := strings.Split(stderr, "\n")
			for i := 0; i+1 < len(lines); i++ {
				a, b := lines[i], lines[i+1]
				if a == "" || b == "" {
					continue
				}
				if strings.HasSuffix(a, ".") || strings.HasSuffix(a, ":") {
					continue
				}
				if r := rune(b[0]); r < unicode.MaxASCII && unicode.IsUpper(r) {
					t.Errorf("line %q runs into %q: a sentence is cut off", a, b)
				}
			}
		})
	}
}

// TestDeployWorkflowAndVersionsOnEveryDialect is the port's evidence, on each dialect a DSN is
// configured for. It drives the SAME store path main builds -- the factory, which is what provisions
// a tenant's own database on MySQL -- rather than a bare constructor, because a bare constructor
// would skip the step this test exists to cross.
func TestDeployWorkflowAndVersionsOnEveryDialect(t *testing.T) {
	for _, tc := range []struct {
		dialect testutil.Dialect
		ctl     dialect
	}{
		{testutil.DialectPostgres, dialectPostgres},
		{testutil.DialectMySQL, dialectMySQL},
		{testutil.DialectMSSQL, dialectMSSQL},
	} {
		t.Run(string(tc.dialect), func(t *testing.T) {
			db := testutil.TestDB(t, tc.dialect)
			dsn := dsnFor(t, db, tc.dialect)
			if tc.dialect == testutil.DialectMySQL {
				// The tenant's database needs its schema before the store opens it. This arm used to
				// depend on another test's side effect for that: MySQLStoreFactory.CreateTenantDatabase
				// runs only CREATE DATABASE IF NOT EXISTS, so on a fresh server the first deploy failed
				// with "Table 'cleat_00000000_....workflow_defs' doesn't exist" unless
				// TestCheckDBCountsTheTenantsDatabaseOnMySQL had run first and migrated it. Arranged
				// here the way that test does (checkdb_tenant_database_test.go). cleat#4011.
				tenantDB, err := dialectMySQL.tenantScopedDB(context.Background(), db, dsn, defaultTenantID)
				if err != nil {
					t.Fatalf("tenantScopedDB: %v", err)
				}
				t.Cleanup(func() { _ = tenantDB.Close() })
				testutil.SetupMySQLFullSchema(t, tenantDB)
				proveMySQLSwapOpensTheDatabaseItNames(t, db)
			}
			factory, err := tc.ctl.openStoreFactory(db, dsn, "public")
			if err != nil {
				t.Fatalf("openStoreFactory: %v", err)
			}
			store, closer, err := factory.OpenStore(context.Background(), defaultTenantID)
			if err != nil {
				t.Fatalf("OpenStore (this is the step a bare constructor would have skipped): %v", err)
			}
			defer func() { _ = closer.Close() }()

			// Unique per run: on MySQL a tenant's tables live in a database of their own, cleat_<tenant>,
			// which outlives this test run and is shared across runs, so a fixed name would hit the dedup
			// guard on the SECOND run of this test -- a failure of the fixture, not of the port.
			name := fmt.Sprintf("cleatctl-3994-%s-%d", tc.dialect, time.Now().UnixNano())
			dir := t.TempDir()
			path := writeWASM(t, dir, stampedArtifact(t, name, 1, "body"))

			stdout, stderr := withExitPanicOutput(t, func() {
				deployWorkflow(context.Background(), store, db, []string{name, path})
			})
			if !strings.Contains(stdout, "Deployed "+name+" v1") {
				t.Fatalf("deploy workflow did not create v1 on %s.\nstdout: %s\nstderr: %s",
					tc.dialect, stdout, stderr)
			}

			if tc.dialect == testutil.DialectMySQL {
				// Where the store actually wrote. The MySQL store does not use the DSN's database
				// (mysqlBaseDSN strips it); it opens cleat_<tenant>. Qualified by that name and read
				// through the master pool, so the answer does not depend on how either pool is routed.
				// This needs the schema step above: without it there is no workflow_defs in that database.
				// The name is UUID-derived, so quoting it into the identifier is safe.
				tdb := engine.MySQLTenantDatabaseName(defaultTenantID)
				var inTenant int
				if err := db.QueryRow("SELECT COUNT(*) FROM `"+tdb+"`.workflow_defs WHERE name = ?", name).
					Scan(&inTenant); err != nil {
					t.Fatalf("count the deployed definition in %s: %v", tdb, err)
				}
				if inTenant != 1 {
					t.Fatalf("workflow_defs in the tenant database %s holds %d rows for %q, want 1: "+
						"the store did not write where this test says it does", tdb, inTenant, name)
				}
				// Context only, NOT a guard: the name is unique per run, so 0 here is true whatever the
				// store does.
				var onMaster int
				if err := db.QueryRow("SELECT COUNT(*) FROM workflow_defs WHERE name = ?", name).Scan(&onMaster); err != nil {
					t.Logf("master workflow_defs not countable: %v", err)
				} else {
					t.Logf("deployed %q: %d row(s) in tenant database %s (asserted), %d on the master (context only)",
						name, inTenant, tdb, onMaster)
				}
			}

			// The same artifact again: the dedup guard reads through LoadWASM and ListWorkflowDefs,
			// so this is the read half of the port, not a repeat of the write half.
			stdout, stderr = withExitPanicOutput(t, func() {
				deployWorkflow(context.Background(), store, db, []string{name, path})
			})
			if !strings.Contains(stdout, "WASM unchanged") {
				t.Fatalf("redeploying the same artifact on %s did not hit the dedup guard, so the read "+
					"path is not returning its bytes.\nstdout: %s\nstderr: %s", tc.dialect, stdout, stderr)
			}

			// versions list renders from ListWorkflowDefs. The table it prints does not repeat the
			// workflow name, so the assertion is on the query `versions` runs plus the absence of the
			// "No versions found" branch -- asserting on the rendered table alone would pass on an
			// implementation that listed nothing.
			stdout, stderr = withExitPanicOutput(t, func() {
				listVersions(context.Background(), store, []string{name})
			})
			if strings.Contains(stdout, "No versions found") {
				t.Fatalf("versions list reported nothing for %s on %s.\nstdout: %s\nstderr: %s",
					name, tc.dialect, stdout, stderr)
			}
			defs, err := store.ListWorkflowDefs(context.Background(), name)
			if err != nil {
				t.Fatalf("ListWorkflowDefs on %s: %v", tc.dialect, err)
			}
			if len(defs) != 1 || defs[0].Name != name {
				t.Fatalf("ListWorkflowDefs returned %d definitions on %s, want exactly the one just "+
					"deployed (%q)", len(defs), tc.dialect, name)
			}
		})
	}
}

// dsnFor reconstructs a DSN for the database testutil.TestDB handed us, reading its name back from
// the connection rather than parsing it out of the environment.
//
// TestDB opens the CONFIGURED database -- it does not create a scratch one per run (this comment said
// it did until cleat#4011) -- so the name read back is the configured name and the swap leaves the DSN
// unchanged apart from normalisation. MySQL's native DSN goes through swapMySQLDSNDatabase, because it
// is not a URL. And the MySQL store does not use the DSN's database at all: mysqlBaseDSN strips it, and
// the store opens the tenant's own database, cleat_<tenant>.
func dsnFor(t *testing.T, db *sql.DB, d testutil.Dialect) string {
	t.Helper()
	var name string
	var query string
	switch d {
	case testutil.DialectPostgres:
		if testutil.PostgresTestDSN() == "" {
			// NOT a skip: testutil.TestDB already skipped when no DSN was configured, so reaching
			// here with an empty one means the two disagree about where the DSN comes from -- a
			// defect in this test, and a skip would hide it (scripts/check-skips.sh's case (c)).
			t.Fatalf("testutil.TestDB returned a PostgreSQL database but PostgresTestDSN() is empty")
		}
		if err := db.QueryRow("SELECT current_database()").Scan(&name); err != nil {
			t.Fatalf("current_database: %v", err)
		}
	case testutil.DialectMySQL:
		if os.Getenv("CLEAT_TEST_MYSQL") == "" {
			t.Fatalf("testutil.TestDB returned a MySQL database but CLEAT_TEST_MYSQL is empty")
		}
		if err := db.QueryRow("SELECT DATABASE()").Scan(&name); err != nil {
			t.Fatalf("SELECT DATABASE(): %v", err)
		}
	case testutil.DialectMSSQL:
		if os.Getenv("CLEAT_TEST_MSSQL") == "" {
			t.Fatalf("testutil.TestDB returned a SQL Server database but CLEAT_TEST_MSSQL is empty")
		}
		query = "SELECT DB_NAME()"
		if err := db.QueryRow(query).Scan(&name); err != nil {
			t.Fatalf("DB_NAME(): %v", err)
		}
	}

	var base string
	switch d {
	case testutil.DialectPostgres:
		base = testutil.PostgresTestDSN()
	case testutil.DialectMySQL:
		base = os.Getenv("CLEAT_TEST_MYSQL")
	case testutil.DialectMSSQL:
		base = os.Getenv("CLEAT_TEST_MSSQL")
	}
	if d == testutil.DialectMySQL {
		return swapMySQLDSNDatabase(t, base, name)
	}
	return swapDSNDatabase(t, base, name)
}

// proveMySQLSwapOpensTheDatabaseItNames asserts that a connection opened from swapMySQLDSNDatabase's
// output lands in the database the swap named -- the property the old url.Parse swap lacked. It makes
// a database of its own and swaps the CONFIGURED DSN onto it, so it can tell the two apart; the
// deploy path itself has no scratch database (the store opens cleat_<tenant>).
func proveMySQLSwapOpensTheDatabaseItNames(t *testing.T, admin *sql.DB) {
	t.Helper()
	var shared string
	if err := admin.QueryRow("SELECT DATABASE()").Scan(&shared); err != nil {
		t.Fatalf("SELECT DATABASE() on the configured connection: %v", err)
	}
	scratch := fmt.Sprintf("cleat4011_swap_%d_%d", os.Getpid(), time.Now().UnixNano()%1_000_000_000)
	if _, err := admin.Exec("CREATE DATABASE `" + scratch + "`"); err != nil {
		t.Fatalf("create %s: %v", scratch, err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP DATABASE IF EXISTS `" + scratch + "`") })

	sqlDB, err := sql.Open("mysql", swapMySQLDSNDatabase(t, os.Getenv("CLEAT_TEST_MYSQL"), scratch))
	if err != nil {
		t.Fatalf("open the swapped DSN: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() }) // registered after the DROP, so LIFO closes it first

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var got string
	if err := sqlDB.QueryRowContext(ctx, "SELECT DATABASE()").Scan(&got); err != nil {
		t.Fatalf("SELECT DATABASE() on the swapped connection: %v", err)
	}
	if got != scratch {
		t.Fatalf("the swapped DSN opened database %q, want %q (the configured one is %q)", got, scratch, shared)
	}
	t.Logf("swapped DSN opened DATABASE() = %q; the configured connection is on %q", got, shared)
}

// swapDSNDatabase replaces the database a URL-shaped DSN names: a path segment for PostgreSQL, and
// the `database` query parameter for SQL Server.
//
// It must not be handed MySQL's native form (user:pass@tcp(host:3306)/db). That has no scheme, so
// url.Parse reads the whole thing as opaque, setting Path rewrites nothing, and the "swap" returns its
// input unchanged. MySQL goes through swapMySQLDSNDatabase. cleat#4011.
func swapDSNDatabase(t *testing.T, dsn, name string) string {
	t.Helper()
	if strings.HasPrefix(dsn, "sqlserver://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatalf("parse mssql DSN: %v", err)
		}
		q := u.Query()
		q.Set("database", name)
		u.RawQuery = q.Encode()
		return u.String()
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	u.Path = "/" + name
	return u.String()
}

// swapMySQLDSNDatabase replaces the database in a go-sql-driver/mysql DSN
// (user:pass@tcp(host:port)/db?params), which is not a URL. cleat#4011.
func swapMySQLDSNDatabase(t *testing.T, dsn, name string) string {
	t.Helper()
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		// err is printed; dsn is not, because it carries a credential.
		t.Fatalf("swapMySQLDSNDatabase: not a MySQL DSN: %v", err)
	}
	cfg.DBName = name
	return cfg.FormatDSN()
}

// TestSwapMySQLDSNDatabaseRewritesOnlyTheDatabase holds the swap to its one job. Every fixture uses the
// fake password "pw". Compared by FIELD, never by raw string, because FormatDSN normalises; and no
// failure message prints a password or a formatted DSN.
func TestSwapMySQLDSNDatabaseRewritesOnlyTheDatabase(t *testing.T) {
	const scratch = "scratch_4011"
	const ci = "root:pw@tcp(127.0.0.1:3306)/cleat?tls=false&parseTime=true&x-cleat=1"
	for _, tc := range []struct{ name, in string }{
		{"ci-shape", ci},
		{"tls-named-config-no-parsetime", "root:pw@tcp(h:3306)/cleat?tls=skip-verify"},
		{"no-db", "root:pw@tcp(h:3306)/"},
		{"unix-socket", "root:pw@unix(/tmp/mysql.sock)/cleat?parseTime=true"},
		{"password-with-at-and-slash", "root:p@w/x@tcp(h:3306)/cleat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, err := mysql.ParseDSN(tc.in)
			if err != nil {
				t.Fatalf("fixture does not parse: %v", err)
			}
			out, err := mysql.ParseDSN(swapMySQLDSNDatabase(t, tc.in, scratch))
			if err != nil {
				t.Fatalf("swapped DSN does not parse: %v", err)
			}
			if tc.name == "ci-shape" {
				// The input values the comparisons below would otherwise compare as two zero values.
				if !in.ParseTime || in.TLSConfig != "false" || in.Params["x-cleat"] != "1" {
					t.Fatalf("the CI row no longer parses to ParseTime=true, TLSConfig=false, x-cleat=1: "+
						"ParseTime=%v TLSConfig=%q Params=%v", in.ParseTime, in.TLSConfig, in.Params)
				}
			}
			if out.DBName != scratch {
				t.Errorf("DBName = %q, want %q", out.DBName, scratch)
			}
			for _, f := range []struct {
				name     string
				got, was any
			}{
				{"User", out.User, in.User},
				{"Passwd (equality only, value not printed)", out.Passwd == in.Passwd, true},
				{"Net", out.Net, in.Net},
				{"Addr", out.Addr, in.Addr},
				{"ParseTime", out.ParseTime, in.ParseTime},
				{"TLSConfig", out.TLSConfig, in.TLSConfig},
			} {
				if f.got != f.was {
					if strings.HasPrefix(f.name, "Passwd") {
						t.Errorf("%s: the password changed", f.name)
					} else {
						t.Errorf("%s = %v, want %v", f.name, f.got, f.was)
					}
				}
			}
			if !maps.Equal(out.Params, in.Params) {
				t.Errorf("Params = %v, want %v", out.Params, in.Params)
			}

			// Catch-all: both sides go through the same FormatDSN, so any other field the swap drops
			// shows up as a difference without naming it in advance.
			want := in.Clone()
			want.DBName = scratch
			if want.FormatDSN() != out.FormatDSN() {
				t.Errorf("normalised configs differ (a field other than the ones named above changed)")
			}
		})
	}
}

// TestDeployAndVersionsAreNotDeclaredPostgresOnly pins the DECLARATION, which is the part of
// cleat#3994 that changes what a user is allowed to run. The dialect test above proves the code path
// works; this proves nobody has to be refused to reach it.
//
// Without this, reverting portedOn to {"postgres"} would leave every other test green: they call the
// functions directly, and requirePortedFor is what main calls first. That is the shape this file
// exists to avoid -- a green suite over a command nobody can run.
func TestDeployAndVersionsAreNotDeclaredPostgresOnly(t *testing.T) {
	for _, cmd := range []string{"deploy", "versions"} {
		for _, d := range []dialect{dialectPostgres, dialectMySQL, dialectMSSQL} {
			t.Run(cmd+"/"+d.name, func(t *testing.T) {
				_, stderr := withExitPanicOutput(t, func() { requirePortedFor(cmd, d) })
				if strings.Contains(stderr, "has not been ported") {
					t.Fatalf("`cleatctl %s` still refuses on %s.\n\nstderr:\n%s\n\n"+
						"deploy workflow and versions were measured working on MySQL 8.4 and SQL Server "+
						"2022 (cleat#3994); their SQL is the store's and engine.PluginNameRegistry's, both "+
						"dialect-aware. Only `deploy plugin` remains PostgreSQL-only, and it is restricted "+
						"separately.", cmd, d.name, stderr)
				}
			})
		}
	}
}
