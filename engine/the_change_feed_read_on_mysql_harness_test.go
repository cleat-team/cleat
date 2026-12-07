package engine

// cleat#4553 (MySQL, read): helpers shared by the MySQL change feed read tests.
//
// ORDER OF FIXTURES. change_feed_enable DELETEs the three tenant tables, so a run started BEFORE h.enable() leaves no `created` row in the feed, and a run
// started after it leaves one. These tests build their runs first and enable second, so a page holds exactly the rows a test emits with emitCommitted /
// emitOpen and "change_seq n then n+1" and the row counts line up.

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
	"time"
)

const readDef = "readdef"

var readNonce atomic.Int64

// newReadFixture builds a private database, starts one run of readDef per id in runIDs, and then enables the feed (see the file header for the order).
func newReadFixture(t *testing.T, runIDs ...string) *feedHarness {
	t.Helper()
	h := newFeedHarness(t, 0)
	h.deployFeedDef(readDef, 1)
	for _, id := range runIDs {
		h.startRun(id, readDef, 1)
	}
	h.enable()
	return h
}

func readMy(t *testing.T, st *MySQLStore, after *ChangeFeedCursor, limit int) (ChangeFeedPage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, After: after, Limit: limit})
}

func latestMy(t *testing.T, st *MySQLStore) ChangeFeedCursor {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	p, err := st.ReadChanges(ctx, ChangeFeedRead{DefName: readDef, Latest: true})
	if err != nil {
		t.Fatalf("read latest: %v", err)
	}
	if len(p.Rows) != 0 {
		t.Fatalf("a latest read returned %d rows, want 0", len(p.Rows))
	}
	return p.Next
}

func mustRead(t *testing.T, st *MySQLStore, after ChangeFeedCursor, limit int) ChangeFeedPage {
	t.Helper()
	p, err := readMy(t, st, &after, limit)
	if err != nil {
		t.Fatalf("read after %+v: %v", after.Pos, err)
	}
	return p
}

func rowPositions(p ChangeFeedPage) []uint64 {
	var out []uint64
	for _, r := range p.Rows {
		out = append(out, r.Pos.XID)
	}
	return out
}

// emitUpdate runs, in tx, an UPDATE of the run's query_state to a value that differs semantically from the current one (the trigger compares JSON
// semantically, so a whitespace rewrite emits nothing). It then checks that exactly one feed row appeared for the run, and otherwise fails as a SETUP
// failure, not as a finding about the read. It returns the new row's position.
func emitUpdate(t *testing.T, ctx context.Context, tx *sql.Tx, runID string, pad int) uint64 {
	t.Helper()
	count := func() int {
		var n int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM workflow_changes WHERE run_id = ?`, runID).Scan(&n); err != nil {
			t.Fatalf("setup: count the feed rows of %s: %v", runID, err)
		}
		return n
	}
	before := count()
	if _, err := tx.ExecContext(ctx, `UPDATE workflow_instances SET query_state = JSON_OBJECT('n', CONCAT(?, REPEAT('x', ?))) WHERE id = ?`,
		readNonce.Add(1), pad, runID); err != nil {
		t.Fatalf("setup: update run %s: %v", runID, err)
	}
	if got := count() - before; got != 1 {
		t.Fatalf("setup: the UPDATE of run %s emitted %d feed rows, want 1: this is a failure of the test's setup (is the switch on? did the value change?), not a finding about the read", runID, got)
	}
	var pos uint64
	if err := tx.QueryRowContext(ctx, `SELECT pos FROM workflow_changes WHERE run_id = ? ORDER BY pos DESC LIMIT 1`, runID).Scan(&pos); err != nil {
		t.Fatalf("setup: read the new row's position: %v", err)
	}
	return pos
}

// emitCommitted emits one feed row for runID in its own committed transaction and returns its position.
func emitCommitted(t *testing.T, db *sql.DB, runID string) uint64 {
	return emitCommittedPad(t, db, runID, 0)
}

func emitCommittedPad(t *testing.T, db *sql.DB, runID string, pad int) uint64 {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback()
	pos := emitUpdate(t, ctx, tx, runID, pad)
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return pos
}

// emitOpen emits one feed row for runID in a transaction that STAYS OPEN, returns it with its position and its InnoDB transaction id, and rolls it back in
// t.Cleanup if the test has not ended it.
func emitOpen(t *testing.T, db *sql.DB, runID string) (tx *sql.Tx, pos uint64, id uint64) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	pos = emitUpdate(t, ctx, tx, runID, 0)
	id, _ = innodbTransactionID(ctx, t, tx)
	return tx, pos, id
}

// startWriter starts a second writer on runID in a goroutine that OWNS its transaction. While another transaction holds the counter's lock it blocks on it.
// Its t.Cleanup cancels the context FIRST (cleanups are LIFO, so this runs before an earlier emitOpen's rollback) and waits a bounded time, so a failing test
// cannot hang in cleanup. The test never calls Rollback on this transaction.
func startWriter(t *testing.T, db *sql.DB, runID string) <-chan error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errc, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			errc <- err
			return
		}
		defer tx.Rollback() // a no-op after Commit
		if _, err = tx.ExecContext(ctx, `UPDATE workflow_instances SET query_state = JSON_OBJECT('n', ?) WHERE id = ?`, readNonce.Add(1), runID); err == nil {
			err = tx.Commit()
		}
		errc <- err
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Errorf("the writer did not return within 10s of its context being cancelled")
		}
	})
	return errc
}

func waitWriter(t *testing.T, errc <-chan error) {
	t.Helper()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("the second writer: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the second writer did not commit within 10s after the first transaction ended")
	}
}

func requireWaiterOn(t *testing.T, db *sql.DB, blocker uint64) {
	t.Helper()
	if _, ok := waitForMySQLLockWaitOn(context.Background(), db, blocker, 10*time.Second); !ok {
		t.Fatalf("no transaction waited on T1 (InnoDB id %d) within 10s: this is a failure of the check's setup, not a finding about the read", blocker)
	}
}
