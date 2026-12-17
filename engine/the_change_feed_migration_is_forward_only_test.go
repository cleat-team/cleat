package engine

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/lib/pq"

	"github.com/cleat-team/cleat/migration"
)

// cleat#4553, slice 1a. Helpers shared by the change feed's schema tests, then the forward-only test.

// changeFeedTables are the three tenant-owned tables of the feed. change_feed_meta is the fourth table and carries no tenant data.
var changeFeedTables = []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"}

// changeFeedInsert is one valid row for each feed table, for the tenant bound to $1. Each is the narrowest row the table accepts, so a test that
// plants a row is not also a test of the columns it does not name.
var changeFeedInsert = map[string]string{
	"workflow_changes":      `INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind) VALUES ($1, 'feed-def', 'feed-run', 1, 'created')`,
	"workflow_change_heads": `INSERT INTO workflow_change_heads (tenant_id, run_id) VALUES ($1, 'feed-run')`,
	"workflow_change_marks": `INSERT INTO workflow_change_marks (tenant_id, low_water_xid, low_water_seq) VALUES ($1, '1'::xid8, 0)`,
}

// changeFeedLockNamespace is the first key of the feed's advisory lock: 0x636c6366, the bytes of "clcf". Written out here so that the two admin functions are pinned to the
// documented constant and not to each other (decision 3 of the plan; migrations/postgres/014's header).
const changeFeedLockNamespace = 1668047718

// sqlState returns the SQLSTATE of err, or "" when it is not a PostgreSQL error.
func sqlState(err error) string {
	var pe *pq.Error
	if errors.As(err, &pe) {
		return string(pe.Code)
	}
	return ""
}

// asRole runs fn in a transaction as the given role, with the tenant set when it is not empty, and always rolls back unless commit is set.
func asRole(t *testing.T, db *sql.DB, role, tenant string, commit bool, fn func(tx *sql.Tx)) {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("begin as %s: %v", role, err)
	}
	done := false
	defer func() {
		if !done {
			_ = tx.Rollback()
		}
	}()
	if _, err := tx.Exec(`SET LOCAL ROLE ` + pq.QuoteIdentifier(role)); err != nil {
		t.Fatalf("SET LOCAL ROLE %s: %v", role, err)
	}
	if tenant != "" {
		if _, err := tx.Exec(`SELECT set_config('cleat.tenant_id', $1, true)`, tenant); err != nil {
			t.Fatalf("set the tenant as %s: %v", role, err)
		}
	}
	fn(tx)
	done = true
	if commit {
		if err := tx.Commit(); err != nil {
			t.Fatalf("commit as %s: %v", role, err)
		}
		return
	}
	_ = tx.Rollback()
}

func countRows(t *testing.T, q interface {
	QueryRow(string, ...any) *sql.Row
}, table string) int {
	t.Helper()
	var n int
	if err := q.QueryRow(`SELECT count(*) FROM ` + table).Scan(&n); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

// emptyScratchDB creates an empty database, dropped on cleanup, and returns a connection to it.
func emptyScratchDB(t *testing.T, name string) *sql.DB {
	t.Helper()
	adminDSN := testutilPostgresDSN(t)
	admin, err := sql.Open("postgres", adminDSN)
	if err != nil {
		t.Fatalf("open admin connection: %v", err)
	}
	defer admin.Close()
	// Configured and unreachable is a FAILURE, not a skip (the distinction bootstrapScratchDB and testutil.TestDB draw); only an unconfigured default skips.
	if err := admin.Ping(); err != nil {
		if postgresConfiguredForTest() {
			t.Fatalf("configured postgres database at %s is unreachable: %v", redactPostgresDSN(adminDSN), err)
		}
		t.Skipf("no postgres available (default DSN, none configured): %v", err)
	}
	if _, err := admin.Exec(`DROP DATABASE IF EXISTS ` + name); err != nil {
		t.Fatalf("drop scratch database: %v", err)
	}
	if _, err := admin.Exec(`CREATE DATABASE ` + name); err != nil {
		t.Fatalf("create scratch database: %v", err)
	}
	t.Cleanup(func() {
		c, err := sql.Open("postgres", adminDSN)
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Exec(`DROP DATABASE IF EXISTS ` + name)
	})
	dsn, err := swapDatabase(adminDSN, name)
	if err != nil {
		t.Fatalf("derive scratch DSN: %v", err)
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatalf("open scratch database: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// TestTheChangeFeedMigrationAppliesOverADatabaseHoldingSealedRuns: migration 014 applies over a database that already holds runs with sealed state,
// leaves them readable, adds the feed's tables empty with the switch off, and is re-runnable as SQL.
//
// It deliberately does not call testutil.TestDB: that migrates the SHARED database with the real 014, and records its checksum there, so a test that mutates 014 would fail at the
// gate with "foreign migration chain" instead of at the assertion it exists to reach. Everything it asserts is on its own scratch database.
func TestTheChangeFeedMigrationAppliesOverADatabaseHoldingSealedRuns(t *testing.T) {
	db := emptyScratchDB(t, "cleat_change_feed_forward_only_test")
	ctx := context.Background()

	// Migrations 001..013 only, through the runner, from the real files.
	dir := filepath.Join(filepath.Dir(migrationsDir(t)), "postgres")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := fstest.MapFS{}
	for _, e := range entries {
		n, convErr := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
		if convErr != nil || n > 13 || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		old["postgres/"+e.Name()] = &fstest.MapFile{Data: data}
	}
	if err := migration.NewRunner(db, migration.DialectPostgres, "").WithFS(old).Run(ctx); err != nil {
		t.Fatalf("applying migrations 001..013: %v", err)
	}

	// VACUITY GUARD: the database really is the old shape.
	var feedTable sql.NullString
	if err := db.QueryRow(`SELECT to_regclass('workflow_changes')::text`).Scan(&feedTable); err != nil {
		t.Fatal(err)
	}
	if feedTable.Valid {
		t.Fatalf("PRECONDITION FAILED: workflow_changes exists before 014 (%s)", feedTable.String)
	}
	var cols int
	_ = db.QueryRow(`SELECT count(*) FROM information_schema.columns WHERE table_name = 'workflow_payloads' AND column_name = 'query_state_digest'`).Scan(&cols)
	if cols != 0 {
		t.Fatal("PRECONDITION FAILED: query_state_digest exists before 014")
	}

	// A sealed run, with a planted sentinel that is never printed.
	const sentinel = "sentinel-4553-do-not-print"
	enc, err := NewPayloadEncryption(validKey(t))
	if err != nil {
		t.Fatal(err)
	}
	store, lease, err := NewPostgresStoreFactory(db, "public").WithEncryption(enc, true).OpenStore(ctx, DefaultTenantUUID)
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { _ = lease.Close() })
	// Seed the definition using the pre-014 columns. DeployWorkflowDef uses the current schema.
	const defName = "feed-forward"
	if _, err := db.ExecContext(ctx, `
		INSERT INTO workflow_defs (tenant_id, name, version, wasm_bytes, abi_version, min_version)
		VALUES ($1, $2, 1, $3, 1, 1)
	`, DefaultTenantUUID, defName, []byte{0x00, 0x61, 0x73, 0x6d}); err != nil {
		t.Fatalf("PRECONDITION FAILED: seed a definition on the pre-014 shape: %v", err)
	}
	const id = "feed-forward-run"
	if _, _, err := store.StartNewRun(ctx, id, defName, 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatalf("PRECONDITION FAILED: start a run on the pre-014 shape: %v", err)
	}
	// No claim here (cleat#4167): the claim reads write_failure_suspends, a column this database does not have until 026 is applied below, and nothing in this test
	// needs the run to be claimed: the sealed state is written by hand and read back through ListQueryState.
	// Not PublishQueryState: it writes query_state_digest (cleat#4553, slice 1b), a column this database does not have until 014 is applied below. The same seal, written by hand.
	tcOld, err := enc.forTenant(DefaultTenantUUID)
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: tenant cipher: %v", err)
	}
	sealedOld, _, err := sealQueryStateForStorage(string(marshalQueryState(map[string]string{"k": sentinel})), tcOld)
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: seal: %v", err)
	}
	if _, err := db.Exec(`UPDATE workflow_payloads SET query_state = $2 WHERE id = $1`, id, sealedOld); err != nil {
		t.Fatalf("PRECONDITION FAILED: write the sealed state: %v", err)
	}
	var typ string
	if err := db.QueryRow(`SELECT jsonb_typeof(query_state) FROM workflow_payloads WHERE id = $1`, id).Scan(&typ); err != nil {
		t.Fatalf("PRECONDITION FAILED: reading the stored state: %v", err)
	}
	if typ != "string" {
		t.Fatalf("PRECONDITION FAILED: the stored state is jsonb %q, not a sealed string, so this test would not exercise sealed rows", typ)
	}

	// Apply 014 through the runner over the real directory.
	if err := migration.NewRunner(db, migration.DialectPostgres, filepath.Dir(dir)).Run(ctx); err != nil {
		t.Fatalf("applying the full set over a database holding sealed runs: %v", err)
	}

	var recorded int
	if err := db.QueryRow(`SELECT count(*) FROM schema_migrations WHERE version = '14'`).Scan(&recorded); err != nil {
		t.Fatalf("schema_migrations: %v", err)
	}
	if recorded != 1 {
		t.Errorf("schema_migrations records 014 %d time(s), want 1", recorded)
	}
	var nullable string
	if err := db.QueryRow(`SELECT is_nullable FROM information_schema.columns WHERE table_name = 'workflow_payloads' AND column_name = 'query_state_digest'`).Scan(&nullable); err != nil {
		t.Fatalf("the column query_state_digest does not exist after 014: %v", err)
	}
	if nullable != "YES" {
		t.Errorf("query_state_digest is_nullable = %q, want YES", nullable)
	}
	var withDigest int
	_ = db.QueryRow(`SELECT count(*) FROM workflow_payloads WHERE query_state_digest IS NOT NULL`).Scan(&withDigest)
	if withDigest != 0 {
		t.Errorf("%d existing row(s) carry a digest after the migration, want 0", withDigest)
	}
	got, err := store.ListQueryState(ctx, id)
	if err != nil {
		t.Fatalf("reading the sealed run's state after 014: %v", err)
	}
	if got["k"] != sentinel {
		t.Errorf("the sealed state no longer reads back after 014 (the sentinel is %v, length %d)", got["k"] == sentinel, len(got["k"]))
	}
	for _, tbl := range changeFeedTables {
		if n := countRows(t, db, tbl); n != 0 {
			t.Errorf("%s holds %d row(s) after the migration, want 0", tbl, n)
		}
	}
	checkMeta := func() (epoch string) {
		t.Helper()
		var rows int
		if err := db.QueryRow(`SELECT count(*) FROM change_feed_meta`).Scan(&rows); err != nil || rows != 1 {
			t.Fatalf("change_feed_meta holds %d row(s) (err %v), want exactly 1", rows, err)
		}
		var enabled bool
		var retentionOK bool
		if err := db.QueryRow(`SELECT enabled, epoch::text, retention = interval '7 days' FROM change_feed_meta`).Scan(&enabled, &epoch, &retentionOK); err != nil {
			t.Fatal(err)
		}
		if enabled {
			t.Error("the switch is on after migration")
		}
		if !retentionOK {
			t.Error("the retention is not 7 days")
		}
		return epoch
	}
	epoch1 := checkMeta()

	// The SQL itself is re-runnable: execute 014's text a second time directly, not through the runner (which skips a recorded version).
	text, err := os.ReadFile(filepath.Join(dir, "014_the_change_feed_tables_exist_and_are_off.sql"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `SET search_path = public, pg_temp`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(text)); err != nil {
		t.Fatalf("executing 014's text a second time: %v", err)
	}
	if epoch2 := checkMeta(); epoch2 != epoch1 {
		t.Error("a second execution of 014 changed the epoch")
	}
	for _, tbl := range changeFeedTables {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_policies WHERE tablename = $1`, tbl).Scan(&n); err != nil || n != 1 {
			t.Errorf("%s has %d polic(ies) after a second execution (err %v), want exactly 1", tbl, n, err)
		}
	}
}
