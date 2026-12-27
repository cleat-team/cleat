package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/lib/pq"
)

func TestMain(m *testing.M) {
	os.Exit(runEngineTests(m, os.Stderr))
}

// runEngineTests takes the test runner and the warning writer as parameters so
// a test can drive the same path TestMain takes with an unusable maintenance
// database (TestTheEngineSuiteRunsItsTestsWhenTheMaintenanceDatabaseIsUnusable).
func runEngineTests(m interface{ Run() int }, warnings io.Writer) int {
	flag.Parse()
	if flag.Lookup("test.list").Value.String() != "" {
		return m.Run()
	}

	release, err := lockEnginePostgresSuite(warnings)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer release()

	code := m.Run()
	if code == 0 {
		if err := testutil.DropThisRunsSuiteDatabases(); err != nil {
			fmt.Fprintf(os.Stderr, "drop engine suite databases: %v\n", err)
		}
	}
	return code
}

// The engine exercises cluster-wide tenant roles, lock probes and transaction
// horizons. Hold a session lock on the maintenance database across the tests
// and their cleanup so engine binaries using different base databases still
// contend on the same lock. Keep this key distinct from the migration lock.
func lockEnginePostgresSuite(warnings io.Writer) (func(), error) {
	const lockID = 0x4274_0001
	// Use lib/pq's parser so URL options, keyword quoting and connection
	// parameters are interpreted exactly as for the suite's normal connection.
	config, err := pq.NewConfig(testutil.PostgresTestDSN())
	if err != nil {
		// Parser errors can embed the original DSN, including its password.
		return warnEngineSuiteUnlocked(warnings, "could not parse PostgreSQL connection settings")
	}
	config.Database = "postgres"
	config.ApplicationName = testutil.EngineSuiteLockApplicationName
	endpoint := net.JoinHostPort(config.Host, strconv.Itoa(int(config.Port)))
	const connectTimeout = 5 * time.Second
	if config.ConnectTimeout <= 0 || config.ConnectTimeout > connectTimeout {
		config.ConnectTimeout = connectTimeout
	}
	// The pinned lib/pq returns nil here, but the API permits a configuration error.
	connector, err := pq.NewConnectorConfig(config)
	if err != nil {
		return warnEngineSuiteUnlocked(warnings, "could not configure the PostgreSQL maintenance connection")
	}
	db := sql.OpenDB(connector)

	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	conn, err := db.Conn(ctx)
	if err != nil {
		detail := engineSuiteLockErrorDetail(ctx, err)
		cancel()
		_ = db.Close()
		return warnEngineSuiteUnlocked(warnings, fmt.Sprintf("could not connect to the PostgreSQL maintenance database at %q%s", endpoint, detail))
	}
	cancel()
	release := func() {
		_ = conn.Close()
		_ = db.Close()
	}

	// TestMain acquires before m.Run starts Go's test timeout. Bound the
	// separate wait with room for three preceding suites of about eleven minutes each.
	ctx, cancel = context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		release()
		// A reachable maintenance database can have another suite holding the
		// lock. Keep a failed acquisition from starting a competing suite.
		return nil, fmt.Errorf("acquire PostgreSQL engine suite lock at %q%s", endpoint, engineSuiteLockErrorDetail(ctx, err))
	}
	return release, nil
}

func warnEngineSuiteUnlocked(warnings io.Writer, reason string) (func(), error) {
	fmt.Fprintf(warnings, "warning: running engine tests without PostgreSQL suite serialization: %s\n", reason)
	return func() {}, nil
}

func engineSuiteLockErrorDetail(ctx context.Context, err error) string {
	var pgErr *pq.Error
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return ": deadline exceeded"
	case errors.As(err, &pgErr):
		return fmt.Sprintf(" (SQLSTATE %s %s)", pgErr.Code, pgErr.Code.Name())
	default:
		return fmt.Sprintf(" (%T)", err)
	}
}

func TestEngineSuiteLockAllowsUnavailableMaintenance(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, dsn, reason string }{
		{"malformed DSN", "postgres://[invalid", "could not parse PostgreSQL connection settings"},
		{"connection refused", "postgres://" + addr + "/test?sslmode=disable&connect_timeout=1", "could not connect to the PostgreSQL maintenance database"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLEAT_TEST_POSTGRES", tc.dsn)
			var warnings bytes.Buffer
			release, err := lockEnginePostgresSuite(&warnings)
			if err != nil || release == nil {
				t.Fatalf("expected an unlocked run with a release function, got error %v", err)
			}
			release()
			if !strings.Contains(warnings.String(), "running engine tests without PostgreSQL suite serialization: "+tc.reason) {
				t.Errorf("expected a serialization warning for %q, got %q", tc.reason, warnings.String())
			}
		})
	}
}

// fakeEngineRunner stands in for *testing.M. It returns a nonzero code so
// runEngineTests does not reach DropThisRunsSuiteDatabases, which would open a
// connection of its own.
type fakeEngineRunner struct{ ran int }

func (f *fakeEngineRunner) Run() int { f.ran++; return 3 }

// TestTheEngineSuiteRunsItsTestsWhenTheMaintenanceDatabaseIsUnusable pins both
// fail-open paths of lockEnginePostgresSuite as TestMain takes them: an
// unusable maintenance database warns and the engine's tests still run, rather
// than the whole package exiting before the first test. The sibling test above
// pins what lockEnginePostgresSuite returns; this one pins what runEngineTests
// does with it, so a revert of the warning to an error or an exit turns this
// test red while the sibling stays green.
func TestTheEngineSuiteRunsItsTestsWhenTheMaintenanceDatabaseIsUnusable(t *testing.T) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, dsn, reason string }{
		{"malformed DSN", "postgres://[invalid", "could not parse PostgreSQL connection settings"},
		{"connection refused", "postgres://" + addr + "/test?sslmode=disable&connect_timeout=1", "could not connect to the PostgreSQL maintenance database"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CLEAT_TEST_POSTGRES", tc.dsn)
			var warnings bytes.Buffer
			runner := &fakeEngineRunner{}
			if code := runEngineTests(runner, &warnings); code != 3 {
				t.Errorf("runEngineTests returned %d, want the runner's own code 3 (the lock must not decide the exit)", code)
			}
			if runner.ran != 1 {
				t.Errorf("the runner ran %d times, want exactly once after a fail-open warning", runner.ran)
			}
			if !strings.Contains(warnings.String(), "running engine tests without PostgreSQL suite serialization: "+tc.reason) {
				t.Errorf("expected a serialization warning for %q, got %q", tc.reason, warnings.String())
			}
		})
	}
}

// TestAScratchDatabaseNameIsSweepable ties scratchDatabaseName to the pattern
// the stale-database sweep uses. The two are written in different packages and
// a change to either alone leaves scratch databases that nothing reclaims.
func TestAScratchDatabaseNameIsSweepable(t *testing.T) {
	if name := scratchDatabaseName(t); !testutil.IsSweepableDatabaseName(name) {
		t.Errorf("scratchDatabaseName produced %q, which the stale-database sweep would not reclaim", name)
	}
	// Known negatives: each is a plausible near miss, and the sweep must leave it alone.
	for _, name := range []string{
		"cleat_scr_x123_" + strings.Repeat("a", 26) + "_1",                         // wrong prefix shape
		"cleat_scr_r123456789_" + strings.Repeat("a", 26) + "_1",                   // a 9-digit timestamp
		"cleat_scr_r1700000000_" + strings.ToUpper(strings.Repeat("a", 26)) + "_1", // upper-case tag
		"cleat", // an ordinary database
	} {
		if testutil.IsSweepableDatabaseName(name) {
			t.Errorf("IsSweepableDatabaseName(%q) = true, want false", name)
		}
	}
}

func TestScratchObjectNamesAreDistinctAndFitPostgres(t *testing.T) {
	valid := regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	for _, label := range []string{"123 !", "long_name_that_exceeds_the_prefix_limit", "Ünicode"} {
		t.Run(label, func(t *testing.T) {
			first, second := scratchObjectName(t), scratchObjectName(t)
			if !valid.MatchString(first) || !valid.MatchString(second) || first == second {
				t.Fatalf("expected two distinct PostgreSQL identifiers, got %q and %q", first, second)
			}
		})
	}
}

func TestEngineScratchDatabaseNamesAreRunScoped(t *testing.T) {
	var paths []string
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), "_test.go") {
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil || len(paths) == 0 {
		t.Fatalf("find engine test sources: %v (found %d)", err, len(paths))
	}
	const suiteSource = "testutil/packagedb.go"
	files := token.NewFileSet()
	suiteKey := regexp.MustCompile(`^[a-z][a-z0-9_]{0,27}$`)
	parse := func(path string) *ast.File {
		t.Helper()
		file, err := parser.ParseFile(files, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	for _, path := range append(paths, suiteSource) {
		ast.Inspect(parse(path), func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			var name string
			switch fun := call.Fun.(type) {
			case *ast.Ident:
				name = fun.Name
			case *ast.SelectorExpr:
				name = fun.Sel.Name
			}
			// Check call shapes and literal arguments. Computed suite keys
			// still go through the run-scoped constructor checked below.
			switch name {
			case "bootstrapScratchDB", "BootstrapScratchDB":
				if len(call.Args) != 1 {
					t.Errorf("%s: %s takes only the test handle and allocates its own database", files.Position(call.Pos()), name)
				}
			case "newRealShards":
				var literal bool
				if len(call.Args) == 2 {
					_, literal = call.Args[1].(*ast.BasicLit)
				}
				if len(call.Args) != 2 || literal || call.Ellipsis.IsValid() {
					t.Errorf("%s: newRealShards takes a test handle and a slice of shard labels", files.Position(call.Pos()))
				}
			case "SuiteTestDB", "suiteDatabaseName":
				if len(call.Args) > 0 {
					if lit, ok := call.Args[len(call.Args)-1].(*ast.BasicLit); ok {
						key, err := strconv.Unquote(lit.Value)
						if err != nil || !suiteKey.MatchString(key) {
							t.Errorf("%s: %s requires a logical suite key, got %s", files.Position(call.Pos()), name, lit.Value)
						}
					}
				}
			}
			return true
		})
	}

	// Check the handoff from the logical suite key to CREATE, registration and DSN construction.
	// Compare complete AST nodes so a comment or string containing the expected code cannot pass.
	required := map[string]map[string]bool{
		"SuiteTestDB": {
			"dbName := suiteDatabaseName(suite)":               false,
			"handedOut.ensureDatabase(t, admin, dbName, base)": false,
			"swapDatabaseName(base, dbName)":                   false,
		},
		"suiteDatabaseName": {
			"return suiteDatabaseNameFor(suite, thisRun())": false,
		},
		"ensureDatabase": {
			"admin.Exec(`CREATE DATABASE ` + dbName)": false,
			"h.record(dbName, base)":                  false,
		},
	}
	for _, decl := range parse(suiteSource).Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || required[fn.Name.Name] == nil {
			continue
		}
		nodes := required[fn.Name.Name]
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch n.(type) {
			case *ast.AssignStmt, *ast.CallExpr, *ast.ReturnStmt:
				var out bytes.Buffer
				if err := format.Node(&out, files, n); err != nil {
					t.Fatal(err)
				}
				if _, ok := nodes[out.String()]; ok {
					nodes[out.String()] = true
				}
			}
			return true
		})
	}
	for fn, nodes := range required {
		for node, found := range nodes {
			if !found {
				t.Errorf("%s: %s must use the run-scoped suite name through %s", suiteSource, fn, node)
			}
		}
	}
}
