package main

// cleat#4553 (MySQL, sweeper and setter): the worker's retention pass reaches *engine.MySQLStore's SweepChangeFeed through the type assertion at
// runRetentionSweepAt, with all three run-retention flags at 0, and does nothing noisy with the feed off.
//
// Each test owns a PRIVATE database (cleat4553_sweepw_<pid>_<n>), never the package's shared MySQL test database: change_feed_enable there would leave the
// emitting triggers on for the rest of the package's run, and CleanupMySQLTestData's deletes would then emit tombstones (mysqlCleanupTables holds none of the
// four feed tables). READ: production's w.store on MySQL is the *MySQLStore factory.OpenStore returns (cmd/cleat-worker/main.go, `store = s`); the only other
// assignment, `store = shardedStore`, is PostgreSQL's --shards path. So no wrapper hides the method.

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

var sweepWorkerDBs atomic.Int64

// privateMySQLWorkerDB is the one skip site of this file: an unset DSN skips, a set but unreachable one fails.
func privateMySQLWorkerDB(t *testing.T) (*sql.DB, *engine.MySQLStore, string) {
	t.Helper()
	base := os.Getenv("CLEAT_TEST_MYSQL")
	if base == "" {
		t.Skip("CLEAT_TEST_MYSQL not set, skipping the MySQL change feed worker tests")
	}
	admin, err := sql.Open("mysql", base)
	if err != nil {
		t.Fatalf("open the admin connection: %v", err)
	}
	defer admin.Close()
	if err := admin.Ping(); err != nil {
		t.Fatalf("CLEAT_TEST_MYSQL is set but unreachable: %v", err)
	}
	name := fmt.Sprintf("cleat4553_sweepw_%d_%d", os.Getpid(), sweepWorkerDBs.Add(1))
	if _, err := admin.Exec("DROP DATABASE IF EXISTS `" + name + "`"); err != nil {
		t.Fatalf("drop %s: %v", name, err)
	}
	if _, err := admin.Exec("CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci"); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	t.Cleanup(func() {
		c, err := sql.Open("mysql", base)
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Exec("DROP DATABASE IF EXISTS `" + name + "`")
	})
	cfg, err := mysql.ParseDSN(base)
	if err != nil {
		t.Fatalf("parse the DSN: %v", err)
	}
	cfg.DBName = name
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatalf("open %s: %v", name, err)
	}
	t.Cleanup(func() { db.Close() })
	testutil.SetupMySQLFullSchema(t, db)
	return db, engine.NewMySQLStore(db), name
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}
func (l *lockedBuf) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.b.String() }

func seedAgedFeedRows(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	var en int
	if err := db.QueryRow(`SELECT enabled FROM change_feed_switch WHERE id = 1`).Scan(&en); err != nil {
		t.Fatalf("setup: %v", err)
	}
	for i := 1; i <= n; i++ {
		if _, err := db.Exec(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, changed_at, state, pos)
			VALUES ('00000000-0000-0000-0000-000000000000', 'd', ?, 1, 0, 'running', 'changed', NOW(6) - INTERVAL 30 DAY, JSON_OBJECT('n', 1), ?)`, fmt.Sprintf("r%d", i), i); err != nil {
			t.Fatalf("setup: seed row %d: %v", i, err)
		}
	}
	if _, err := db.Exec(`UPDATE change_feed_counter SET pos = ? WHERE id = 1`, n); err != nil {
		t.Fatalf("setup: counter: %v", err)
	}
}

func feedRowCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM workflow_changes`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

// TestAMySQLWorkerWithAllRunRetentionFlagsAtZeroSweepsAnEnabledFeed is W2's known-positive: the same seed with the feed ON is swept.
func TestAMySQLWorkerWithAllRunRetentionFlagsAtZeroSweepsAnEnabledFeed(t *testing.T) {
	db, store, _ := privateMySQLWorkerDB(t)
	if _, err := db.Exec(`CALL change_feed_enable()`); err != nil {
		t.Fatalf("enable: %v", err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`CALL change_feed_disable()`)
		for _, tbl := range []string{"workflow_change_marks", "workflow_change_heads", "workflow_changes"} {
			_, _ = db.Exec(`DELETE FROM ` + tbl)
		}
	})
	seedAgedFeedRows(t, db, 3)
	w := newTestWorkerFromStore(store)
	buf := &lockedBuf{}
	w.logger = slog.New(slog.NewTextHandler(buf, nil))
	w.runRetentionSweepAt(time.Now(), 0, 0, 0)
	if n := feedRowCount(t, db); n != 0 {
		t.Fatalf("%d feed rows remain after a retention pass with all three flags at 0; log: %s", n, buf.String())
	}
	var mark int
	if err := db.QueryRowContext(context.Background(), `SELECT low_water_pos FROM workflow_change_marks`).Scan(&mark); err != nil || mark != 3 {
		t.Fatalf("mark = %d, %v; want 3", mark, err)
	}
	if !bytes.Contains([]byte(buf.String()), []byte("retention: swept the change feed")) {
		t.Fatalf("the log has no \"retention: swept the change feed\" line: %s", buf.String())
	}
}

func TestAMySQLWorkerWithTheFeedOffSweepsNothingAndLogsNothing(t *testing.T) {
	db, store, _ := privateMySQLWorkerDB(t)
	var en int
	if err := db.QueryRow(`SELECT enabled FROM change_feed_switch WHERE id = 1`).Scan(&en); err != nil || en != 0 {
		t.Fatalf("setup: the switch reads enabled=%d (%v), want 0: the off state must be this test's own", en, err)
	}
	seedAgedFeedRows(t, db, 3)
	w := newTestWorkerFromStore(store)
	buf := &lockedBuf{}
	w.logger = slog.New(slog.NewTextHandler(buf, nil))
	w.runRetentionSweepAt(time.Now(), 0, 0, 0)
	if n := feedRowCount(t, db); n != 3 {
		t.Fatalf("%d feed rows remain, want 3: a feed that is off was swept", n)
	}
	if bytes.Contains([]byte(buf.String()), []byte("change feed")) {
		t.Fatalf("the log mentions the change feed with the feed off: %s", buf.String())
	}
}
