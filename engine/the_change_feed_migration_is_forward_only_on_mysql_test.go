package engine

// cleat#4553 (MySQL). Migration 018 applies over a database built from 001..017, leaves a run row readable, adds the five feed tables empty with the switch
// off, and is re-runnable as SQL.
//
// The vacuity guard is a SET of table names, not a count: "no feed table exists" and "the query returned nothing for the wrong reason" are the same
// count, and this test's whole value is the before/after.
//
// The replay arm is the only falsification of the "safe to run twice" claim the migration header and docs/operations/change-feed.md both make. Mutant:
// replace the switch seed's `ON DUPLICATE KEY UPDATE id = id` with `REPLACE INTO change_feed_switch (id, epoch) VALUES (1, UUID())`, which makes a
// replay change the epoch and reds step 6's epoch assertion.

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/cleat-team/cleat/migration"
)

func TestTheChangeFeedMigrationIsForwardOnlyOnMySQL(t *testing.T) {
	// 001..017 only: the shape before this change.
	db, store, dbName := mysqlChangeFeedDB(t, 17)
	ctx := context.Background()

	feedTables := []string{"change_feed_switch", "change_feed_counter", "workflow_changes", "workflow_change_heads", "workflow_change_marks"}

	// VACUITY GUARD: none of the five tables exists yet, and 018 is not recorded. The set, not a count.
	for _, tbl := range feedTables {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?`, tbl).Scan(&n); err != nil {
			t.Fatalf("look up %s before 018: %v", tbl, err)
		}
		if n != 0 {
			t.Fatalf("PRECONDITION FAILED: %s already exists in %s before 018, so this test would not exercise the migration", tbl, dbName)
		}
	}
	var recorded int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = '18'`).Scan(&recorded); err != nil {
		t.Fatalf("read schema_migrations before 018: %v", err)
	}
	if recorded != 0 {
		t.Fatalf("PRECONDITION FAILED: schema_migrations already records 018")
	}

	// A run row on the old shape, so the forward migration has something to meet and the triggers (in the second half of 018) have a table to attach to.
	// Seed the definition using the pre-018 columns. DeployWorkflowDef uses the current schema.
	const defName = "feed-forward"
	if _, err := db.ExecContext(ctx, `
		INSERT INTO workflow_defs (tenant_id, name, version, wasm_bytes, abi_version, min_version)
		VALUES (?, ?, 1, ?, 1, 1)
	`, DefaultTenantUUID, defName, []byte{0x00, 0x61, 0x73, 0x6d}); err != nil {
		t.Fatalf("PRECONDITION FAILED: seed a definition on the pre-018 shape: %v", err)
	}
	const runID = "feed-forward-run"
	if _, _, err := store.StartNewRun(ctx, runID, defName, 1, []byte(`{"k":"v"}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatalf("PRECONDITION FAILED: start a run on the pre-018 shape: %v", err)
	}

	// The real chain, over the same database.
	if err := migration.NewRunner(db, migration.DialectMySQL, filepath.Join("..", "migrations")).Run(ctx); err != nil {
		t.Fatalf("applying the full MySQL chain over a database holding a run: %v", err)
	}

	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = '18'`).Scan(&recorded); err != nil {
		t.Fatalf("schema_migrations: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations records 018 %d time(s), want 1", recorded)
	}
	for _, tbl := range feedTables {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = ?`, tbl).Scan(&n); err != nil {
			t.Fatalf("look up %s after 018: %v", tbl, err)
		}
		if n != 1 {
			t.Errorf("%s does not exist after 018", tbl)
		}
	}
	for _, tbl := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+tbl).Scan(&n); err != nil {
			t.Fatalf("count %s after 018: %v", tbl, err)
		}
		if n != 0 {
			t.Errorf("%s holds %d row(s) after the migration, want 0", tbl, n)
		}
	}
	checkSwitch := func() (epoch string) {
		t.Helper()
		var rows int
		if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM change_feed_switch`).Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("change_feed_switch holds %d row(s) (err %v), want exactly 1", rows, err)
		}
		var enabled int
		var retention int
		if err := db.QueryRowContext(ctx, `SELECT enabled, epoch, retention_days FROM change_feed_switch WHERE id = 1`).Scan(&enabled, &epoch, &retention); err != nil {
			t.Fatalf("read the switch: %v", err)
		}
		if enabled != 0 {
			t.Error("the switch is on after migration")
		}
		if retention != 7 {
			t.Errorf("retention_days = %d, want 7", retention)
		}
		return epoch
	}
	epoch1 := checkSwitch()
	var pos int64
	if err := db.QueryRowContext(ctx, `SELECT pos FROM change_feed_counter WHERE id = 1`).Scan(&pos); err != nil {
		t.Fatalf("read the counter: %v", err)
	}
	if pos != 0 {
		t.Errorf("change_feed_counter.pos = %d after the migration, want 0", pos)
	}
	var stillThere int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflow_instances WHERE id = ?`, runID).Scan(&stillThere); err != nil || stillThere != 1 {
		t.Errorf("the run row does not survive the migration (count %d, err %v)", stillThere, err)
	}

	// The SQL text itself is re-runnable: execute 018 through the same splitter the runner uses, not through the runner (which skips a recorded version).
	text, err := os.ReadFile(filepath.Join("..", "migrations", "mysql", "018_the_change_feed_counter_switch_and_triggers_exist_and_are_off.sql"))
	if err != nil {
		t.Fatalf("read 018: %v", err)
	}
	stmts := migration.SplitSQL(string(text))
	if len(stmts) == 0 {
		t.Fatal("SplitSQL returned no statements for 018: the replay would be vacuously green")
	}
	for i, stmt := range stmts {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("executing 018's statement %d a second time: %v\n%s", i+1, err, stmt)
		}
	}
	if epoch2 := checkSwitch(); epoch2 != epoch1 {
		t.Error("a second execution of 018 changed the epoch -- the switch seed is not a no-op on replay")
	}
	var switches int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM change_feed_switch`).Scan(&switches); err != nil || switches != 1 {
		t.Errorf("change_feed_switch holds %d row(s) after a replay (err %v), want 1", switches, err)
	}
}
