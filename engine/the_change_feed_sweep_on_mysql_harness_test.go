package engine

// cleat#4553 (MySQL, sweeper and setter): helpers for the sweeper, setter and reset-epoch tests.
//
// FIXTURE ORDER IS THE REVERSE OF THE READ HARNESS'S. change_feed_enable DELETEs the three feed tables (018), and these tests seed workflow_changes, marks and
// heads DIRECTLY rather than through a run. So they ENABLE FIRST, THEN SEED. A row seeded before h.enable() would be wiped and the test would report "no
// position" for a vacuous reason. Every seeding helper asserts that the switch is on and otherwise fails as a SETUP failure.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"
)

// newSweepFixture builds a private database with the feed enabled and the read fixture's definition deployed. Runs a test needs are started by the caller
// BEFORE enable is called, so use newSweepFixtureWithRuns for those.
func newSweepFixture(t *testing.T, runIDs ...string) *feedHarness {
	t.Helper()
	h := newFeedHarness(t, 0)
	h.deployFeedDef(readDef, 1)
	for _, id := range runIDs {
		h.startRun(id, readDef, 1)
	}
	h.enable()
	return h
}

func (h *feedHarness) requireEnabled(what string) {
	h.t.Helper()
	if !h.enabled() {
		h.t.Fatalf("setup: %s needs the feed on (change_feed_enable wipes the tables, so enable FIRST and seed after)", what)
	}
}

// seedMyFeedRow inserts one workflow_changes row for tenant with an explicit position, aged by age (a MySQL interval such as "10 DAY"), and raises the counter
// to cover it so the read's `pos <= hi` includes it.
func (h *feedHarness) seedMyFeedRow(tenant, runID string, pos int64, age string) {
	h.t.Helper()
	h.requireEnabled("seedMyFeedRow")
	h.mustExec("seed a feed row",
		`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, state_version, status, kind, changed_at, state, pos)
		 VALUES (?, ?, ?, 1, 0, 'running', 'changed', NOW(6) - INTERVAL `+age+`, JSON_OBJECT('n', 1), ?)`, tenant, readDef, runID, pos)
	h.mustExec("raise the counter", `UPDATE change_feed_counter SET pos = GREATEST(pos, ?) WHERE id = 1`, pos)
}

func (h *feedHarness) markMy(tenant string, pos int64) {
	h.t.Helper()
	h.requireEnabled("markMy")
	h.mustExec("seed a mark", `INSERT INTO workflow_change_marks (tenant_id, low_water_pos) VALUES (?, ?) ON DUPLICATE KEY UPDATE low_water_pos = VALUES(low_water_pos)`, tenant, pos)
}

func (h *feedHarness) headMy(tenant, runID, age string) {
	h.t.Helper()
	h.requireEnabled("headMy")
	h.mustExec("seed a head", `INSERT INTO workflow_change_heads (tenant_id, run_id, change_seq, last_status, changed_at) VALUES (?, ?, 1, 'running', NOW(6) - INTERVAL `+age+`)`, tenant, runID)
}

func (h *feedHarness) storedMark(tenant string) (int64, bool) {
	h.t.Helper()
	var v int64
	err := h.db.QueryRowContext(h.ctx, `SELECT low_water_pos FROM workflow_change_marks WHERE tenant_id = ?`, tenant).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		h.t.Fatalf("read the mark: %v", err)
	}
	return v, true
}

func (h *feedHarness) countWhere(table, where string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.db.QueryRowContext(h.ctx, `SELECT COUNT(*) FROM `+table+` WHERE `+where, args...).Scan(&n); err != nil {
		h.t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func (h *feedHarness) setRetention(days int) {
	h.t.Helper()
	h.mustExec("set the retention", `UPDATE change_feed_switch SET retention_days = ? WHERE id = 1`, days)
}

func sweepMy(t *testing.T, st *MySQLStore) ChangeFeedSweep {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := st.SweepChangeFeed(ctx)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	return out
}

// innodbTrxIDOn is innodbTransactionID (a_mysql_parent_close_policy_that_loses_a_deadlock_is_run_again_test.go) keyed on OBJECT_NAME = object: a holder that
// only locked the switch has no lock on workflow_instances.
func innodbTrxIDOn(ctx context.Context, t *testing.T, tx *sql.Tx, object string) uint64 {
	t.Helper()
	id, err := innodbTrxIDOnErr(ctx, tx, object)
	if err != nil {
		t.Fatalf("%v", err)
	}
	return id
}

// innodbTrxIDOnErr is the same read for a caller that is not the test goroutine (a hook), which must not call t.Fatalf.
func innodbTrxIDOnErr(ctx context.Context, tx *sql.Tx, object string) (uint64, error) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		var id uint64
		err := tx.QueryRowContext(ctx, `SELECT DISTINCT l.ENGINE_TRANSACTION_ID FROM performance_schema.data_locks l JOIN performance_schema.threads th ON th.THREAD_ID = l.THREAD_ID WHERE th.PROCESSLIST_ID = CONNECTION_ID() AND l.OBJECT_NAME = ? LIMIT 1`, object).Scan(&id)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, sql.ErrNoRows) || time.Now().After(deadline) {
			return 0, fmt.Errorf("read the InnoDB transaction id on %s: %w", object, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// holdSwitchShared opens a transaction that takes only S on the switch row: what an emitting writer holds before it writes any feed or head row.
func holdSwitchShared(t *testing.T, db *sql.DB) (*sql.Tx, uint64) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	var en int
	if err := tx.QueryRowContext(ctx, `SELECT enabled FROM change_feed_switch WHERE id = 1 FOR SHARE`).Scan(&en); err != nil {
		t.Fatalf("hold the switch: %v", err)
	}
	return tx, innodbTrxIDOn(ctx, t, tx, "change_feed_switch")
}

// requireWaiterOnSwitch waits for a transaction that is waiting, ON change_feed_switch, for blocker, and returns it. A wait on any other object does not count.
func requireWaiterOnSwitch(t *testing.T, db *sql.DB, blocker uint64) uint64 {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		var w uint64
		err := db.QueryRow(`SELECT w.REQUESTING_ENGINE_TRANSACTION_ID FROM performance_schema.data_lock_waits w
		   JOIN performance_schema.data_locks l ON l.ENGINE_LOCK_ID = w.REQUESTING_ENGINE_LOCK_ID
		  WHERE w.BLOCKING_ENGINE_TRANSACTION_ID = ? AND l.OBJECT_NAME = 'change_feed_switch' LIMIT 1`, blocker).Scan(&w)
		if err == nil {
			return w
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("no transaction waited ON change_feed_switch for InnoDB transaction %d within 10s: a failure of the check's setup, not a finding about the code", blocker)
	return 0
}

// requireNoFeedLocksHeldBy fails when the waiting transaction already holds any lock on a feed table: it then reached the switch AFTER touching them.
func requireNoFeedLocksHeldBy(t *testing.T, db *sql.DB, waiter uint64) {
	t.Helper()
	rows, err := db.Query(`SELECT OBJECT_NAME, LOCK_TYPE, LOCK_MODE FROM performance_schema.data_locks
	   WHERE ENGINE_TRANSACTION_ID = ? AND OBJECT_SCHEMA = DATABASE() AND OBJECT_NAME IN ('workflow_changes','workflow_change_heads','workflow_change_marks')`, waiter)
	if err != nil {
		t.Fatalf("read the waiter's locks: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var o, ty, m string
		if err := rows.Scan(&o, &ty, &m); err != nil {
			t.Fatalf("scan: %v", err)
		}
		t.Errorf("the waiting transaction already holds %s %s %s: it reached the switch AFTER touching the feed tables, so it did not wait at its first locking read", o, ty, m)
	}
}

func mustEnvDSN(t *testing.T) string {
	t.Helper()
	d, _ := mysqlChangeFeedDSN(t)
	return d
}
