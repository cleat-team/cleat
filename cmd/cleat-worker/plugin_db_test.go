package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/plugin"
	"github.com/lib/pq"
)

func TestValidatePluginDatabase(t *testing.T) {
	const valid = "postgres://localhost/plugins"
	const validMigrate = "postgresql://localhost/plugins"
	const urlRequirement = " requires a postgres:// or postgresql:// URL with a database name"
	for _, tc := range []struct {
		name, driver, shards, runtime, migrate, schema string
		conns                                          int
		uninstall                                      bool
		want                                           string
	}{
		{name: "empty", driver: "mysql"},
		{name: "runtime", driver: "postgres", runtime: valid, conns: 1},
		{name: "override", driver: "postgres", runtime: valid, migrate: validMigrate, conns: 1},
		{name: "sharded", driver: "mysql", shards: "shards.json", runtime: valid, conns: 1},
		{name: "mysql", driver: "mysql", runtime: valid, conns: 1, want: "require PostgreSQL"},
		{name: "sqlserver", driver: "mssql", runtime: valid, conns: 1, want: "require PostgreSQL"},
		{name: "override without runtime", driver: "postgres", migrate: valid, conns: 1, want: "--plugin-migrate-db requires --plugin-db"},
		{name: "malformed URL", driver: "postgres", runtime: "postgres://fake:sentinel@host/%", conns: 1, want: "--plugin-db" + urlRequirement},
		{name: "non-PostgreSQL URL", driver: "postgres", runtime: "mysql://localhost/plugins", conns: 1, want: "--plugin-db" + urlRequirement},
		{name: "single slash", driver: "postgres", runtime: "postgres:/plugins", conns: 1, want: "--plugin-db" + urlRequirement},
		{name: "no database", driver: "postgres", runtime: "postgres://localhost/", conns: 1, want: "--plugin-db" + urlRequirement},
		{name: "invalid override", driver: "postgres", runtime: valid, migrate: "postgres://localhost", conns: 1, want: "--plugin-migrate-db" + urlRequirement},
		{name: "zero connections", driver: "postgres", runtime: valid, want: "--plugin-db requires --max-plugin-connections > 0"},
		{name: "negative connections", driver: "postgres", runtime: valid, conns: -1, want: "--plugin-db requires --max-plugin-connections > 0"},
		{name: "migrate only is accepted", driver: "postgres", runtime: valid, migrate: validMigrate, conns: 1},
		{name: "uninstall", driver: "postgres", runtime: valid, conns: 1, uninstall: true, want: "plugin down-migrations are not yet routed to the plugin database"},
		{name: "schema ADMIN", driver: "postgres", runtime: valid, conns: 1, schema: "ADMIN", want: "--schema must be a lowercase unquoted PostgreSQL name"},
		{name: "schema Admin", driver: "postgres", runtime: valid, conns: 1, schema: "Admin", want: "--schema must be a lowercase"},
		{name: "schema admin", driver: "postgres", runtime: valid, conns: 1, schema: "admin", want: "--schema must be a lowercase"},
		{name: "schema cleat", driver: "postgres", runtime: valid, conns: 1, schema: "cleat", want: "--schema must be a lowercase"},
		{name: "schema MySchema", driver: "postgres", runtime: valid, conns: 1, schema: "MySchema", want: "--schema must be a lowercase"},
		{name: "schema pg_x", driver: "postgres", runtime: valid, conns: 1, schema: "pg_x", want: "--schema must be a lowercase"},
		{name: "schema select", driver: "postgres", runtime: valid, conns: 1, schema: "select", want: "reserved keyword"},
		{name: "schema user", driver: "postgres", runtime: valid, conns: 1, schema: "user", want: "reserved keyword"},
		{name: "schema join", driver: "postgres", runtime: valid, conns: 1, schema: "join", want: "reserved keyword"},
		{name: "schema loop", driver: "postgres", runtime: valid, conns: 1, schema: "loop", want: "reserved keyword"},
		{name: "schema p4879", driver: "postgres", runtime: valid, conns: 1, schema: "p4879"},
		{name: "schema selected", driver: "postgres", runtime: valid, conns: 1, schema: "selected"},
		{name: "search_path in URL", driver: "postgres", runtime: valid + "?search_path=x", conns: 1, want: "--plugin-db: the URL must not set search_path"},
		{name: "SEARCH_PATH in URL", driver: "postgres", runtime: valid + "?SEARCH_PATH=x", conns: 1, want: "must not set search_path"},
		{name: "options search_path", driver: "postgres", runtime: valid + "?options=-c%20search_path%3Dx", conns: 1, want: "must not set search_path"},
		{name: "migrate search_path", driver: "postgres", runtime: valid, migrate: validMigrate + "?search_path=x", conns: 1, want: "--plugin-migrate-db: the URL must not set search_path"},
		{name: "other options accepted", driver: "postgres", runtime: valid + "?options=-c%20statement_timeout%3D5s", conns: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := tc.schema
			if schema == "" {
				schema = "public"
			}
			err := validatePluginDatabase(tc.driver, tc.shards, tc.runtime, tc.migrate, schema, tc.conns, tc.uninstall)
			if tc.want == "" {
				if err != nil {
					t.Fatal("valid configuration refused")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "sentinel") {
				t.Fatalf("expected a credential-free refusal containing %q", tc.want)
			}
		})
	}
}

func TestPluginDatabaseIdentityComparison(t *testing.T) {
	engine := databaseIdentity{systemIdentifier: "1", databaseOID: "123"}
	runtime := databaseIdentity{systemIdentifier: "1", databaseOID: "456"}
	// A colliding OID cannot establish identity across clusters.
	otherCluster := databaseIdentity{systemIdentifier: "2", databaseOID: "456"}
	for _, tc := range []struct {
		name    string
		runtime databaseIdentity
		migrate *databaseIdentity
		want    string
	}{
		{"distinct database", runtime, nil, ""},
		{"same database", engine, nil, "same database as the engine"},
		{"different cluster", otherCluster, nil, "same PostgreSQL cluster"},
		{"matching override", runtime, &runtime, ""},
		{"override points at engine", runtime, &engine, "--plugin-migrate-db must name the same"},
		{"override points at other cluster", runtime, &otherCluster, "--plugin-migrate-db must name the same"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := comparePluginDatabaseIdentity(engine, tc.runtime, tc.migrate)
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("comparison error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPluginDatabaseProbeErrorOmitsCredentials(t *testing.T) {
	for _, tc := range []struct {
		name, flag string
		err        error
		want       string
	}{
		{"URL", "--plugin-db", errors.New("postgres://user:secret%20value@host/plugins"), "could not connect to or probe"},
		{"passwordless URL", "--plugin-db", errors.New("postgres://host/plugins"), "could not connect to or probe"},
		{"keyword DSN", "--db", errors.New("host=internal dbname=test password='secret value'"), "could not connect to or probe"},
		{"server message", "--plugin-migrate-db", &pq.Error{Code: "3D000", Message: "postgres://user:secret@host/plugins"}, "SQLSTATE 3D000"},
		{"permission denied", "--db", fmt.Errorf("wrapped: %w", &pq.Error{Code: "42501", Message: "secret value"}), "grant EXECUTE on pg_catalog.pg_control_system()"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := pluginDatabaseProbeError(tc.flag, tc.err).Error()
			if !strings.HasPrefix(msg, tc.flag+": ") || !strings.Contains(msg, tc.want) {
				t.Fatalf("expected %s diagnostic containing %q", tc.flag, tc.want)
			}
			for _, forbidden := range []string{"secret", "postgres://", "host=", "password="} {
				if strings.Contains(msg, forbidden) {
					t.Fatal("probe error retained connection details")
				}
			}
		})
	}
}

func TestPluginDatabaseDSNPinsSearchPath(t *testing.T) {
	for _, tc := range []struct{ in, schema, want string }{
		{"postgres://h/p", "public", "postgres://h/p?search_path=public"},
		{"postgres://h/p", "p4879", "postgres://h/p?search_path=p4879"},
		{"postgres://h/p?sslmode=disable", "p4879", "postgres://h/p?sslmode=disable&search_path=p4879"},
		// An unset --plugin-db must stay the one-database sentinel: main.go stores
		// the result as configuredPluginDSN, which every one-database branch tests against "".
		{"", "public", ""},
		{"", "p4879", ""},
	} {
		if got := pluginDatabaseDSN(tc.in, tc.schema); got != tc.want {
			t.Errorf("pluginDatabaseDSN(%q, %q) = %q, want %q", tc.in, tc.schema, got, tc.want)
		}
	}
}

func TestPluginInitRefusal(t *testing.T) {
	behind := plugin.PluginSchemaState{Pending: []string{"x v1"}}
	for _, tc := range []struct {
		history bool
		st      plugin.PluginSchemaState
		refuse  bool
	}{{false, behind, true}, {true, behind, false}, {false, plugin.PluginSchemaState{}, false}, {true, plugin.PluginSchemaState{}, false}} {
		err := pluginInitRefusal(tc.history, tc.st)
		if (err != nil) != tc.refuse {
			t.Errorf("history=%v behind=%v: err=%v", tc.history, tc.st.Behind(), err)
		}
		if err != nil {
			for _, w := range []string{"--migrate-only", "--plugin-db", "--plugin-migrate-db", "--max-plugin-connections"} {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("refusal does not name %s: %v", w, err)
				}
			}
		}
	}
}

func TestDescribePluginMigrationFailureCarriesNoDriverText(t *testing.T) {
	const sentinel = "synthetic-sentinel"
	pqe := func() *pq.Error {
		return &pq.Error{Code: "42501", Message: sentinel, Detail: sentinel, Hint: sentinel, Where: sentinel,
			Table: "t4879", Constraint: "c4879", Schema: "s4879", Routine: "r4879"}
	}
	urlErr := &url.Error{Op: "dial", URL: "postgres://u:" + sentinel + "@h/db", Err: errors.New("boom")}
	cases := map[string]error{
		"precondition":      &plugin.PreconditionError{Check: "owner", Detail: "d", Remedy: "r"},
		"bootstrap detail":  &plugin.BootstrapError{Step: "runtime-privileges", Detail: "cleat_app can INSERT x", Err: pqe()},
		"bootstrap no text": &plugin.BootstrapError{Step: "connect", Err: pqe()},
		"step":              &plugin.MigrationStepError{Plugin: "p", Version: 2, Step: "commit", Err: pqe()},
		"step own sql":      &plugin.MigrationStepError{Plugin: "p", Version: 2, Err: pqe()},
		"other pq":          fmt.Errorf("x: %w", pqe()),
		"other url":         urlErr,
	}
	for name, err := range cases {
		got := describePluginMigrationFailure(err, "--plugin-migrate-db")
		if strings.Contains(got, sentinel) {
			t.Errorf("%s leaked: %s", name, got)
		}
		if !strings.HasPrefix(got, "--plugin-migrate-db: ") {
			t.Errorf("%s: no target: %s", name, got)
		}
	}
	got := describePluginMigrationFailure(cases["step"], "--plugin-migrate-db")
	if !strings.Contains(got, " table=t4879 constraint=c4879 schema=s4879 routine=r4879") || !strings.Contains(got, "SQLSTATE 42501") ||
		!strings.Contains(got, "the plugin migration owner lacks a privilege") {
		t.Errorf("the object fields are not carried (known-positive): %s", got)
	}
	if got := pqObjectFields(&pq.Error{Table: "only"}); got != " table=only" {
		t.Errorf("empty fields rendered: %q", got)
	}
	// The worker prints exactly Detail for a skipped-B21 refusal, and adds no remedy tail.
	f := plugin.RuntimePrivilegeFinding{Role: "cleat_app", App: "cleat_app", Privilege: "CREATE", Kind: "database", Object: "cleat-4879-db", Direct: true, ObjectOwner: "dbowner4879"}
	rpe := &plugin.RuntimePrivilegeError{App: "cleat_app", Findings: []plugin.RuntimePrivilegeFinding{f}}
	be := &plugin.BootstrapError{Step: "runtime-privileges", Detail: rpe.Error(), Err: rpe}
	out := describePluginMigrationFailure(be, "--plugin-migrate-db")
	if out != "--plugin-migrate-db: plugin database bootstrap step runtime-privileges: "+rpe.Error() {
		t.Errorf("the worker added to Detail: %s", out)
	}
	for _, w := range []string{"the database owner dbowner4879", `REVOKE CREATE ON DATABASE "cleat-4879-db" FROM "cleat_app"`} {
		if !strings.Contains(out, w) {
			t.Errorf("lacks %q", w)
		}
	}
	for _, w := range []string{"revoked by --migrate-only", "run --migrate-only"} {
		if strings.Contains(out, w) {
			t.Errorf("promises %q", w)
		}
	}
}

func TestFormatPluginRuntimePrivilegeError(t *testing.T) {
	if formatPluginRuntimePrivilegeError(nil) != nil {
		t.Fatal("nil must stay nil")
	}
	rpe := &plugin.RuntimePrivilegeError{App: "cleat_app", Findings: []plugin.RuntimePrivilegeFinding{
		{Role: "cleat_app", App: "cleat_app", Privilege: "INSERT", Kind: "relation", Object: "public.plugin_migrations", Public: true, ObjectOwner: "o"},
		{Role: "cleat_app", App: "cleat_app", Privilege: "CREATE", Kind: "database", Object: "db", Direct: true, ObjectOwner: "o"}}}
	want := "--plugin-db: " + rpe.Error()
	if got := formatPluginRuntimePrivilegeError(rpe); got == nil || got.Error() != want {
		t.Errorf("got %v", got)
	}
	if got := formatPluginRuntimePrivilegeError(fmt.Errorf("x: %w", rpe)); got == nil || got.Error() != want {
		t.Errorf("wrapped: %v", got)
	}
	got := formatPluginRuntimePrivilegeError(&pq.Error{Code: "42501", Message: "synthetic-sentinel"})
	if got == nil || got.Error() != "--plugin-db: runtime privilege check failed (SQLSTATE 42501)" {
		t.Errorf("pq: %v", got)
	}
}

func TestAnyMigratingPlugin(t *testing.T) {
	if anyMigratingPlugin(nil) {
		t.Error("no plugins")
	}
}

// The stage checks read a pool nothing listens on: each error carries its stage
// and SQLSTATE-or-nothing, and never the driver's text or the URL's password.
func TestPluginDatabaseStageErrorsCarryNoDriverText(t *testing.T) {
	const sentinel = "synthetic-sentinel"
	db, err := sql.Open("postgres", "postgres://u:"+sentinel+"@127.0.0.1:1/x?sslmode=disable&connect_timeout=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	rows := map[string]error{
		"checkPluginRuntimeRole":       checkPluginRuntimeRole(ctx, db, "public", productionRuntimeRoles, false),
		"checkPluginRuntimeAccess":     checkPluginRuntimeAccess(ctx, db, "public"),
		"checkPluginRuntimePrivileges": checkPluginRuntimePrivileges(ctx, db, "public", "cleat_app"),
		"warnLegacyPluginTables":       warnLegacyPluginTables(ctx, db, "--db", func(string, ...any) {}),
		"checkNotAShard":               checkPluginDatabaseNotAShard(ctx, databaseIdentity{}, []shardMigrationTarget{{name: "a"}, {name: "s1", db: db}}),
		"verifyPluginSchema":           verifyPluginSchema(ctx, db, "--plugin-db", true, plugin.DialectPostgres, []*plugin.LoadedPlugin{migratingStub()}, "public"),
	}
	_, hist := pluginDatabaseHistory(ctx, db, "--plugin-migrate-db", "public")
	rows["pluginDatabaseHistory"] = hist
	_, st := pluginSchemaState(ctx, db, "--plugin-db", []*plugin.LoadedPlugin{migratingStub()}, "public")
	rows["pluginSchemaState"] = st
	for name, err := range rows {
		if err == nil {
			t.Errorf("%s: no error from an unreachable pool", name)
			continue
		}
		if strings.Contains(err.Error(), sentinel) || strings.Contains(err.Error(), "connection refused") {
			t.Errorf("%s leaked driver text: %v", name, err)
		}
	}
	// Negative control: the one-database text DOES carry the driver's words, so
	// this test can see what it forbids.
	if err := verifyPluginSchema(ctx, db, "--plugin-db", false, plugin.DialectPostgres, []*plugin.LoadedPlugin{migratingStub()}, "public"); err == nil ||
		!strings.Contains(err.Error(), "connection refused") {
		t.Errorf("negative control: %v", err)
	}
}

type migratingStubPlugin struct{ migs []plugin.Migration }

func (p migratingStubPlugin) Info() plugin.PluginInfo {
	return plugin.PluginInfo{Name: "stub4879", Version: "1.0.0"}
}
func (p migratingStubPlugin) Init(context.Context, *plugin.Environment) error { return nil }
func (p migratingStubPlugin) Migrations() []plugin.Migration                  { return p.migs }

func migratingStub() *plugin.LoadedPlugin {
	return &plugin.LoadedPlugin{Healthy: true, Plugin: migratingStubPlugin{migs: []plugin.Migration{{Version: 1, Up: "SELECT 1"}}}}
}

func TestAnyMigratingPluginRows(t *testing.T) {
	noMig := &plugin.LoadedPlugin{Healthy: true, Plugin: migratingStubPlugin{}}
	unhealthy := migratingStub()
	unhealthy.Healthy = false
	for name, tc := range map[string]struct {
		in   []*plugin.LoadedPlugin
		want bool
	}{
		"migration-less only": {[]*plugin.LoadedPlugin{noMig}, false},
		"unhealthy":           {[]*plugin.LoadedPlugin{unhealthy}, false},
		"one healthy":         {[]*plugin.LoadedPlugin{noMig, migratingStub()}, true},
	} {
		if anyMigratingPlugin(tc.in) != tc.want {
			t.Errorf("%s", name)
		}
	}
}
