package engine

// cleat#4553 (MySQL, producers). Helpers shared by the change feed's MySQL tests and by the build-tagged cost measurement
// (engine/mysql_change_feed_cost_measure_test.go, //go:build mysqlfeedmeasure).
//
// A PRIVATE DATABASE PER TEST IS NOT OPTIONAL. These tests turn the feed on. engine/testutil/mysql_schema.go applies the shipped chain to the SHARED
// test database, so an enabled switch left behind by one test would make every other MySQL engine test in the package emit into workflow_changes.
// So each test that calls mysqlChangeFeedDB gets a database of its own, built from the real migrations, dropped in t.Cleanup.
//
// ONE SKIP SITE. mysqlChangeFeedDB is the only place these tests skip, which is what keeps the skip ledger one line per job.
// mysqlChangeFeedDSN deliberately does NOT skip: the build-tagged measurement test must FAIL when CLEAT_TEST_MYSQL is unset, and it shares this file.

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/cleat-team/cleat/migration"
)

// mysqlChangeFeedDSN reports the MySQL base DSN and whether it is configured. It does NOT skip.
func mysqlChangeFeedDSN(t *testing.T) (base string, ok bool) {
	t.Helper()
	base = os.Getenv("CLEAT_TEST_MYSQL")
	return base, base != ""
}

// mysqlChangeFeedSkipIfUnset is the ONE skip site for the MySQL change feed tests: an unset DSN skips, and a DSN that is set but unreachable is a FAILURE
// at the caller's Ping. Every test reaches it (through mysqlChangeFeedDB, or directly where it builds its own database name), which is what keeps the skip
// ledger one line per job rather than one per test.
func mysqlChangeFeedSkipIfUnset(t *testing.T) string {
	t.Helper()
	base, ok := mysqlChangeFeedDSN(t)
	if !ok {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping the MySQL change feed tests")
	}
	return base
}

var mysqlFeedDBCounter atomic.Int64

// mysqlChangeFeedDB creates a private database of this test's own, applies the shipped MySQL migration chain to it (only the migrations numbered up to
// throughVersion when that is non-zero), and returns a pool, a store and the database name. The database is dropped in t.Cleanup.
//
// This is the one skip site for the MySQL change feed tests: an unset DSN skips here, and a DSN that is set but unreachable FAILS (the configured-but-
// unreachable distinction testutil.BootstrapScratchDB draws).
func mysqlChangeFeedDB(t *testing.T, throughVersion int) (*sql.DB, *MySQLStore, string) {
	t.Helper()
	base := mysqlChangeFeedSkipIfUnset(t)

	admin, err := sql.Open("mysql", base)
	if err != nil {
		t.Fatalf("open the MySQL admin connection: %v", err)
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		t.Fatalf("CLEAT_TEST_MYSQL is set but its server is unreachable: %v", err)
	}

	name := fmt.Sprintf("cleat4553_feed_%d_%d", os.Getpid(), mysqlFeedDBCounter.Add(1))
	if _, err := admin.Exec("DROP DATABASE IF EXISTS " + name); err != nil {
		t.Fatalf("drop the scratch database %s: %v", name, err)
	}
	if _, err := admin.Exec("CREATE DATABASE " + name + " CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci"); err != nil {
		t.Fatalf("create the scratch database %s: %v", name, err)
	}
	// The cleanup opens its OWN connection: the pool below may already be closed by the time this runs, and dropping a database needs a live one.
	t.Cleanup(func() {
		c, err := sql.Open("mysql", base)
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Exec("DROP DATABASE IF EXISTS " + name)
	})

	cfg, err := mysql.ParseDSN(base)
	if err != nil {
		t.Fatalf("parse CLEAT_TEST_MYSQL: %v", err)
	}
	cfg.DBName = name
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatalf("open the scratch database %s: %v", name, err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(80)
	db.SetMaxIdleConns(80)

	ctx := context.Background()
	root := filepath.Join("..", "migrations")
	if throughVersion > 0 {
		scratchRoot := t.TempDir()
		dir := filepath.Join(scratchRoot, "mysql")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("create %s: %v", dir, err)
		}
		entries, err := os.ReadDir(filepath.Join(root, "mysql"))
		if err != nil {
			t.Fatalf("read the MySQL migrations: %v", err)
		}
		kept := 0
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".sql") {
				continue
			}
			n, err := strconv.Atoi(strings.SplitN(e.Name(), "_", 2)[0])
			if err != nil || n > throughVersion {
				continue
			}
			data, err := os.ReadFile(filepath.Join(root, "mysql", e.Name()))
			if err != nil {
				t.Fatalf("read %s: %v", e.Name(), err)
			}
			if err := os.WriteFile(filepath.Join(dir, e.Name()), data, 0o644); err != nil {
				t.Fatalf("write %s: %v", e.Name(), err)
			}
			kept++
		}
		if kept == 0 {
			t.Fatalf("no MySQL migration at or below %d was found under %s -- the scratch chain would be empty", throughVersion, root)
		}
		root = scratchRoot
	}
	if err := migration.NewRunner(db, migration.DialectMySQL, root).Run(ctx); err != nil {
		t.Fatalf("apply the MySQL migration chain to %s: %v", name, err)
	}
	return db, NewMySQLStore(db), name
}

// mysqlFeedRow is one row of workflow_changes as the tests read it. status and state are nullable because a tombstone carries neither.
type mysqlFeedRow struct {
	Pos          int64
	TenantID     string
	RunID        string
	DefName      string
	ChangeSeq    int64
	StateVersion int64
	Status       sql.NullString
	Kind         string
	State        sql.NullString
}

// feedHarness wraps the private database and the two feed procedures. It is deliberately thin: everything it does is a statement a reader can run by hand
// against the container the PR body names.
type feedHarness struct {
	t      *testing.T
	ctx    context.Context
	db     *sql.DB
	store  *MySQLStore
	dbName string
}

func newFeedHarness(t *testing.T, throughVersion int) *feedHarness {
	t.Helper()
	db, store, name := mysqlChangeFeedDB(t, throughVersion)
	return &feedHarness{t: t, ctx: context.Background(), db: db, store: store, dbName: name}
}

// call runs one switch procedure and returns the epoch it generated. The procedure selects its epoch, so this reads a result set rather than an OUT
// parameter -- which is why the migration declares no OUT parameter for a caller to bind.
func (h *feedHarness) call(proc string) string {
	h.t.Helper()
	var epoch string
	if err := h.db.QueryRowContext(h.ctx, "CALL "+proc+"()").Scan(&epoch); err != nil {
		h.t.Fatalf("%s: %v", proc, err)
	}
	return epoch
}

func (h *feedHarness) enable() string  { h.t.Helper(); return h.call("change_feed_enable") }
func (h *feedHarness) disable() string { h.t.Helper(); return h.call("change_feed_disable") }

func (h *feedHarness) epoch() string {
	h.t.Helper()
	var epoch string
	if err := h.db.QueryRowContext(h.ctx, `SELECT epoch FROM change_feed_switch WHERE id = 1`).Scan(&epoch); err != nil {
		h.t.Fatalf("read the epoch: %v", err)
	}
	return epoch
}

func (h *feedHarness) enabled() bool {
	h.t.Helper()
	var enabled int
	if err := h.db.QueryRowContext(h.ctx, `SELECT enabled FROM change_feed_switch WHERE id = 1`).Scan(&enabled); err != nil {
		h.t.Fatalf("read enabled: %v", err)
	}
	return enabled == 1
}

func (h *feedHarness) counterPos() int64 {
	h.t.Helper()
	var pos int64
	if err := h.db.QueryRowContext(h.ctx, `SELECT pos FROM change_feed_counter WHERE id = 1`).Scan(&pos); err != nil {
		h.t.Fatalf("read the counter: %v", err)
	}
	return pos
}

func (h *feedHarness) rows() []mysqlFeedRow {
	h.t.Helper()
	r, err := h.db.QueryContext(h.ctx, `
		SELECT pos, tenant_id, run_id, def_name, change_seq, state_version, status, kind, state
		FROM workflow_changes ORDER BY pos`)
	if err != nil {
		h.t.Fatalf("read workflow_changes: %v", err)
	}
	defer r.Close()
	var out []mysqlFeedRow
	for r.Next() {
		var row mysqlFeedRow
		if err := r.Scan(&row.Pos, &row.TenantID, &row.RunID, &row.DefName, &row.ChangeSeq, &row.StateVersion, &row.Status, &row.Kind, &row.State); err != nil {
			h.t.Fatalf("scan workflow_changes: %v", err)
		}
		out = append(out, row)
	}
	if err := r.Err(); err != nil {
		h.t.Fatalf("read workflow_changes: %v", err)
	}
	return out
}

func (h *feedHarness) count() int {
	h.t.Helper()
	var n int
	if err := h.db.QueryRowContext(h.ctx, `SELECT COUNT(*) FROM workflow_changes`).Scan(&n); err != nil {
		h.t.Fatalf("count workflow_changes: %v", err)
	}
	return n
}

func (h *feedHarness) rowsFor(runID string) []mysqlFeedRow {
	h.t.Helper()
	var out []mysqlFeedRow
	for _, r := range h.rows() {
		if r.RunID == runID {
			out = append(out, r)
		}
	}
	return out
}

// assertContiguousRun is the feed's position predicate on MySQL. The counter is NOT reset by enable or disable (positions stay monotonic across epochs),
// so the property is "the rows present are a contiguous run whose top is the counter", NEVER "1..N". The empty set is the base case and is a contiguous
// run: an enable clears the three tenant tables, so a test that reads the feed immediately afterwards legitimately sees zero rows.
func (h *feedHarness) assertContiguousRun(where string) {
	h.t.Helper()
	var lo, hi sql.NullInt64
	var cnt int64
	if err := h.db.QueryRowContext(h.ctx, `SELECT COUNT(*), MIN(pos), MAX(pos) FROM workflow_changes`).Scan(&cnt, &lo, &hi); err != nil {
		h.t.Fatalf("%s: read the position range: %v", where, err)
	}
	if cnt == 0 {
		return
	}
	if hi.Int64-lo.Int64+1 != cnt {
		h.t.Fatalf("%s: the positions are not a contiguous run: %d row(s) spanning %d..%d (a gap or a duplicate)", where, cnt, lo.Int64, hi.Int64)
	}
	if pos := h.counterPos(); hi.Int64 != pos {
		h.t.Fatalf("%s: the highest position is %d and the counter reads %d -- a position was allocated outside the counter's lock", where, hi.Int64, pos)
	}
}

// assertChangeSeqContiguous checks one run's own sequence: 1, 2, ... with no gap and no duplicate.
func (h *feedHarness) assertChangeSeqContiguous(runID string) {
	h.t.Helper()
	rows := h.rowsFor(runID)
	for i, r := range rows {
		if r.ChangeSeq != int64(i)+1 {
			h.t.Fatalf("run %s: change_seq at position %d is %d, want %d -- the sequence is not 1..N", runID, i, r.ChangeSeq, i+1)
		}
	}
}

// mustExec runs a statement that is expected to succeed.
func (h *feedHarness) mustExec(what, stmt string, args ...any) {
	h.t.Helper()
	if _, err := h.db.ExecContext(h.ctx, stmt, args...); err != nil {
		h.t.Fatalf("%s: %v", what, err)
	}
}

// deployFeedDef creates the workflow definition the harness's runs use. DeployWorkflowDef is idempotent per (name, version).
func (h *feedHarness) deployFeedDef(name string, version int) {
	h.t.Helper()
	if err := h.store.DeployWorkflowDef(h.ctx, &WorkflowDef{
		Name: name, Version: version, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1,
	}); err != nil {
		h.t.Fatalf("deploy %s v%d: %v", name, version, err)
	}
}

// startRun creates one run of the given definition and returns its id.
func (h *feedHarness) startRun(runID, defName string, version int) {
	h.t.Helper()
	if _, _, err := h.store.StartNewRun(h.ctx, runID, defName, version, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		h.t.Fatalf("start run %s: %v", runID, err)
	}
}

// waitForMySQLFeedCondition polls cond until it holds or the bound expires. It never sleeps to "let it settle": on expiry it says what it was waiting for.
func waitForMySQLFeedCondition(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out after %s waiting for %s", d, what)
}
