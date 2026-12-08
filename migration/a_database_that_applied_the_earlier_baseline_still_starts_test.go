package migration_test

// cleat#4683. PostgreSQL's 001_schema.sql changed inside its own statements (a
// GRANT naming cleat_dispatcher is now guarded on the role existing; READ from
// migrations/postgres/001_schema.sql), so every database that applied the
// earlier file recorded an earlier checksum (READ: the runner records each
// file's checksum; the value is MEASURED from v0.5.0 and v0.6.0 in the PR body). The
// chain check accepts exactly that one checksum, for PostgreSQL version 1, and
// nothing else.
//
// What these tests do NOT do is apply the real 001: that is
// engine/the_baseline_applies_where_cleat_dispatcher_was_never_created_test.go's
// subject. Here a database is seeded by an in-memory chain (so the bookkeeping
// is real), its recorded checksum is set to the earlier value, and the chain is
// then checked by a runner whose version 1 is the REAL shipped file's bytes, read
// from the tree. The real file is what the entry's shippedChecksum pins, so a
// test over a stand-in could not exercise the condition.
//
// Every runner run goes through runMigrations (a bare `.Run(` line here is
// caught by TestEveryMigrationRunInThisPackageTakesTheClusterLock).

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/cleat-team/cleat/migration"
)

// theEarlierBaselineChecksum is 001_schema.sql as 0.5.0 through 0.6.x shipped it.
const theEarlierBaselineChecksum = "00efd767db54d632c04e111681b2d3a29b43131e4c13beeffda94caec376f9aa"

func theShippedPostgresBaseline(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(migrationsRoot(t), "postgres", "001_schema.sql"))
	if err != nil {
		t.Fatalf("read the shipped baseline: %v", err)
	}
	return string(b)
}

// seedEarlier runs a chain on a fresh database and then sets one version's
// recorded checksum, which is how a database that applied an earlier file looks.
func seedEarlier(t *testing.T, c chainDialect, label string, files map[string]string, version, checksum string) *sql.DB {
	t.Helper()
	db := c.open(t, scratchName(c.d, label))
	if err := runMigrations(t, context.Background(), chainRunner(db, c.d, chainFS(c.d, files)), c.d); err != nil {
		t.Fatalf("seed Run: %v", err)
	}
	if _, err := db.Exec("UPDATE schema_migrations SET checksum = "+c.ph+" WHERE version = '"+version+"'", checksum); err != nil {
		t.Fatalf("record the earlier checksum: %v", err)
	}
	return db
}

func TestTheEarlierBaselineChecksumIsAcceptedForPostgresVersionOne(t *testing.T) {
	for _, c := range chainDialects() {
		t.Run(string(c.d), func(t *testing.T) {
			ctx := context.Background()
			db := seedEarlier(t, c, "earlier", map[string]string{"001_schema.sql": chainFileA}, "1", theEarlierBaselineChecksum)
			// The binary under test ships the REAL baseline as version 1.
			r := chainRunner(db, c.d, chainFS(c.d, map[string]string{"001_schema.sql": theShippedPostgresBaseline(t)}))
			before := fingerprint(t, db, c.d)

			if c.d != migration.DialectPostgres {
				requireForeign(t, "CheckChain", r.CheckChain(ctx),
					"version 1: database has 001_schema.sql ("+theEarlierBaselineChecksum+")")
				if after := fingerprint(t, db, c.d); after != before {
					t.Errorf("a refused check changed the database:\n%s\n--\n%s", before, after)
				}
				return
			}
			if err := r.CheckChain(ctx); err != nil {
				t.Fatalf("CheckChain = %v, want nil: the earlier baseline's checksum is accepted for PostgreSQL version 1", err)
			}
			if err := runMigrations(t, ctx, r, c.d); err != nil {
				t.Fatalf("Run = %v, want nil", err)
			}
			st, err := r.Verify(ctx)
			if err != nil || st.Behind() || len(st.Ahead) != 0 {
				t.Fatalf("Verify = %+v, %v; want current", st, err)
			}
			// The row is left as it is: acceptance is not a state change, and
			// 0.5.0-0.6.x workers keep starting against this database.
			var got string
			if err := db.QueryRow("SELECT checksum FROM schema_migrations WHERE version = '1'").Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != theEarlierBaselineChecksum {
				t.Errorf("recorded checksum = %s, want it left as %s", got, theEarlierBaselineChecksum)
			}
			if after := fingerprint(t, db, c.d); after != before {
				t.Errorf("an accepted check changed the database:\n%s\n--\n%s", before, after)
			}
		})
	}
}

// Each case differs from the accepted one in exactly one condition.
func TestOnlyTheEarlierBaselineChecksumIsAccepted(t *testing.T) {
	const unrelated = "1111111111111111111111111111111111111111111111111111111111111111"
	baseline := theShippedPostgresBaseline(t)
	cases := []struct {
		label   string
		seed    map[string]string // what the database applied
		version string            // whose checksum is rewritten
		sum     string
		shipped map[string]string // what this binary ships
		want    string
	}{
		{"unrelated", map[string]string{"001_schema.sql": chainFileA}, "1", unrelated,
			map[string]string{"001_schema.sql": baseline},
			"version 1: database has 001_schema.sql (" + unrelated + ")"},
		{"version2", map[string]string{"001_schema.sql": chainFileA, "002_b.sql": chainFileB}, "2", theEarlierBaselineChecksum,
			map[string]string{"001_schema.sql": baseline, "002_b.sql": chainFileB},
			"version 2: database has 002_b.sql (" + theEarlierBaselineChecksum + ")"},
		{"recorded_name", map[string]string{"001_schema_old.sql": chainFileA}, "1", theEarlierBaselineChecksum,
			map[string]string{"001_schema.sql": baseline},
			"version 1: database has 001_schema_old.sql (" + theEarlierBaselineChecksum + ")"},
		{"shipped_name", map[string]string{"001_schema.sql": chainFileA}, "1", theEarlierBaselineChecksum,
			map[string]string{"001_a.sql": baseline},
			"this binary ships 001_a.sql"},
		// A later 001: the entry was granted against one shipped file only.
		{"shipped_checksum", map[string]string{"001_schema.sql": chainFileA}, "1", theEarlierBaselineChecksum,
			map[string]string{"001_schema.sql": baseline + "\n-- a later change\n"},
			"version 1: database has 001_schema.sql (" + theEarlierBaselineChecksum + ")"},
	}
	for _, c := range chainDialects() {
		for _, k := range cases {
			t.Run(string(c.d)+"/"+k.label, func(t *testing.T) {
				ctx := context.Background()
				db := seedEarlier(t, c, k.label, k.seed, k.version, k.sum)
				r := chainRunner(db, c.d, chainFS(c.d, k.shipped))
				before := fingerprint(t, db, c.d)
				requireForeign(t, "CheckChain", r.CheckChain(ctx), k.want)
				requireForeign(t, "Run", runMigrations(t, ctx, r, c.d), k.want)
				if after := fingerprint(t, db, c.d); after != before {
					t.Errorf("a refused run changed the database:\n%s\n--\n%s", before, after)
				}
			})
		}
	}
}
