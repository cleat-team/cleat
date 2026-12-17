package engine

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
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
	os.Exit(runEngineTests(m))
}

func runEngineTests(m *testing.M) int {
	release, err := lockEnginePostgresSuite()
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
func lockEnginePostgresSuite() (func(), error) {
	const lockID = 0x4274_0001
	// Use lib/pq's parser so URL options, keyword quoting and connection
	// parameters are interpreted exactly as for the suite's normal connection.
	config, err := pq.NewConfig(testutil.PostgresTestDSN())
	if err != nil {
		// Parser errors can embed the original DSN, including its password.
		return warnEngineSuiteUnlocked("invalid PostgreSQL test DSN")
	}
	config.Database = "postgres"
	const connectTimeout = 5 * time.Second
	if config.ConnectTimeout <= 0 || config.ConnectTimeout > connectTimeout {
		config.ConnectTimeout = connectTimeout
	}
	connector, err := pq.NewConnectorConfig(config)
	if err != nil {
		return warnEngineSuiteUnlocked("could not configure the PostgreSQL maintenance connection")
	}
	db := sql.OpenDB(connector)

	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	conn, err := db.Conn(ctx)
	cancel()
	if err != nil {
		_ = db.Close()
		return warnEngineSuiteUnlocked("could not connect to the PostgreSQL maintenance database" + engineSuiteLockErrorDetail(err))
	}
	release := func() {
		_ = conn.Close()
		_ = db.Close()
	}

	// TestMain acquires before m.Run starts Go's test timeout. Bound the
	// separate wait, allowing for an engine suite of about eleven minutes.
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lockID); err != nil {
		release()
		// A reachable maintenance database can have another suite holding the
		// lock. Keep a failed acquisition from starting a competing suite.
		return nil, fmt.Errorf("acquire PostgreSQL engine suite lock%s", engineSuiteLockErrorDetail(err))
	}
	return release, nil
}

func warnEngineSuiteUnlocked(reason string) (func(), error) {
	fmt.Fprintf(os.Stderr, "warning: running engine tests without PostgreSQL suite serialization: %s\n", reason)
	return func() {}, nil
}

func engineSuiteLockErrorDetail(err error) string {
	var pgErr *pq.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return ": deadline exceeded"
	case errors.As(err, &pgErr):
		return fmt.Sprintf(" (SQLSTATE %s)", pgErr.Code)
	default:
		return fmt.Sprintf(" (%T)", err)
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
