package engine

// cleat#4553 (MySQL, setter and reset-epoch): migration 021's two procedures, called as the DSN's user (the operator path; MySQL has no tenant role to refuse,
// so there is no operator-only test: see the migration's header).

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func (h *feedHarness) retention() int {
	h.t.Helper()
	var d int
	if err := h.db.QueryRowContext(h.ctx, `SELECT retention_days FROM change_feed_switch WHERE id = 1`).Scan(&d); err != nil {
		h.t.Fatalf("read the retention: %v", err)
	}
	return d
}

func (h *feedHarness) callSetRetention(v any) (int, error) {
	var d int
	err := h.db.QueryRowContext(h.ctx, `CALL change_feed_set_retention(?)`, v).Scan(&d)
	return d, err
}

func mysqlErrNumber(err error) uint16 {
	var me *mysql.MySQLError
	if errors.As(err, &me) {
		return me.Number
	}
	return 0
}

func TestTheMySQLRetentionSetterStoresAndReturnsTheValue(t *testing.T) {
	h := newFeedHarness(t, 0)
	// Precondition: ROW_COUNT() is rows CHANGED unless the DSN sets clientFoundRows; with the flag the mutant (a ROW_COUNT check) could not go red.
	if strings.Contains(strings.ToLower(mustEnvDSN(t)), "clientfoundrows=true") {
		t.Fatalf("setup: the DSN sets clientFoundRows=true, which makes ROW_COUNT() report matched rows; this test cannot tell the procedure from a ROW_COUNT check")
	}
	epoch, changed := h.epoch(), h.changedAt()
	for i := 0; i < 2; i++ {
		got, err := h.callSetRetention(3)
		if err != nil || got != 3 {
			t.Fatalf("call %d: got %d, err %v; want 3 (a second identical call changes no row and must still succeed)", i+1, got, err)
		}
	}
	if h.retention() != 3 {
		t.Fatalf("stored retention = %d, want 3", h.retention())
	}
	if h.epoch() != epoch || h.enabled() || h.changedAt() != changed {
		t.Fatalf("the setter changed the epoch, the switch or changed_at")
	}
}

func (h *feedHarness) changedAt() string {
	h.t.Helper()
	var s string
	if err := h.db.QueryRowContext(h.ctx, `SELECT CAST(changed_at AS CHAR) FROM change_feed_switch WHERE id = 1`).Scan(&s); err != nil {
		h.t.Fatalf("read changed_at: %v", err)
	}
	return s
}

func TestTheMySQLRetentionSetterRefusesABadCall(t *testing.T) {
	h := newFeedHarness(t, 0)
	before := h.retention()
	for _, v := range []any{0, -1, nil} {
		_, err := h.callSetRetention(v)
		if mysqlErrNumber(err) != 1644 || !strings.Contains(err.Error(), "positive whole number of days") {
			t.Errorf("set_retention(%v): err = %v, want 1644 with the procedure's own text (the table's CHECK would refuse with 3819)", v, err)
		}
	}
	if _, err := h.callSetRetention(2147483647); err == nil {
		t.Errorf("set_retention(2147483647) succeeded; the sweep's NOW() - INTERVAL cannot evaluate it")
	} else {
		t.Logf("set_retention(2147483647) refused with MySQL error %d: %v", mysqlErrNumber(err), err)
	}
	if h.retention() != before {
		t.Fatalf("a refused call changed the stored retention: %d -> %d", before, h.retention())
	}
	h.mustExec("delete the switch row", `DELETE FROM change_feed_switch`)
	if _, err := h.callSetRetention(3); err == nil || !strings.Contains(err.Error(), "has no row") {
		t.Fatalf("with no switch row: err = %v, want the no-row refusal", err)
	}
}

func TestTheNextMySQLSweepUsesTheNewRetention(t *testing.T) {
	h := newSweepFixture(t)
	h.seedMyFeedRow(ownTenant(h), "a", 1, "3 DAY")
	if out := sweepMy(t, h.store); out.Swept || out.RowsDeleted != 0 {
		t.Fatalf("with retention 7 a 3-day-old row was swept: %+v", out)
	}
	if got, err := h.callSetRetention(2); err != nil || got != 2 {
		t.Fatalf("set_retention(2) = %d, %v", got, err)
	}
	if out := sweepMy(t, h.store); !out.Swept || out.RowsDeleted != 1 {
		t.Fatalf("after set_retention(2) the next sweep = %+v, want the row deleted", out)
	}
}

func TestResettingTheMySQLEpochEmptiesTheFeedAndKeepsTheSwitch(t *testing.T) {
	mysqlChangeFeedSkipIfUnset(t) // the parent skips, not only its subtests, so the ledger counts it
	for _, on := range []bool{true, false} {
		name := "feed off"
		if on {
			name = "feed on"
		}
		t.Run(name, func(t *testing.T) {
			h := newSweepFixture(t)
			tn := ownTenant(h)
			h.seedMyFeedRow(tn, "a", 1, "1 DAY")
			h.markMy(tn, 0)
			h.headMy(tn, "g", "1 DAY")
			h.setRetention(5)
			if !on {
				h.mustExec("switch off without wiping", `UPDATE change_feed_switch SET enabled = 0 WHERE id = 1`)
			}
			old := ChangeFeedCursor{Epoch: h.epoch(), Pos: ChangeFeedPosition{XID: 0}}
			before := h.epoch()
			var e string
			if err := h.db.QueryRow(`CALL change_feed_reset_epoch()`).Scan(&e); err != nil {
				t.Fatalf("reset: %v", err)
			}
			if e == before || h.epoch() != e {
				t.Fatalf("epoch %q -> %q (returned %q): not changed", before, h.epoch(), e)
			}
			for _, tbl := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
				if n := h.countWhere(tbl, "1=1"); n != 0 {
					t.Fatalf("%s has %d rows after the reset", tbl, n)
				}
			}
			if h.enabled() != on || h.retention() != 5 {
				t.Fatalf("the reset changed enabled (%v, want %v) or retention (%d, want 5)", h.enabled(), on, h.retention())
			}
			if !on {
				return
			}
			if _, err := readMy(t, h.store, &old, 10); !errors.Is(err, ErrChangeFeedCursorExpired) {
				t.Fatalf("an old cursor after the reset: err = %v, want expired", err)
			}
			latestMy(t, h.store)
		})
	}
}

// TestResettingTheMySQLEpochWaitsForAnInFlightWriterBeforeTouchingTheFeed: the reset must wait at its FIRST locking read, the switch's, holding no feed-table lock.
func TestResettingTheMySQLEpochWaitsForAnInFlightWriterBeforeTouchingTheFeed(t *testing.T) {
	h := newSweepFixture(t, "run1")
	tn := ownTenant(h)
	emitCommitted(t, h.db, "run1")
	h.markMy(tn, 0)
	for _, tbl := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks"} {
		if h.countWhere(tbl, "1=1") == 0 {
			t.Fatalf("setup: %s is empty: the reset's DELETEs would lock nothing", tbl)
		}
	}
	holder, hid := holdSwitchShared(t, h.db)
	done := make(chan error, 1)
	go func() {
		var e string
		done <- h.db.QueryRow(`CALL change_feed_reset_epoch()`).Scan(&e)
	}()
	waiter := requireWaiterOnSwitch(t, h.db, hid)
	requireNoFeedLocksHeldBy(t, h.db, waiter)
	if _, err := holder.Exec(`UPDATE workflow_instances SET query_state = JSON_OBJECT('n', 'late') WHERE id = 'run1'`); err != nil {
		t.Fatalf("the holder's write: %v", err)
	}
	if err := holder.Commit(); err != nil {
		t.Fatalf("commit the holder: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reset: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("the reset did not finish after the writer committed")
	}
	if n := h.count(); n != 0 {
		t.Fatalf("%d feed rows remain: the writer's row survived a reset that ran after it", n)
	}
}

// TestTheMySQLRetentionSetterWaitsForAnInFlightWriter characterises MySQL, not our code: the setter's UPDATE takes the switch row's X lock, which no line of ours can
// drop, so there is no mutant for it.
func TestTheMySQLRetentionSetterWaitsForAnInFlightWriter(t *testing.T) {
	h := newSweepFixture(t)
	holder, hid := holdSwitchShared(t, h.db)
	done := make(chan struct {
		d   int
		err error
	}, 1)
	go func() {
		d, err := h.callSetRetention(3)
		done <- struct {
			d   int
			err error
		}{d, err}
	}()
	requireWaiterOnSwitch(t, h.db, hid)
	if err := holder.Rollback(); err != nil {
		t.Fatalf("release: %v", err)
	}
	select {
	case r := <-done:
		if r.err != nil || r.d != 3 {
			t.Fatalf("set_retention = %d, %v", r.d, r.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("the setter did not finish after the holder released")
	}
}

func TestAMySQLResetEpochThatFailsPartWayLeavesTheOldStateAndNoOpenTransaction(t *testing.T) {
	h := newSweepFixture(t)
	tn := ownTenant(h)
	h.seedMyFeedRow(tn, "a", 1, "1 DAY")
	h.markMy(tn, 0)
	h.headMy(tn, "g", "1 DAY")
	h.mustExec("a failing trigger", `CREATE TRIGGER t_fail_heads BEFORE DELETE ON workflow_change_heads FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'injected'`)
	before := h.epoch()
	ctx := context.Background()
	conn, err := h.db.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer conn.Close()
	var e string
	if err := conn.QueryRowContext(ctx, `CALL change_feed_reset_epoch()`).Scan(&e); err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("reset err = %v, want the injected failure", err)
	}
	var in int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.innodb_trx WHERE trx_mysql_thread_id = CONNECTION_ID()`).Scan(&in); err != nil || in != 0 {
		t.Fatalf("open InnoDB transactions on the caller connection = %d, %v after a failed reset: the procedure left a transaction open", in, err)
	}
	if h.epoch() != before || h.countWhere("workflow_change_marks", "1=1") != 1 || h.countWhere("workflow_changes", "1=1") != 1 {
		t.Fatalf("a failed reset changed the epoch or emptied a table")
	}
	h.mustExec("drop the trigger", `DROP TRIGGER t_fail_heads`)
	h.mustExec("delete the switch row", `DELETE FROM change_feed_switch`)
	if err := h.db.QueryRow(`CALL change_feed_reset_epoch()`).Scan(&e); err == nil || !strings.Contains(err.Error(), "has no row") {
		t.Fatalf("with no switch row: err = %v", err)
	}
	if h.countWhere("workflow_changes", "1=1") != 1 {
		t.Fatalf("a reset with no switch row emptied the feed")
	}
}
