package engine

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

// cleat#4553, slice 3b. admin.change_feed_reset_epoch (migration 017): a new epoch, the three feed tables emptied, the switch untouched.

var resetTenants = []string{"aaaaaaaa-0000-4000-8000-000000004553", "bbbbbbbb-0000-4000-8000-000000004553"}

func seedResetRows(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, tenant := range resetTenants {
		for _, tbl := range changeFeedTables {
			asRole(t, db, "cleat_app", tenant, true, func(tx *sql.Tx) {
				if _, err := tx.Exec(changeFeedInsert[tbl], tenant); err != nil {
					t.Fatalf("seeding %s: %v", tbl, err)
				}
			})
		}
	}
	// a restored head carries the old cluster's xid; a superuser sets it so "cleared" is observable
	if _, err := db.Exec(`UPDATE workflow_change_heads SET last_xact = '123456'::xid8`); err != nil {
		t.Fatalf("setting last_xact: %v", err)
	}
	for _, tbl := range changeFeedTables {
		if n := countRows(t, db, tbl); n != 2 {
			t.Fatalf("PRECONDITION FAILED: %s holds %d rows after seeding, want 2", tbl, n)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_change_heads WHERE last_xact IS NOT NULL`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("PRECONDITION FAILED: %d heads carry last_xact (err %v), want 2", n, err)
	}
}

func TestResettingTheEpochEmptiesTheFeedAndKeepsTheSwitch(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_feed_reset_epoch")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false} {
		if on {
			enableFeed(t, db, schema)
		} else if _, err := db.Exec(`SELECT admin.change_feed_disable($1)`, schema); err != nil {
			t.Fatal(err)
		}
		seedResetRows(t, db)
		var seqBefore int64
		if err := db.QueryRow(`SELECT max(seq) FROM workflow_changes`).Scan(&seqBefore); err != nil {
			t.Fatal(err)
		}
		before := readSwitch(t, db)
		if before.enabled != on {
			t.Fatalf("PRECONDITION: enabled = %v, want %v", before.enabled, on)
		}
		var ret string
		if err := db.QueryRow(`SELECT admin.change_feed_reset_epoch($1)::text`, schema).Scan(&ret); err != nil {
			t.Fatalf("reset_epoch: %v", err)
		}
		after := readSwitch(t, db)
		if after.enabled != on {
			t.Errorf("enabled = %v after a reset, want %v: a reset must not change the switch", after.enabled, on)
		}
		if after.epoch == before.epoch || ret != after.epoch {
			t.Errorf("epoch %s -> %s, returned %s: want a new stored epoch returned", before.epoch, after.epoch, ret)
		}
		for _, tbl := range changeFeedTables {
			if n := countRows(t, db, tbl); n != 0 {
				t.Errorf("enabled=%v: %s holds %d row(s) after the reset, want 0", on, tbl, n)
			}
		}
		asRole(t, db, "cleat_app", resetTenants[0], false, func(tx *sql.Tx) {
			var seqAfter int64
			if err := tx.QueryRow(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind) VALUES ($1, 'd', 'r', 1, 'created') RETURNING seq`, resetTenants[0]).Scan(&seqAfter); err != nil {
				t.Fatal(err)
			}
			if seqAfter <= seqBefore {
				t.Errorf("seq restarted: %d after the reset, %d before", seqAfter, seqBefore)
			}
		})
	}
}

// TestAResetEpochLeavesAFreshCursorReadable: a mark carrying the old cluster's xid space sits above a fresh cursor and answers 410 for ever, until the reset clears it.
func TestAResetEpochLeavesAFreshCursorReadable(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_reset_marks", false)
	enableFeed(t, db, schema)
	bound := feedXmin(t, db)
	if _, err := db.Exec(`INSERT INTO workflow_change_marks (tenant_id, low_water_xid, low_water_seq) VALUES ($1, $2::text::xid8, 0)`, store.tenantID, bound+1000000); err != nil {
		t.Fatal(err)
	}
	read := func() error {
		_, err := store.ReadChanges(context.Background(), ChangeFeedRead{DefName: feedDefName, After: ptrCursor(feedLatest(t, store))})
		return err
	}
	if err := read(); !errors.Is(err, ErrChangeFeedCursorExpired) {
		t.Fatalf("precondition: a stale mark did not expire a fresh cursor (err = %v)", err)
	}
	if _, err := db.Exec(`SELECT admin.change_feed_reset_epoch($1)`, schema); err != nil {
		t.Fatal(err)
	}
	if err := read(); err != nil {
		t.Errorf("a fresh cursor after the reset: err = %v, want nil (the stale mark was not cleared)", err)
	}
}

func ptrCursor(c ChangeFeedCursor) *ChangeFeedCursor { return &c }

func TestAResetEpochThatFailsAfterItsFirstStatementLeavesTheOldState(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_feed_reset_atomic")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	enableFeed(t, db, schema)
	seedResetRows(t, db)
	before := readSwitch(t, db)
	if _, err := db.Exec(`CREATE FUNCTION feed_inject_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected failure after the truncate'; END $$;
		CREATE TRIGGER feed_inject BEFORE UPDATE ON change_feed_meta FOR EACH ROW EXECUTE FUNCTION feed_inject_failure()`); err != nil {
		t.Fatal(err)
	}
	err := db.QueryRow(`SELECT admin.change_feed_reset_epoch($1)`, schema).Scan(new(any))
	if err == nil || !strings.Contains(err.Error(), "injected failure") {
		t.Fatalf("the call: err = %v, want the injected failure", err)
	}
	if after := readSwitch(t, db); after != before {
		t.Errorf("the switch moved: %+v -> %+v", before, after)
	}
	for _, tbl := range changeFeedTables {
		if n := countRows(t, db, tbl); n != 2 {
			t.Errorf("%s holds %d rows after a failed reset, want the 2 it held", tbl, n)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM workflow_change_heads WHERE last_xact IS NOT NULL`).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d heads keep last_xact (err %v), want 2", n, err)
	}

	if _, err := db.Exec(`DROP TRIGGER feed_inject ON change_feed_meta; DELETE FROM change_feed_meta`); err != nil {
		t.Fatal(err)
	}
	err = db.QueryRow(`SELECT admin.change_feed_reset_epoch($1)`, schema).Scan(new(any))
	if sqlState(err) != "55000" {
		t.Errorf("a missing meta row: err = %v, want 55000", err)
	}
	for _, tbl := range changeFeedTables {
		if n := countRows(t, db, tbl); n != 2 {
			t.Errorf("%s holds %d rows after a refused reset, want 2", tbl, n)
		}
	}
}

func TestResettingTheEpochWaitsForAnInFlightWriter(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_feed_reset_wait")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	before := readSwitch(t, db)

	connA, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connA.Close()
	txA, err := connA.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = txA.Rollback()
		}
	}()
	if _, err := txA.Exec(`SET LOCAL ROLE ` + defaultTenantRole); err != nil {
		t.Fatal(err)
	}
	if _, err := txA.Exec(`SELECT pg_catalog.pg_advisory_xact_lock_shared($1, pg_catalog.hashtext($2))`, changeFeedLockNamespace, schema); err != nil {
		t.Fatal(err)
	}

	connB, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connB.Close()
	var pidB int
	if err := connB.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pidB); err != nil {
		t.Fatal(err)
	}
	if _, err := connB.ExecContext(ctx, `SET statement_timeout = '120s'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		at  time.Time
		err error
	}
	done := make(chan result, 1)
	go func() {
		err := connB.QueryRowContext(ctx, `SELECT admin.change_feed_reset_epoch($1)::text`, schema).Scan(new(string))
		done <- result{time.Now(), err}
	}()

	deadline := time.Now().Add(30 * time.Second)
	waiting := false
	for time.Now().Before(deadline) && !waiting {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM pg_locks WHERE pid = $1 AND locktype = 'advisory' AND NOT granted`, pidB).Scan(&n); err != nil {
			t.Fatal(err)
		}
		waiting = n > 0
		select {
		case r := <-done:
			t.Fatalf("reset_epoch returned (err %v) while a writer held the shared lock", r.err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !waiting {
		t.Fatalf("reset_epoch is not waiting on a lock: no ungranted advisory lock for pid %d within 30s", pidB)
	}
	if s := readSwitch(t, db); s != before {
		t.Errorf("the epoch changed while the writer was in flight: %+v -> %+v", before, s)
	}
	if err := txA.Commit(); err != nil {
		t.Fatal(err)
	}
	committed = true
	commitAt := time.Now()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("reset_epoch: %v", r.err)
		}
		if r.at.Before(commitAt) {
			t.Error("reset_epoch returned before the writer committed")
		}
	case <-time.After(30 * time.Second):
		t.Fatal("reset_epoch did not return within 30s of the writer's commit")
	}
	if after := readSwitch(t, db); after.epoch == before.epoch {
		t.Error("the epoch did not change")
	}
}
