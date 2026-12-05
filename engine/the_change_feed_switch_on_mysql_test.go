package engine

// cleat#4553 (MySQL). The switch: every call changes the epoch and empties the three tenant tables, a missing switch row makes both procedures refuse, and
// an ordinary write to workflow_instances still succeeds in that database (the capture path treats a missing switch row as "off", never as an error).
//
// The emptying arm seeds one row into each of the three tenant tables first: "emptied" and "was empty" are otherwise the same observation.
//
// Mutant: delete `DELETE FROM workflow_changes;` from change_feed_enable. The emptying arm reds on workflow_changes, not on a compile error.

import (
	"errors"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestTheChangeFeedSwitchOnMySQL(t *testing.T) {
	h := newFeedHarness(t, 0)

	if h.enabled() {
		t.Fatal("the feed is on after migration; it must ship off")
	}

	seed := func() {
		t.Helper()
		h.mustExec("seed workflow_changes", `INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind, pos) VALUES (?, 'feed-def', 'seed-run', 1, 'created', 1)`, DefaultTenantUUID)
		h.mustExec("seed workflow_change_heads", `INSERT INTO workflow_change_heads (tenant_id, run_id) VALUES (?, 'seed-run')`, DefaultTenantUUID)
		h.mustExec("seed workflow_change_marks", `INSERT INTO workflow_change_marks (tenant_id, low_water_pos) VALUES (?, 0)`, DefaultTenantUUID)
	}
	counts := func() (changes, heads, marks int) {
		t.Helper()
		if err := h.db.QueryRowContext(h.ctx, `SELECT
			(SELECT COUNT(*) FROM workflow_changes),
			(SELECT COUNT(*) FROM workflow_change_heads),
			(SELECT COUNT(*) FROM workflow_change_marks)`).Scan(&changes, &heads, &marks); err != nil {
			t.Fatalf("count the three tenant tables: %v", err)
		}
		return
	}

	epoch0 := h.epoch()

	seed()
	epoch1 := h.enable()
	if epoch1 == epoch0 {
		t.Fatal("the first enable did not change the epoch")
	}
	if epoch1 != h.epoch() {
		t.Fatal("the epoch the procedure returned is not the one stored")
	}
	if !h.enabled() {
		t.Fatal("enabled reads back as off after an enable")
	}
	if c, hd, m := counts(); c != 0 || hd != 0 || m != 0 {
		t.Fatalf("after an enable the tenant tables hold %d changes / %d heads / %d marks, want 0/0/0", c, hd, m)
	}

	seed()
	epoch2 := h.enable()
	if epoch2 == epoch1 {
		t.Fatal("a repeated enable changed nothing; every call must generate a new epoch")
	}
	if c, hd, m := counts(); c != 0 || hd != 0 || m != 0 {
		t.Fatalf("after a repeated enable the tenant tables hold %d/%d/%d, want 0/0/0", c, hd, m)
	}

	seed()
	epoch3 := h.disable()
	if epoch3 == epoch2 {
		t.Fatal("a disable did not change the epoch")
	}
	if h.enabled() {
		t.Fatal("enabled reads back as on after a disable")
	}
	if c, hd, m := counts(); c != 0 || hd != 0 || m != 0 {
		t.Fatalf("after a disable the tenant tables hold %d/%d/%d, want 0/0/0", c, hd, m)
	}

	// The counter is not reset by enable or disable: positions stay monotonic across epochs. Seed a row at a position past zero and confirm neither
	// procedure rewound it.
	h.mustExec("advance the counter", `UPDATE change_feed_counter SET pos = 41 WHERE id = 1`)
	h.enable()
	if pos := h.counterPos(); pos != 41 {
		t.Fatalf("the counter reads %d after an enable, want 41: enable must not reset it", pos)
	}

	// A missing switch row: BOTH procedures refuse with SQLSTATE 45000. An ordinary write to workflow_instances still succeeds, because the capture path
	// treats a missing switch row as "off" (it must never turn a data write into an error).
	h.mustExec("delete the switch row", `DELETE FROM change_feed_switch WHERE id = 1`)
	for _, proc := range []string{"change_feed_enable", "change_feed_disable"} {
		var epoch string
		err := h.db.QueryRowContext(h.ctx, "CALL "+proc+"()").Scan(&epoch)
		if err == nil {
			t.Fatalf("%s returned %q on a database with no switch row, want a refusal", proc, epoch)
		}
		var myErr *mysql.MySQLError
		if !errors.As(err, &myErr) {
			t.Fatalf("%s failed with %T (%v), want a MySQL error", proc, err, err)
		}
		if string(myErr.SQLState[:]) != "45000" {
			t.Fatalf("%s failed with SQLSTATE %q (%v), want 45000", proc, string(myErr.SQLState[:]), err)
		}
	}

	// The end-to-end consequence the exploration left UNMEASURED: a write to a run is unaffected by the missing switch row.
	h.deployFeedDef("feed-switch", 1)
	if _, _, err := h.store.StartNewRun(h.ctx, "feed-switch-run", "feed-switch", 1, []byte(`{}`), "", DefaultTenantUUID, 0); err != nil {
		t.Fatalf("an INSERT into workflow_instances failed with the switch row missing: %v", err)
	}
	if _, err := h.db.ExecContext(h.ctx, `UPDATE workflow_instances SET query_state = CAST('{"a":"b"}' AS JSON) WHERE id = ?`, "feed-switch-run"); err != nil {
		t.Fatalf("an UPDATE of workflow_instances failed with the switch row missing: %v", err)
	}

	// Restore the row so the harness's cleanup (and any later assertion) is not reading a half-dismantled schema.
	h.mustExec("restore the switch row", `INSERT INTO change_feed_switch (id, epoch) VALUES (1, UUID())`)

	// A missing COUNTER row: enable refuses too, and the switch stays off. With the feed on, every emitting write bumps the counter and inserts its new
	// position; a missing row would leave the capture procedure's `SELECT pos INTO v_pos` with no value and fail the run's write with error 1048 on
	// `pos NOT NULL`. Refusing to enable is how that is kept out of a run's write path rather than discovered there.
	epochBeforeCounter := h.epoch()
	h.mustExec("delete the counter row", `DELETE FROM change_feed_counter WHERE id = 1`)
	var counterEpoch string
	err := h.db.QueryRowContext(h.ctx, "CALL change_feed_enable()").Scan(&counterEpoch)
	if err == nil {
		t.Fatalf("change_feed_enable returned %q with no counter row, want a refusal", counterEpoch)
	}
	var counterErr *mysql.MySQLError
	if !errors.As(err, &counterErr) {
		t.Fatalf("change_feed_enable failed with %T (%v), want a MySQL error", err, err)
	}
	if string(counterErr.SQLState[:]) != "45000" {
		t.Fatalf("change_feed_enable failed with SQLSTATE %q (%v), want 45000", string(counterErr.SQLState[:]), err)
	}
	if h.enabled() {
		t.Fatal("the switch turned on despite the refusal: a database with no counter row would now fail every emitting write")
	}
	if got := h.epoch(); got != epochBeforeCounter {
		t.Fatalf("the epoch changed from %q to %q on a refused enable", epochBeforeCounter, got)
	}
	h.mustExec("restore the counter row", `INSERT INTO change_feed_counter (id, pos) VALUES (1, 41)`)

	if h.count() != 0 {
		t.Fatalf("workflow_changes holds %d row(s) with the switch off, want 0", h.count())
	}
}
