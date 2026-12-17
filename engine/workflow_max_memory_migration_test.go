package engine

import (
	"context"
	"database/sql"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cleat-team/cleat/migration"
)

var workflowMaxMemoryMigration = map[migration.Dialect]string{
	migration.DialectPostgres: "033_workflow_type_max_memory.sql",
	migration.DialectMSSQL:    "048_workflow_type_max_memory.sql",
	migration.DialectMySQL:    "030_workflow_type_max_memory.sql",
}

func replayWorkflowMaxMemoryDDL(t *testing.T, db *sql.DB, dialect migration.Dialect) {
	t.Helper()
	file := path.Join("../migrations", string(dialect), workflowMaxMemoryMigration[dialect])
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	split := migration.SplitSQL
	if dialect == migration.DialectMSSQL {
		split = migration.SplitMSSQL
	}
	statements := split(string(raw))
	if len(statements) == 0 {
		t.Fatalf("no statements in %s", file)
	}
	for i, stmt := range statements {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("execute %s statement %d: %v", file, i+1, err)
		}
	}
}

func TestWorkflowMaxMemoryMigration(t *testing.T) {
	for _, dialect := range []migration.Dialect{migration.DialectPostgres, migration.DialectMSSQL, migration.DialectMySQL} {
		t.Run(string(dialect), func(t *testing.T) {
			ctx := context.Background()
			suffix := "memory_4202_" + strconv.Itoa(os.Getpid())
			var db *sql.DB
			switch dialect {
			case migration.DialectPostgres:
				db = emptyScratchDB(t, suffix)
			case migration.DialectMSSQL:
				db, _ = mssqlFeedScratchDB(t, suffix)
			case migration.DialectMySQL:
				db, _, _ = mysqlChangeFeedDB(t, 29)
			}

			if dialect != migration.DialectMySQL {
				dir := path.Join("../migrations", string(dialect))
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				old := fstest.MapFS{}
				for _, entry := range entries {
					name := entry.Name()
					if !strings.HasSuffix(name, ".sql") || name >= workflowMaxMemoryMigration[dialect] {
						continue
					}
					raw, err := os.ReadFile(path.Join(dir, name))
					if err != nil {
						t.Fatal(err)
					}
					old[path.Join(string(dialect), name)] = &fstest.MapFile{Data: raw}
				}
				if err := migration.NewRunner(db, dialect, "").WithFS(old).Run(ctx); err != nil {
					t.Fatal(err)
				}
			}

			type sqlSession interface {
				ExecContext(context.Context, string, ...any) (sql.Result, error)
				QueryRowContext(context.Context, string, ...any) *sql.Row
			}
			var session sqlSession = db
			if dialect == migration.DialectMSSQL {
				session = mssqlFeedConn(t, db, DefaultTenantUUID)
			}
			insert := func(t *testing.T, name string) {
				t.Helper()
				bytes := "0x01"
				if dialect == migration.DialectPostgres {
					bytes = "decode('01', 'hex')"
				}
				if _, err := session.ExecContext(ctx, `INSERT INTO workflow_defs (name, version, wasm_bytes)
					VALUES ('`+name+`', 1, `+bytes+`)`); err != nil {
					t.Fatal(err)
				}
			}
			check := func(t *testing.T, name string, want int) {
				t.Helper()
				var got int
				err := session.QueryRowContext(ctx, `SELECT max_memory_mb FROM workflow_defs WHERE name = '`+name+`'`).Scan(&got)
				if err != nil || got != want {
					t.Fatalf("%s max_memory_mb = %d, %v, want %d", name, got, err, want)
				}
			}

			insert(t, "old")
			if err := migration.NewRunner(db, dialect, "../migrations").Run(ctx); err != nil {
				t.Fatal(err)
			}
			t.Run("old_row_default", func(t *testing.T) { check(t, "old", 0) })
			t.Run("new_row_default", func(t *testing.T) {
				insert(t, "new")
				check(t, "new", 0)
			})
			for _, tc := range []struct{ name, value string }{{"not_null", "NULL"}, {"nonnegative", "-1"}} {
				t.Run(tc.name, func(t *testing.T) {
					_, err := session.ExecContext(ctx, `UPDATE workflow_defs SET max_memory_mb = `+tc.value+` WHERE name = 'old'`)
					if err == nil {
						t.Fatalf("accepted max_memory_mb = %s", tc.value)
					}
					check(t, "old", 0)
				})
			}
			t.Run("replay", func(t *testing.T) {
				if _, err := session.ExecContext(ctx, `UPDATE workflow_defs SET max_memory_mb = 64 WHERE name = 'old'`); err != nil {
					t.Fatal(err)
				}
				replayWorkflowMaxMemoryDDL(t, db, dialect)
				check(t, "old", 64)
			})
		})
	}
}
