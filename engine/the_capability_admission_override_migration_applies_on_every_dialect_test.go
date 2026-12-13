package engine

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/migration"
)

// cleat#4946 slice 3b: the capability-admission override record's migration applies on all three
// dialects and is safe to run twice. The runner has no down path and records applied versions
// only, so "every migration needs a down-path" resolves to: it applies, and a re-run stays green.
func TestTheCapabilityAdmissionOverrideMigrationAppliesOnEveryDialect(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tdialect testutil.Dialect
		file     string
		exists   string
	}{
		{
			"postgres", testutil.DialectPostgres,
			"029_a_capability_admission_override_is_recorded.sql",
			`SELECT count(*) FROM information_schema.tables
			  WHERE table_schema = 'admin' AND table_name = 'capability_admission_overrides'`,
		},
		{
			"mysql", testutil.DialectMySQL,
			"027_a_capability_admission_override_is_recorded.sql",
			`SELECT count(*) FROM information_schema.tables
			  WHERE table_schema = DATABASE() AND table_name = 'capability_admission_overrides'`,
		},
		{
			"mssql", testutil.DialectMSSQL,
			"044_a_capability_admission_override_is_recorded.sql",
			`SELECT count(*) FROM sys.tables t JOIN sys.schemas s ON s.schema_id = t.schema_id
			  WHERE s.name = N'admin' AND t.name = N'capability_admission_overrides'`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.tdialect)
			t.Cleanup(func() { db.Close() })
			testutil.SetupFullSchema(t, db, tc.tdialect)

			// The migration chain applied the file already; the table exists exactly once.
			var n int
			if err := db.QueryRow(tc.exists).Scan(&n); err != nil {
				t.Fatalf("check the table exists: %v", err)
			}
			if n != 1 {
				t.Fatalf("%d capability_admission_overrides table(s) after the schema chain, want 1", n)
			}

			// Re-execute the file through the same splitter the runner uses, rather than
			// through the runner, which skips a version it has recorded.
			text, err := os.ReadFile(filepath.Join("..", "migrations", tc.name, tc.file))
			if err != nil {
				t.Fatalf("read the migration: %v", err)
			}
			var stmts []string
			if tc.tdialect == testutil.DialectMSSQL {
				stmts = migration.SplitMSSQL(string(text))
			} else {
				stmts = migration.SplitSQL(string(text))
			}
			// Vacuity guard: a broken read or a splitter that returned nothing would make the
			// replay below pass without executing a statement.
			if len(stmts) == 0 {
				t.Fatalf("the splitter returned no statements for %s, so the replay would be vacuously green", tc.file)
			}
			for i, stmt := range stmts {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatalf("executing %s's statement %d a second time: %v\n%s", tc.file, i+1, err, stmt)
				}
			}
			if err := db.QueryRow(tc.exists).Scan(&n); err != nil {
				t.Fatalf("check the table exists after the replay: %v", err)
			}
			if n != 1 {
				t.Errorf("%d capability_admission_overrides table(s) after a second execution, want 1", n)
			}
		})
	}
}
