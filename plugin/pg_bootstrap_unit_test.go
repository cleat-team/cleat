package plugin

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cleat-team/cleat/migrations"
)

func TestPluginBootstrapEntriesRunWhole(t *testing.T) {
	stmts := postgresPluginDatabaseBootstrap("public", defaultBootstrapRoles)
	var calls []string
	exec := func(ctx context.Context, q string, args ...any) (sql.Result, error) {
		calls = append(calls, q)
		return nil, nil
	}
	if err := runBootstrapStatements(context.Background(), exec, stmts); err != nil {
		t.Fatal(err)
	}
	if len(calls) != len(stmts) {
		t.Fatalf("%d calls for %d entries", len(calls), len(stmts))
	}
	for i := range stmts {
		if calls[i] != stmts[i].SQL {
			t.Errorf("entry %d (%s) was not executed byte for byte", i, stmts[i].Name)
		}
	}
	// Known-positive: these entries WOULD be cut by splitStatements.
	cut := map[string]bool{}
	for _, s := range stmts {
		if len(splitStatements(s.SQL)) > 1 {
			cut[s.Name] = true
		}
	}
	for _, n := range []string{"schema-plugin", "assert-tenant-set", "registry-pkey", "connect", "reconcile-tables", "reconcile-sequences", "reconcile-functions"} {
		if !cut[n] {
			t.Errorf("known-positive: splitStatements would not cut %s, so this test proves nothing about it", n)
		}
	}
	// Negative control: the splitting path records more calls than entries.
	calls = nil
	for _, s := range stmts {
		_ = execSQLStatements(context.Background(), exec, s.SQL)
	}
	if len(calls) <= len(stmts) {
		t.Errorf("negative control: execSQLStatements recorded %d calls for %d entries", len(calls), len(stmts))
	}
}

func TestPluginSchemaBehindErrorText(t *testing.T) {
	st := PluginSchemaState{Pending: []string{"a v1"}}
	plain := (&PluginSchemaBehindError{State: st}).Error()
	if !strings.Contains(plain, "cleat-worker --migrate-only --db <dsn> [--migrate-db <owner dsn>]\n\n") || strings.Contains(plain, "--plugin-db") {
		t.Errorf("the one-database text changed: %s", plain)
	}
	sep := (&PluginSchemaBehindError{State: st, PluginDatabase: true}).Error()
	for _, w := range []string{"--plugin-db", "--plugin-migrate-db", "a v1"} {
		if !strings.Contains(sep, w) {
			t.Errorf("separate text lacks %q: %s", w, sep)
		}
	}
}

func TestMigrationStepErrorTextIsUnchanged(t *testing.T) {
	base := errors.New("boom")
	rows := []struct {
		step string
		old  error
	}{
		{"check", fmt.Errorf("plugin %s migration v%d check: %w", "x", 2, base)},
		{"begin", fmt.Errorf("plugin %s migration v%d begin: %w", "x", 2, base)},
		{"record skip", fmt.Errorf("plugin %s migration v%d record skip: %w", "x", 2, base)},
		{"", fmt.Errorf("plugin %s migration v%d: %w", "x", 2, base)},
		{"tenant scoping", fmt.Errorf("plugin %s migration v%d tenant scoping: %w", "x", 2, base)},
		{"sweep grants", fmt.Errorf("plugin %s migration v%d sweep grants: %w", "x", 2, base)},
		{"register tables", fmt.Errorf("plugin %s migration v%d register tables: %w", "x", 2, base)},
		{"record", fmt.Errorf("plugin %s migration v%d record: %w", "x", 2, base)},
		{"restore search_path", fmt.Errorf("plugin %s migration v%d restore search_path: %w", "x", 2, base)},
		{"commit", fmt.Errorf("plugin %s migration v%d commit: %w", "x", 2, base)},
	}
	for _, r := range rows {
		got := &MigrationStepError{Plugin: "x", Version: 2, Step: r.step, Err: base}
		if got.Error() != r.old.Error() {
			t.Errorf("step %q: %q != %q", r.step, got.Error(), r.old.Error())
		}
		if !errors.Is(got, base) {
			t.Errorf("step %q does not unwrap", r.step)
		}
	}
}

var stepLiteral = regexp.MustCompile(`Step: "([^"]*)"`)

// stepsIn extracts the Step literals a MigrationStepError is built with.
func stepsIn(src string) []string {
	seen := map[string]bool{}
	for _, m := range stepLiteral.FindAllStringSubmatch(src, -1) {
		seen[m[1]] = true
	}
	var out []string
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func TestMigrationStepTextRowsCoverEveryStep(t *testing.T) {
	src, err := fs.ReadFile(migrationSourceFS(), "migration.go")
	if err != nil {
		t.Fatal(err)
	}
	var plugin []string
	for _, line := range strings.Split(string(src), "\n") {
		if strings.Contains(line, "&MigrationStepError{Plugin: name") {
			plugin = append(plugin, line)
		}
	}
	got := stepsIn(strings.Join(plugin, "\n"))
	want := []string{"", "begin", "check", "commit", "record", "record skip", "register tables", "restore search_path", "sweep grants", "tenant scoping"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("steps in migration.go %q != the rows of TestMigrationStepErrorTextIsUnchanged %q", got, want)
	}
	// Known-positive: the extractor sees a step the table lacks.
	extra := stepsIn(`&MigrationStepError{Plugin: name, Step: "begin"} &MigrationStepError{Plugin: name, Step: "novel"}`)
	if len(extra) != 2 {
		t.Errorf("the extractor missed a step: %q", extra)
	}
}

func TestValidPluginDatabaseSchema(t *testing.T) {
	for _, ok := range []string{"public", "p4879", "_x", strings.Repeat("a", 63), "selected", "users", "int", "data"} {
		if err := ValidPluginDatabaseSchema(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"ADMIN", "Admin", "admin", "Cleat", "cleat", "MySchema", "pg_x", "information_schema", strings.Repeat("a", 64), "a-b", "",
		"select", "table", "user", "order", "join", "left", "authorization", "loop", "foreach"} {
		err := ValidPluginDatabaseSchema(bad)
		if err == nil {
			t.Errorf("%q accepted", bad)
		} else if _, kw := pluginDatabaseSchemaKeywords[bad]; kw && !strings.Contains(err.Error(), bad) {
			t.Errorf("%q: the keyword error does not name it: %v", bad, err)
		}
	}
}

func TestPluginDatabaseSchemaKeywordsAreSortedLowercaseAndUnique(t *testing.T) {
	for w := range pluginDatabaseSchemaKeywords {
		if w != strings.ToLower(w) || w == "" {
			t.Errorf("keyword %q is not lowercase", w)
		}
	}
	src, err := fs.ReadFile(migrationSourceFS(), "pg_keywords.go")
	if err != nil {
		t.Fatal(err)
	}
	var lits []string
	for _, m := range regexp.MustCompile(`(?m)^\t"([^"]+)":\s+\{\},$`).FindAllStringSubmatch(string(src), -1) {
		lits = append(lits, m[1])
	}
	if !sort.StringsAreSorted(lits) {
		t.Errorf("the keyword literal is not sorted")
	}
	if len(lits) != len(pluginDatabaseSchemaKeywords) {
		t.Errorf("the literal has %d entries and the map %d: a duplicate key", len(lits), len(pluginDatabaseSchemaKeywords))
	}
}

func TestRuntimePrivilegeFindingRemedy(t *testing.T) {
	f := func(mod func(*RuntimePrivilegeFinding)) RuntimePrivilegeFinding {
		x := RuntimePrivilegeFinding{Role: "cleat_app", App: "cleat_app", Privilege: "INSERT", Kind: "relation", Object: "public.plugin_migrations", ObjectOwner: "owner1"}
		mod(&x)
		return x
	}
	cases := []struct {
		name string
		f    RuntimePrivilegeFinding
		has  []string
		not  []string
	}{
		{"direct relation", f(func(x *RuntimePrivilegeFinding) { x.Direct = true }), []string{"revoked by --migrate-only with --plugin-migrate-db"}, nil},
		{"direct schema", f(func(x *RuntimePrivilegeFinding) { x.Direct = true; x.Kind = "schema"; x.Object = "admin" }), []string{"revoked by --migrate-only"}, nil},
		{"direct database", f(func(x *RuntimePrivilegeFinding) { x.Direct = true; x.Kind = "database"; x.Object = "db1" }),
			[]string{"the database owner owner1", "only when its owner is, or can act as"}, []string{"revoked by --migrate-only"}},
		{"public only", f(func(x *RuntimePrivilegeFinding) { x.Public = true }), []string{"granted to PUBLIC", "owner1"}, []string{"revoked by --migrate-only"}},
		{"direct and public", f(func(x *RuntimePrivilegeFinding) { x.Direct = true; x.Public = true }), []string{"revoked by --migrate-only", "; and granted to PUBLIC"}, nil},
		{"inherited", f(func(x *RuntimePrivilegeFinding) {}), []string{"through an inherited role"}, nil},
		{"SET-able", f(func(x *RuntimePrivilegeFinding) { x.Role = "other" }), []string{"which cleat_app can SET ROLE to"}, nil},
		{"hyphenated database", f(func(x *RuntimePrivilegeFinding) { x.Direct = true; x.Kind = "database"; x.Object = "cleat-4879-db" }),
			[]string{`REVOKE CREATE ON DATABASE "cleat-4879-db" FROM "cleat_app"`}, nil},
		{"owner", f(func(x *RuntimePrivilegeFinding) { x.Direct = true; x.ObjectOwner = "cleat_app" }),
			[]string{"cleat_app owns relation public.plugin_migrations; transfer it to the plugin migration owner"}, []string{"REVOKE"}},
	}
	for _, c := range cases {
		got := c.f.Remedy()
		for _, w := range c.has {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %q lacks %q", c.name, got, w)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%s: %q contains %q", c.name, got, w)
			}
		}
	}
	e := &RuntimePrivilegeError{App: "cleat_app", Findings: []RuntimePrivilegeFinding{
		f(func(x *RuntimePrivilegeFinding) { x.Public = true }),
		f(func(x *RuntimePrivilegeFinding) {
			x.Direct = true
			x.Kind = "schema"
			x.Object = "admin"
			x.Privilege = "CREATE"
		})}}
	msg := e.Error()
	if !strings.Contains(msg, "cleat_app can INSERT public.plugin_migrations (granted to PUBLIC") ||
		!strings.Contains(msg, "cleat_app can CREATE schema admin (revoked by --migrate-only") || strings.HasSuffix(msg, ".") {
		t.Errorf("error text: %s", msg)
	}
}

func TestRunMigrationsRefusesPluginDatabaseOptionMisuse(t *testing.T) {
	// A non-nil *sql.DB that was never opened: touching it panics or errors.
	db := &sql.DB{}
	p := fakeMigratingPlugin("p")
	cases := []struct {
		name    string
		dialect Dialect
		core    []Migration
		opts    []MigrationOption
	}{
		{"mysql", DialectMySQL, nil, []MigrationOption{WithPostgresPluginDatabase()}},
		{"core migrations", DialectPostgres, []Migration{{Version: 1, Up: "SELECT 1"}}, []MigrationOption{WithPostgresPluginDatabase()}},
		{"ADMIN", DialectPostgres, nil, []MigrationOption{WithPostgresPluginDatabase(), WithSchema("ADMIN")}},
		{"select", DialectPostgres, nil, []MigrationOption{WithPostgresPluginDatabase(), WithSchema("select")}},
	}
	for _, c := range cases {
		err := RunMigrations(context.Background(), db, c.dialect, c.core, []*LoadedPlugin{p}, c.opts...)
		if err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
}

// --- drift ---

var commentBlock = regexp.MustCompile(`(?s)/\*.*?\*/`)

// stripLineComments removes -- comments, but not a -- inside a single-quoted
// literal: the function under comparison contains one, and a regexp that
// ignored quoting cut its message in half.
func stripLineComments(src string) string {
	var out []string
	for _, line := range strings.Split(src, "\n") {
		inQuote := false
		for i := 0; i < len(line); i++ {
			switch {
			case line[i] == '\'':
				inQuote = !inQuote
			case !inQuote && strings.HasPrefix(line[i:], "--"):
				line = line[:i]
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func normaliseSQL(s string) string { return strings.Join(strings.Fields(s), " ") }

// latestDefinition returns the LAST *.sql file (by name) that defines the
// routine, and its statement up to the closing $$.
func latestDefinition(fsys fs.FS, dir, routineRE string) (file, stmt string, err error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return "", "", err
	}
	var names []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	re := regexp.MustCompile(`(?is)CREATE\s+(?:OR\s+REPLACE\s+)?(?:FUNCTION|PROCEDURE)\s+` + routineRE)
	for _, n := range names {
		b, err := fs.ReadFile(fsys, dir+"/"+n)
		if err != nil {
			return "", "", err
		}
		src := stripLineComments(commentBlock.ReplaceAllString(string(b), ""))
		loc := re.FindStringIndex(src)
		if loc == nil {
			continue
		}
		rest := src[loc[0]:]
		open := strings.Index(rest, "$$")
		if open < 0 {
			continue
		}
		end := strings.Index(rest[open+2:], "$$")
		if end < 0 {
			continue
		}
		file, stmt = n, rest[:open+2+end+2]
	}
	if file == "" {
		return "", "", fmt.Errorf("no file in %s defines %s", dir, routineRE)
	}
	return file, stmt, nil
}

func TestPluginBootstrapAssertTenantSetMatchesTheNewestMigration(t *testing.T) {
	file, stmt, err := latestDefinition(migrations.FS, "postgres", `cleat\.assert_tenant_set\(`)
	if err != nil {
		t.Fatal(err)
	}
	if normaliseSQL(stmt) != normaliseSQL(assertTenantSetSQL) {
		t.Errorf("assertTenantSetSQL differs from the newest definition in %s:\nmigration: %s\nbootstrap: %s", file, normaliseSQL(stmt), normaliseSQL(assertTenantSetSQL))
	}
}

func TestLatestDefinitionPicksTheHighestNumberedFile(t *testing.T) {
	m := fstest.MapFS{
		"d/001_x.sql": {Data: []byte("CREATE FUNCTION f.r() RETURNS int AS $$ A $$;")},
		"d/150_y.sql": {Data: []byte("CREATE OR REPLACE FUNCTION f.r() RETURNS int AS $$ B $$;")},
		"d/200_z.sql": {Data: []byte("-- CREATE FUNCTION f.r() would be redefined here\n/* CREATE FUNCTION f.r() AS $$ C $$ */")},
	}
	file, stmt, err := latestDefinition(m, "d", `f\.r\(`)
	if err != nil || file != "150_y.sql" || !strings.Contains(stmt, "B") {
		t.Fatalf("got %q %q %v", file, stmt, err)
	}
}

func TestPluginBootstrapCarriesEveryPart(t *testing.T) {
	stmts := postgresPluginDatabaseBootstrap("public", defaultBootstrapRoles)
	want := []string{"schema-plugin", "history-table", "schema-cleat", "schema-admin", "assert-tenant-set", "registry-table", "registry-pkey",
		"connect", "schema-usage", "predicate-execute", "default-tables", "default-sequences", "default-functions",
		"reconcile-tables", "reconcile-sequences", "reconcile-functions", "history-readonly", "history-select",
		"registry-readonly", "registry-select", "revoke-create-schemas", "revoke-create-database"}
	if len(stmts) != len(want) {
		t.Fatalf("%d entries, want %d", len(stmts), len(want))
	}
	for i, w := range want {
		if stmts[i].Name != w || strings.TrimSpace(stmts[i].SQL) == "" {
			t.Errorf("entry %d is %q, want %q", i, stmts[i].Name, w)
		}
	}
	// B6 is the 001 block verbatim.
	b, _ := fs.ReadFile(migrations.FS, "postgres/001_schema.sql")
	if !strings.Contains(normaliseSQL(string(b)), normaliseSQL(stmts[6].SQL)) {
		t.Errorf("registry-pkey is no longer the block in 001_schema.sql")
	}
	if !strings.Contains(normaliseSQL(string(b)), normaliseSQL(stmts[5].SQL)) {
		t.Errorf("registry-table is no longer the statement in 001_schema.sql")
	}
}

// migrationSourceFS is this package's own source directory.
func migrationSourceFS() fs.FS { return os.DirFS(".") }
