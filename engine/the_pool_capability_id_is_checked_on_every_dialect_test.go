package engine

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/migration"
)

// cleat#4979: registered_capabilities.capability_id is checked for presence and length on every
// dialect. MySQL's 026 shipped without the CHECK that PostgreSQL's 028 and SQL Server's 043 carry,
// so an empty id was accepted there and only there; 031 added it.
//
// The probe rows run against the FINISHED schema of each dialect. The MySQL subtest also measures
// the defect itself (an empty id accepted at version 30) and the migration's re-run and
// existing-row behaviour, on scratch databases of its own, so that a mutated 031 cannot trip the
// applied-checksum guard on the shared test database.
//
// The MySQL checks are ONE subtest with no nested t.Run, so each job's skip ledger counts one skip
// per dialect.
const (
	poolCapabilityIDConstraint = "ck_registered_capabilities_id"
	poolCapabilityIDMigration  = "031_the_pool_capability_id_is_checked.sql"
)

// tryCapabilityID runs one INSERT in a transaction that is always rolled back, and returns the
// INSERT's error. Nothing persists: PostgreSQL revokes DELETE on this table, and a row left behind
// would pollute the shared test database on all three dialects.
func tryCapabilityID(t *testing.T, db *sql.DB, insertSQL, id string) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.Exec(insertSQL, id)
	return err
}

// probePoolCapabilityID checks the three rows that separate a present, correct constraint from an
// absent or too-loose one.
func probePoolCapabilityID(t *testing.T, db *sql.DB, insertSQL string) {
	t.Helper()
	err := tryCapabilityID(t, db, insertSQL, "")
	if err == nil {
		t.Errorf("an empty capability_id was accepted, want it refused by %s", poolCapabilityIDConstraint)
	} else if !strings.Contains(err.Error(), poolCapabilityIDConstraint) {
		t.Errorf("an empty capability_id was refused, but not by %s: %v", poolCapabilityIDConstraint, err)
	}
	if err := tryCapabilityID(t, db, insertSQL, "call.cleat4979_probe"); err != nil {
		t.Errorf("a valid capability_id was refused: %v", err)
	}
	if err := tryCapabilityID(t, db, insertSQL, "call."+strings.Repeat("x", 123)); err != nil {
		t.Errorf("a 128-character capability_id was refused: %v", err)
	}
}

func mysqlPoolCapabilityIDConstraints(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM information_schema.TABLE_CONSTRAINTS
		WHERE CONSTRAINT_SCHEMA = DATABASE() AND TABLE_NAME = 'registered_capabilities'
		  AND CONSTRAINT_NAME = ? AND CONSTRAINT_TYPE = 'CHECK'`, poolCapabilityIDConstraint).Scan(&n); err != nil {
		t.Fatalf("count the %s constraint: %v", poolCapabilityIDConstraint, err)
	}
	return n
}

// replayMySQLPoolCapabilityIDMigration executes 031 through the splitter the runner uses, and
// returns the first error rather than failing, so the caller can assert on it.
func replayMySQLPoolCapabilityIDMigration(t *testing.T, db *sql.DB) error {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("..", "migrations", "mysql", poolCapabilityIDMigration))
	if err != nil {
		t.Fatalf("read %s: %v", poolCapabilityIDMigration, err)
	}
	stmts := migration.SplitSQL(string(text))
	if len(stmts) == 0 {
		t.Fatalf("the splitter returned no statements for %s, so a replay would be vacuously green", poolCapabilityIDMigration)
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func TestThePoolCapabilityIDIsCheckedOnEveryDialect(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		db := testutil.TestDB(t, testutil.DialectPostgres)
		t.Cleanup(func() { db.Close() })
		testutil.SetupFullSchema(t, db, testutil.DialectPostgres)
		probePoolCapabilityID(t, db,
			`INSERT INTO admin.registered_capabilities (capability_id, state) VALUES ($1, 'served')`)
	})

	t.Run("mssql", func(t *testing.T) {
		db := testutil.TestDB(t, testutil.DialectMSSQL)
		t.Cleanup(func() { db.Close() })
		testutil.SetupFullSchema(t, db, testutil.DialectMSSQL)
		probePoolCapabilityID(t, db,
			`INSERT INTO admin.registered_capabilities (capability_id, state) VALUES (@p1, 'served')`)
	})

	t.Run("mysql", func(t *testing.T) {
		const insertSQL = `INSERT INTO registered_capabilities (capability_id, state) VALUES (?, 'served')`

		// Upgrade: the database as it stood at 030. The known-positive: the empty id is ACCEPTED
		// here, so a server that ignored CHECK, or a probe that cannot see the defect, shows up as
		// this assertion and not as a green run.
		db, _, _ := mysqlChangeFeedDB(t, 30)
		if err := tryCapabilityID(t, db, insertSQL, ""); err != nil {
			t.Fatalf("at version 30 an empty capability_id was refused (%v); the defect this migration fixes is not reproducible, so the checks below would prove nothing", err)
		}
		if n := mysqlPoolCapabilityIDConstraints(t, db); n != 0 {
			t.Fatalf("%d %s constraint(s) at version 30, want 0", n, poolCapabilityIDConstraint)
		}
		// Twice: the second run is the guard's case.
		for i := 1; i <= 2; i++ {
			if err := replayMySQLPoolCapabilityIDMigration(t, db); err != nil {
				t.Fatalf("executing %s, run %d: %v", poolCapabilityIDMigration, i, err)
			}
		}
		if n := mysqlPoolCapabilityIDConstraints(t, db); n != 1 {
			t.Errorf("%d %s constraint(s) after 031 ran twice, want 1", n, poolCapabilityIDConstraint)
		}
		probePoolCapabilityID(t, db, insertSQL)

		// The whole shipped chain, through the real runner.
		full, _, _ := mysqlChangeFeedDB(t, 0)
		if n := mysqlPoolCapabilityIDConstraints(t, full); n != 1 {
			t.Errorf("%d %s constraint(s) after the full chain, want 1", n, poolCapabilityIDConstraint)
		}
		probePoolCapabilityID(t, full, insertSQL)

		// A pool that already holds an empty id: 031 fails, naming the constraint, and deletes
		// nothing. The table is never deleted from.
		held, _, _ := mysqlChangeFeedDB(t, 30)
		if _, err := held.Exec(insertSQL, ""); err != nil {
			t.Fatalf("seed an empty capability_id at version 30: %v", err)
		}
		err := replayMySQLPoolCapabilityIDMigration(t, held)
		if err == nil {
			t.Errorf("031 applied over an existing empty capability_id, want it to fail")
		} else if !strings.Contains(err.Error(), poolCapabilityIDConstraint) {
			t.Errorf("031 failed over an existing empty capability_id, but not naming %s: %v", poolCapabilityIDConstraint, err)
		}
		var rows int
		if err := held.QueryRow(`SELECT count(*) FROM registered_capabilities`).Scan(&rows); err != nil {
			t.Fatalf("count the rows after the failed migration: %v", err)
		}
		if rows != 1 {
			t.Errorf("%d row(s) after the failed migration, want the 1 seeded row left in place", rows)
		}
	})
}
