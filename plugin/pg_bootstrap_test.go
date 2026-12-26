package plugin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"
)

// requireConfiguredPluginPostgres skips unless CLEAT_TEST_POSTGRES or CLEAT_TEST_DB is set.
// The tests that call it create roles and alter database ownership cluster-wide, so they
// never run against a server nobody pointed them at.
func requireConfiguredPluginPostgres(t *testing.T) {
	t.Helper()
	if _, configured := pluginTestPostgresDSN(t); !configured {
		t.Skip("CLEAT_TEST_POSTGRES / CLEAT_TEST_DB not set: this test creates cluster roles " +
			"and changes database ownership, so it runs only against an explicitly configured PostgreSQL")
	}
}

var pgBootstrapSeq atomic.Int64

// pluginDBFixture is one scratch plugin database with scratch roles. cleat_app
// and cleat_sweep are never touched.
type pluginDBFixture struct {
	t      *testing.T
	admin  *sql.DB // superuser, scratch database
	dbName string
	roles  bootstrapRoles
	owner  string // the plugin migration owner role
	other  string
	mid    string
	setonl string
	dbown  string // NOLOGIN role without CREATE on the database, for "owner lacks CREATE"
	pass   string
	owndb  *sql.DB // logged in as owner
}

func (f *pluginDBFixture) dsnFor(user string) string {
	f.t.Helper()
	adminDSN, _ := pluginTestPostgresDSN(f.t)
	u, err := url.Parse(adminDSN)
	if err != nil {
		f.t.Fatalf("parse DSN: %v", err)
	}
	u.User = url.UserPassword(user, f.pass)
	u.Path = "/" + f.dbName
	return u.String()
}

func (f *pluginDBFixture) open(user string) *sql.DB {
	f.t.Helper()
	db, err := sql.Open("postgres", f.dsnFor(user))
	if err != nil {
		f.t.Fatalf("open as %s: %v", user, err)
	}
	f.t.Cleanup(func() { db.Close() })
	if err := db.Ping(); err != nil {
		f.t.Fatalf("connect as %s: %v", user, err)
	}
	return db
}

func (f *pluginDBFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.admin.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

func (f *pluginDBFixture) scalarBool(q string, args ...any) bool {
	f.t.Helper()
	var b bool
	if err := f.admin.QueryRow(q, args...).Scan(&b); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
	return b
}

// newPluginDBFixture creates the scratch roles first (so their cleanup runs
// LAST), then a database owned by the migration owner (whose cleanup, registered
// by newPluginScratchDB, runs first), and wires the runtime membership.
func newPluginDBFixture(t *testing.T) *pluginDBFixture {
	t.Helper()
	requireConfiguredPluginPostgres(t)
	n := pgBootstrapSeq.Add(1)
	tag := fmt.Sprintf("%d_%d", time.Now().UnixNano()%1000000000, n)
	f := &pluginDBFixture{t: t, pass: "pw4879scratch"}
	f.dbName = "cleat4879s3_" + tag
	f.roles = bootstrapRoles{App: "cleat4879s3_app_" + tag, Sweep: "cleat4879s3_sweep_" + tag}
	f.owner = "cleat4879s3_owner_" + tag
	f.other = "cleat4879s3_other_" + tag
	f.mid = "cleat4879s3_mid_" + tag
	f.setonl = "cleat4879s3_setonly_" + tag
	f.dbown = "cleat4879s3_dbown_" + tag

	adminDSN, _ := pluginTestPostgresDSN(t)
	roleAdmin, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatalf("open admin: %v", err)
	}
	t.Cleanup(func() { roleAdmin.Close() })
	if err := roleAdmin.Ping(); err != nil {
		t.Fatalf("configured postgres unreachable: %v", err)
	}
	all := []string{f.roles.App, f.roles.Sweep, f.owner, f.other, f.mid, f.setonl, f.dbown}
	// Registered BEFORE the database, so it runs AFTER the database is dropped.
	t.Cleanup(func() {
		for _, r := range all {
			if _, err := roleAdmin.Exec("DROP ROLE IF EXISTS " + r); err != nil {
				t.Errorf("drop scratch role %s: %v", r, err)
			}
		}
	})
	for _, r := range []string{f.roles.App, f.owner, f.other, f.mid, f.setonl} {
		if _, err := roleAdmin.Exec(fmt.Sprintf("CREATE ROLE %s LOGIN PASSWORD '%s'", r, f.pass)); err != nil {
			t.Fatalf("create role %s: %v", r, err)
		}
	}
	if _, err := roleAdmin.Exec("CREATE ROLE " + f.roles.Sweep + " NOLOGIN"); err != nil {
		t.Fatalf("create sweep role: %v", err)
	}
	if _, err := roleAdmin.Exec("CREATE ROLE " + f.dbown + " NOLOGIN"); err != nil {
		t.Fatalf("create database-owner role: %v", err)
	}
	for _, q := range []string{
		"ALTER ROLE " + f.roles.App + " NOINHERIT",
		"GRANT " + f.roles.Sweep + " TO " + f.roles.App + " WITH INHERIT FALSE, SET TRUE",
		"GRANT " + f.roles.Sweep + " TO " + f.owner + " WITH INHERIT FALSE, SET TRUE",
	} {
		if _, err := roleAdmin.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	f.admin = newPluginScratchDB(t, f.dbName)
	f.exec("ALTER DATABASE " + f.dbName + " OWNER TO " + f.owner)
	f.owndb = f.open(f.owner)
	return f
}

func fakeMigratingPlugin(name string) *LoadedPlugin {
	return loaded(name, Migration{Version: 1, Up: `CREATE TABLE IF NOT EXISTS p4879_t (id int)`})
}

func (f *pluginDBFixture) run(schema string, plugins ...*LoadedPlugin) error {
	if len(plugins) == 0 {
		plugins = []*LoadedPlugin{fakeMigratingPlugin("p4879")}
	}
	return RunMigrations(context.Background(), f.owndb, DialectPostgres, nil, plugins,
		WithSchema(schema), WithPostgresPluginDatabase(), withBootstrapRoles(f.roles))
}

func (f *pluginDBFixture) runOK(schema string, plugins ...*LoadedPlugin) {
	f.t.Helper()
	if err := f.run(schema, plugins...); err != nil {
		f.t.Fatalf("RunMigrations on a plugin database (schema %s): %v", schema, err)
	}
}

func (f *pluginDBFixture) check(schema string) error {
	return CheckRuntimePrivileges(context.Background(), f.admin, schema, f.roles.App)
}

func TestPluginDatabaseBootstrapRunsAgainstARealServer(t *testing.T) {
	f := newPluginDBFixture(t)
	f.exec("REVOKE CONNECT ON DATABASE " + f.dbName + " FROM PUBLIC")
	f.runOK("public")
	if !f.scalarBool(`SELECT has_database_privilege($1, current_database(), 'CONNECT')`, f.roles.App) {
		t.Errorf("B7: the runtime role cannot CONNECT after the bootstrap")
	}
	if !f.scalarBool(`SELECT to_regclass('public.plugin_migrations') IS NOT NULL AND to_regclass('admin.plugin_tables') IS NOT NULL AND to_regclass('public.p4879_t') IS NOT NULL`) {
		t.Errorf("history, registry or plugin table missing")
	}
	// App grants on the plugin table come from default privileges (B10).
	if !f.scalarBool(`SELECT has_table_privilege($1, 'public.p4879_t', 'INSERT')`, f.roles.App) {
		t.Errorf("the runtime role has no DML on a plugin table")
	}
	if f.scalarBool(`SELECT has_table_privilege($1, 'public.plugin_migrations', 'INSERT')`, f.roles.App) ||
		!f.scalarBool(`SELECT has_table_privilege($1, 'public.plugin_migrations', 'SELECT')`, f.roles.App) {
		t.Errorf("history is not read-only for the runtime role")
	}
	// A rerun is idempotent.
	f.runOK("public")
}

func TestPluginDatabaseRunWithNoMigratingPluginsCreatesNothing(t *testing.T) {
	f := newPluginDBFixture(t)
	noMig := loaded("nomig")
	unhealthy := fakeMigratingPlugin("unhealthy")
	unhealthy.Healthy = false
	f.runOK("p4879", noMig, unhealthy)
	if f.scalarBool(`SELECT to_regnamespace('p4879') IS NOT NULL OR to_regnamespace('cleat') IS NOT NULL OR to_regnamespace('admin') IS NOT NULL`) {
		t.Errorf("a run with no migrating plugin created a schema")
	}
}

func TestPluginDatabaseBootstrapIsAtomic(t *testing.T) {
	f := newPluginDBFixture(t)
	ctx := context.Background()
	const schema = "p4879a"

	// 1. Preconditions fail, and nothing was created first.
	f.exec("REVOKE " + f.roles.Sweep + " FROM " + f.roles.App)
	err := f.run(schema)
	var pe *PreconditionError
	if !errors.As(err, &pe) || pe.Check != "runtime-membership" {
		t.Fatalf("want a runtime-membership PreconditionError, got %v", err)
	}
	if f.scalarBool(`SELECT to_regnamespace($1) IS NOT NULL`, schema) {
		t.Fatalf("a refused precondition created the schema")
	}
	f.exec("GRANT " + f.roles.Sweep + " TO " + f.roles.App + " WITH INHERIT FALSE, SET TRUE")

	// 2. A failing final entry rolls everything back.
	conn, release, err := pluginDatabaseSession(ctx, f.owndb, schema)
	if err != nil {
		t.Fatal(err)
	}
	stmts := append(postgresPluginDatabaseBootstrap(schema, f.roles), bootstrapStatement{"injected", "SELECT 1/0"})
	err = runBootstrapTx(ctx, conn, stmts, schema, f.roles)
	release()
	var be *BootstrapError
	if !errors.As(err, &be) || be.Step != "injected" {
		t.Fatalf("want a BootstrapError at step injected, got %v", err)
	}
	if f.scalarBool(`SELECT to_regnamespace($1) IS NOT NULL OR to_regnamespace('cleat') IS NOT NULL OR to_regnamespace('admin') IS NOT NULL`, schema) {
		t.Errorf("a failed bootstrap left a schema behind")
	}
	if f.scalarBool(`SELECT EXISTS (SELECT 1 FROM pg_default_acl a JOIN pg_namespace n ON n.oid = a.defaclnamespace WHERE n.nspname = $1)`, schema) {
		t.Errorf("a failed bootstrap left default privileges")
	}

	// 3. Success, then a rerun that fails after the reconcile and before the revoke.
	f.runOK(schema)
	f.exec(fmt.Sprintf("GRANT INSERT ON %s.plugin_migrations TO %s", schema, f.roles.App))
	conn, release, err = pluginDatabaseSession(ctx, f.owndb, schema)
	if err != nil {
		t.Fatal(err)
	}
	all := postgresPluginDatabaseBootstrap(schema, f.roles)
	var withFail []bootstrapStatement
	for _, s := range all {
		if s.Name == "history-readonly" {
			withFail = append(withFail, bootstrapStatement{"injected", "SELECT 1/0"})
		}
		withFail = append(withFail, s)
	}
	err = runBootstrapTx(ctx, conn, withFail, schema, f.roles)
	release()
	if !errors.As(err, &be) || be.Step != "injected" {
		t.Fatalf("want injected failure, got %v", err)
	}
	if !f.scalarBool(fmt.Sprintf(`SELECT has_table_privilege($1, '%s.plugin_migrations', 'INSERT')`, schema), f.roles.App) {
		t.Errorf("the revoke survived a rolled-back bootstrap")
	}

	// 4. A clean run revokes it.
	f.runOK(schema)
	if f.scalarBool(fmt.Sprintf(`SELECT has_table_privilege($1, '%s.plugin_migrations', 'INSERT')`, schema), f.roles.App) ||
		!f.scalarBool(fmt.Sprintf(`SELECT has_table_privilege($1, '%s.plugin_migrations', 'SELECT')`, schema), f.roles.App) {
		t.Errorf("history grants not reconciled to read-only")
	}

	// 5. A rerun by a schema owner without database CREATE (settles the B0 guard's premise).
	f.exec("ALTER DATABASE " + f.dbName + " OWNER TO " + f.dbown)
	if f.scalarBool(`SELECT has_database_privilege($1, current_database(), 'CREATE')`, f.owner) {
		t.Fatalf("precondition: the owner still has database CREATE")
	}
	f.runOK(schema)
}

func TestPluginDatabaseBootstrapRefusesIndirectRuntimeWrites(t *testing.T) {
	f := newPluginDBFixture(t)
	f.runOK("public")
	if err := f.check("public"); err != nil {
		t.Fatalf("negative control: a clean database reports %v", err)
	}
	app, mid, setonly := f.roles.App, f.mid, f.setonl
	rows := []struct {
		name, grant, undo, want, remedy string
	}{
		{"PUBLIC", "GRANT INSERT ON public.plugin_migrations TO PUBLIC", "REVOKE INSERT ON public.plugin_migrations FROM PUBLIC",
			app + " can INSERT public.plugin_migrations", "granted to PUBLIC"},
		{"inherited column-level",
			"GRANT UPDATE (table_name) ON admin.plugin_tables TO " + mid + "; GRANT " + mid + " TO " + app + " WITH INHERIT TRUE",
			"REVOKE " + mid + " FROM " + app + "; REVOKE UPDATE (table_name) ON admin.plugin_tables FROM " + mid,
			app + " can UPDATE admin.plugin_tables", "through an inherited role"},
		{"SET-able role",
			"GRANT DELETE ON public.plugin_migrations TO " + setonly + "; GRANT " + setonly + " TO " + app + " WITH INHERIT FALSE, SET TRUE",
			"REVOKE " + setonly + " FROM " + app + "; REVOKE DELETE ON public.plugin_migrations FROM " + setonly,
			setonly + " can DELETE public.plugin_migrations", "which " + app + " can SET ROLE to"},
		{"CREATE to PUBLIC on a managed schema", "GRANT CREATE ON SCHEMA admin TO PUBLIC", "REVOKE CREATE ON SCHEMA admin FROM PUBLIC",
			app + " can CREATE schema admin", "granted to PUBLIC"},
		{"CREATE through an inherited role",
			"GRANT CREATE ON SCHEMA public TO " + mid + "; GRANT " + mid + " TO " + app + " WITH INHERIT TRUE",
			"REVOKE " + mid + " FROM " + app + "; REVOKE CREATE ON SCHEMA public FROM " + mid,
			app + " can CREATE schema public", "through an inherited role"},
		{"database CREATE to PUBLIC", "GRANT CREATE ON DATABASE " + f.dbName + " TO PUBLIC", "REVOKE CREATE ON DATABASE " + f.dbName + " FROM PUBLIC",
			app + " can CREATE database " + f.dbName, "granted to PUBLIC"},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f.t = t
			before := f.scalarBool(`SELECT has_table_privilege($1, 'public.plugin_migrations', 'SELECT')`, app)
			f.exec(r.grant)
			err := f.run("public")
			var be *BootstrapError
			if !errors.As(err, &be) || be.Step != "runtime-privileges" {
				t.Fatalf("want a runtime-privileges BootstrapError, got %v", err)
			}
			if !strings.Contains(be.Detail, r.want) || !strings.Contains(be.Detail, r.remedy) {
				t.Errorf("Detail %q lacks %q or %q", be.Detail, r.want, r.remedy)
			}
			if strings.Contains(be.Detail, "revoked by --migrate-only") {
				t.Errorf("an unfixable grant promises --migrate-only: %s", be.Detail)
			}
			if got := f.scalarBool(`SELECT has_table_privilege($1, 'public.plugin_migrations', 'SELECT')`, app); got != before {
				t.Errorf("the refused run changed the database")
			}
			f.exec(r.undo)
			if err := f.run("public"); err != nil {
				t.Errorf("rerun after removing the grant: %v", err)
			}
		})
	}
}

func TestPluginDatabaseBootstrapReconcilesDirectRuntimeGrants(t *testing.T) {
	f := newPluginDBFixture(t)
	f.runOK("public")
	app := f.roles.App
	f.exec("GRANT INSERT, UPDATE, DELETE ON public.plugin_migrations, admin.plugin_tables TO " + app)
	f.exec("GRANT CREATE ON SCHEMA public, cleat, admin TO " + app)
	f.exec("GRANT CREATE ON DATABASE " + f.dbName + " TO " + app)
	var rpe *RuntimePrivilegeError
	if err := f.check("public"); !errors.As(err, &rpe) || len(rpe.Findings) < 8 {
		t.Fatalf("known-positive: the direct grants are not all visible: %v", err)
	}
	f.runOK("public") // the owner is the database owner, so B20 and B21 both run
	if err := f.check("public"); err != nil {
		t.Fatalf("after the reconcile: %v", err)
	}

	t.Run("skipped-B21", func(t *testing.T) {
		g := newPluginDBFixture(t)
		const schema = "p4879r"
		g.runOK(schema)
		g.exec("ALTER DATABASE " + g.dbName + " OWNER TO " + g.dbown)
		g.exec("GRANT CREATE ON DATABASE " + g.dbName + " TO " + g.roles.App)
		g.exec("GRANT CREATE ON SCHEMA " + schema + " TO " + g.roles.App)
		if g.scalarBool(`SELECT has_database_privilege($1, current_database(), 'CREATE')`, g.owner) {
			t.Fatalf("precondition: the owner can still CREATE on the database")
		}
		conn, release, err := pluginDatabaseSession(context.Background(), g.owndb, schema)
		if err != nil {
			t.Fatal(err)
		}
		perr := checkPostgresPluginDatabasePreconditions(context.Background(), conn, g.roles, schema)
		release()
		if perr != nil {
			t.Fatalf("preconditions must pass before B21 is measured: %v", perr)
		}
		err = g.run(schema)
		var be *BootstrapError
		var rpe *RuntimePrivilegeError
		if !errors.As(err, &be) || be.Step != "runtime-privileges" || !errors.As(err, &rpe) {
			t.Fatalf("want runtime-privileges refusal, got %v", err)
		}
		if len(rpe.Findings) != 1 || rpe.Findings[0].Kind != "database" || !rpe.Findings[0].Direct || rpe.Findings[0].ObjectOwner != g.dbown {
			t.Fatalf("findings: %+v", rpe.Findings)
		}
		msg := rpe.Error()
		if !strings.Contains(msg, "the database owner "+g.dbown) || strings.Contains(msg, "revoked by --migrate-only") {
			t.Errorf("remedy text: %s", msg)
		}
		if !g.scalarBool(`SELECT has_schema_privilege($1, $2, 'CREATE')`, g.roles.App, schema) {
			t.Errorf("B20's revoke survived the rollback")
		}
		g.exec(fmt.Sprintf("REVOKE CREATE ON DATABASE %s FROM %s", pq.QuoteIdentifier(g.dbName), pq.QuoteIdentifier(g.roles.App)))
		g.runOK(schema)
	})
}

func TestCheckRuntimePrivilegesCleanAndColumnOnly(t *testing.T) {
	f := newPluginDBFixture(t)
	f.runOK("public")
	if err := f.check("public"); err != nil {
		t.Fatalf("clean database: %v", err)
	}
	f.exec("GRANT UPDATE (table_name) ON admin.plugin_tables TO " + f.roles.App)
	if f.scalarBool(`SELECT has_table_privilege($1, 'admin.plugin_tables', 'UPDATE')`, f.roles.App) ||
		!f.scalarBool(`SELECT has_any_column_privilege($1, 'admin.plugin_tables', 'UPDATE')`, f.roles.App) {
		t.Fatalf("precondition: not a column-only grant")
	}
	var rpe *RuntimePrivilegeError
	if err := f.check("public"); !errors.As(err, &rpe) || len(rpe.Findings) != 1 || !rpe.Findings[0].Direct || rpe.Findings[0].Privilege != "UPDATE" {
		t.Fatalf("want one direct UPDATE finding, got %v", err)
	}
	f.runOK("public")
	if err := f.check("public"); err != nil {
		t.Fatalf("after the table-level revoke: %v", err)
	}
	f.exec("GRANT UPDATE (table_name) ON admin.plugin_tables TO PUBLIC")
	if err := f.check("public"); !errors.As(err, &rpe) || !rpe.Findings[0].Public || rpe.Findings[0].Direct {
		t.Fatalf("want a PUBLIC-only finding, got %v", err)
	}
}

// The runtime role itself calls the check, with no USAGE on the schema.
func TestCheckRuntimePrivilegesAsTheRuntimeRole(t *testing.T) {
	f := newPluginDBFixture(t)
	const schema = "p4879u"
	f.runOK(schema)
	f.exec("REVOKE USAGE ON SCHEMA " + schema + " FROM PUBLIC, " + f.roles.App)
	if f.scalarBool(`SELECT has_schema_privilege($1, $2, 'USAGE')`, f.roles.App, schema) {
		t.Fatalf("precondition: the runtime role still has USAGE")
	}
	appDB := f.open(f.roles.App)
	if err := CheckRuntimePrivileges(context.Background(), appDB, schema, f.roles.App); err != nil {
		t.Fatalf("as the runtime role without USAGE: %v", err)
	}
	f.exec("GRANT INSERT ON " + schema + ".plugin_migrations TO PUBLIC")
	var rpe *RuntimePrivilegeError
	if err := CheckRuntimePrivileges(context.Background(), appDB, schema, f.roles.App); !errors.As(err, &rpe) ||
		!strings.Contains(rpe.Error(), f.roles.App+" can INSERT "+schema+".plugin_migrations") {
		t.Fatalf("known-positive not visible without USAGE: %v", err)
	}
}

func TestPluginDatabaseSchemaKeywordsCoverTheServer(t *testing.T) {
	requireConfiguredPluginPostgres(t)
	dsn, _ := pluginTestPostgresDSN(t)
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(`SELECT word FROM pg_get_keywords() WHERE catcode IN ('R','T')`)
	if err != nil {
		t.Fatalf("read keywords: %v", err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var w string
		if err := rows.Scan(&w); err != nil {
			t.Fatal(err)
		}
		seen[w] = true
		if _, ok := pluginDatabaseSchemaKeywords[w]; !ok {
			var v string
			_ = db.QueryRow(`SHOW server_version`).Scan(&v)
			t.Errorf("server %s reserves %q, which pluginDatabaseSchemaKeywords lacks", v, w)
		}
	}
	if !seen["select"] || !seen["join"] {
		t.Fatalf("known-positive: the query returned %d words without select and join", len(seen))
	}
}

func TestPluginDatabaseBootstrapAcceptsNonReservedKeywordSchemas(t *testing.T) {
	for _, schema := range []string{"int", "data"} {
		t.Run(schema, func(t *testing.T) {
			f := newPluginDBFixture(t)
			f.runOK(schema)
			if !f.scalarBool(`SELECT to_regclass($1 || '.plugin_migrations') IS NOT NULL`, schema) {
				t.Errorf("%s.plugin_migrations does not exist", schema)
			}
		})
	}
	t.Run("select is refused and nothing is created", func(t *testing.T) {
		f := newPluginDBFixture(t)
		if err := f.run("select"); err == nil || !strings.Contains(err.Error(), "reserved keyword") {
			t.Fatalf("want the keyword refusal, got %v", err)
		}
		if f.scalarBool(`SELECT to_regnamespace('"select"') IS NOT NULL`) {
			t.Errorf("the refused run created schema select")
		}
		// The known-negative: the same name straight to the session is a syntax error.
		_, release, err := pluginDatabaseSession(context.Background(), f.owndb, "select")
		if release != nil {
			release()
		}
		var pqe *pq.Error
		if !errors.As(err, &pqe) || pqe.Code != "42601" {
			t.Errorf("the reason the rule exists: want SQLSTATE 42601, got %v", err)
		}
	})
}

func TestPluginDatabasePreconditions(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *pluginDBFixture)
		as    func(f *pluginDBFixture) string // role to SET ROLE to; default owner
		roles func(f *pluginDBFixture) bootstrapRoles
		check string
		text  string
	}{
		{name: "ok"},
		{name: "missing sweep role", roles: func(f *pluginDBFixture) bootstrapRoles {
			return bootstrapRoles{App: f.roles.App, Sweep: f.roles.Sweep + "_nope"}
		}, check: "roles", text: "apply the engine migrations first"},
		{name: "app has BYPASSRLS", setup: func(f *pluginDBFixture) { f.exec("ALTER ROLE " + f.roles.App + " BYPASSRLS") }, check: "roles", text: "BYPASSRLS"},
		{name: "not a member", setup: func(f *pluginDBFixture) { f.exec("REVOKE " + f.roles.Sweep + " FROM " + f.roles.App) },
			check: "runtime-membership", text: "WITH INHERIT FALSE, SET TRUE"},
		{name: "inherits", setup: func(f *pluginDBFixture) {
			f.exec("GRANT " + f.roles.Sweep + " TO " + f.roles.App + " WITH INHERIT TRUE")
			f.exec("ALTER ROLE " + f.roles.App + " INHERIT")
		}, check: "runtime-membership", text: "without SET ROLE"},
		{name: "inherits through a chain", setup: func(f *pluginDBFixture) {
			f.exec("REVOKE " + f.roles.Sweep + " FROM " + f.roles.App)
			f.exec("ALTER ROLE " + f.roles.App + " INHERIT")
			f.exec("GRANT " + f.mid + " TO " + f.roles.App + " WITH INHERIT TRUE")
			f.exec("GRANT " + f.roles.Sweep + " TO " + f.mid + " WITH INHERIT TRUE")
		}, check: "runtime-membership", text: "without SET ROLE"},
		{name: "cannot SET", setup: func(f *pluginDBFixture) {
			f.exec("REVOKE " + f.roles.Sweep + " FROM " + f.roles.App)
			f.exec("GRANT " + f.roles.Sweep + " TO " + f.roles.App + " WITH INHERIT FALSE, SET FALSE")
		}, check: "runtime-membership", text: "WITH SET TRUE"},
		{name: "ADMIN OPTION on sweep", setup: func(f *pluginDBFixture) {
			f.exec("REVOKE " + f.roles.Sweep + " FROM " + f.roles.App)
			f.exec("GRANT " + f.roles.Sweep + " TO " + f.roles.App + " WITH INHERIT FALSE, SET TRUE, ADMIN TRUE")
		}, check: "runtime-membership", text: "ADMIN OPTION"},
		{name: "owner is app", setup: func(f *pluginDBFixture) { f.exec("GRANT " + f.roles.App + " TO " + f.owner) }, as: func(f *pluginDBFixture) string { return f.roles.App }, check: "owner", text: "distinct owner"},
		{name: "owner cannot SET sweep", setup: func(f *pluginDBFixture) { f.exec("REVOKE " + f.roles.Sweep + " FROM " + f.owner) },
			check: "owner-sweep", text: "eventtriggers"},
		{name: "owner lacks CREATE", setup: func(f *pluginDBFixture) { f.exec("ALTER DATABASE " + f.dbName + " OWNER TO " + f.dbown) },
			check: "owner-create", text: "PostgreSQL 16 or later"},
		{name: "foreign-owned object", setup: func(f *pluginDBFixture) {
			f.exec("GRANT CREATE ON SCHEMA public TO " + f.other)
			f.exec("SET ROLE " + f.other + "; CREATE TABLE public.t4879foreign (id int); RESET ROLE")
		}, check: "foreign-owner", text: "public.t4879foreign ("},
		{name: "extension member is not foreign", setup: func(f *pluginDBFixture) {
			var n int
			if err := f.admin.QueryRow(`SELECT count(*) FROM pg_available_extensions WHERE name = 'pg_trgm'`).Scan(&n); err != nil || n == 0 {
				f.t.Fatalf("pg_trgm is not available on this server (contrib missing?): %v", err)
			}
			f.exec("CREATE EXTENSION pg_trgm SCHEMA public")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newPluginDBFixture(t)
			if c.setup != nil {
				c.setup(f)
			}
			roles := f.roles
			if c.roles != nil {
				roles = c.roles(f)
			}
			conn, err := f.owndb.Conn(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			if c.as != nil {
				// A pinned connection that acts as another role.
				if _, err := conn.ExecContext(context.Background(), "SET ROLE "+c.as(f)); err != nil {
					t.Fatalf("fixture: owner cannot SET ROLE %s: %v", c.as(f), err)
				}
			}
			err = checkPostgresPluginDatabasePreconditions(context.Background(), conn, roles, "public")
			if c.check == "" {
				if err != nil {
					t.Fatalf("want nil, got %v", err)
				}
				return
			}
			var pe *PreconditionError
			if !errors.As(err, &pe) || pe.Check != c.check || !strings.Contains(err.Error(), c.text) {
				t.Fatalf("want check %q with %q, got %v", c.check, c.text, err)
			}
		})
	}
}
