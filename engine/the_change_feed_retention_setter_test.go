package engine

import (
	"database/sql"
	"strings"
	"testing"
)

// cleat#4553, slice 3b. admin.change_feed_set_retention (migration 017).

func storedRetention(t *testing.T, db *sql.DB) string {
	t.Helper()
	var s string
	if err := db.QueryRow(`SELECT retention::text FROM change_feed_meta`).Scan(&s); err != nil {
		t.Fatalf("reading the retention: %v", err)
	}
	return s
}

func TestTheChangeFeedRetentionSetterStoresAndReturnsTheValue(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_feed_retention_store")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	enableFeed(t, db, schema) // on, so "enabled is unchanged" is not vacuous
	before := readSwitch(t, db)
	if !before.enabled {
		t.Fatal("PRECONDITION: the feed is not enabled")
	}
	var ret string
	if err := db.QueryRow(`SELECT admin.change_feed_set_retention($1, '1 hour')::text`, schema).Scan(&ret); err != nil {
		t.Fatalf("admin.change_feed_set_retention: %v", err)
	}
	if stored := storedRetention(t, db); stored != "01:00:00" || ret != stored {
		t.Errorf("stored %q, returned %q, want both 01:00:00", stored, ret)
	}
	if after := readSwitch(t, db); after != before {
		t.Errorf("the switch changed: %+v -> %+v; a retention change must leave enabled and the epoch alone", before, after)
	}
}

func TestTheChangeFeedRetentionSetterRefusesABadCall(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_feed_retention_refuse")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	before := storedRetention(t, db)
	for _, v := range []string{"NULL", "'0'", "'-1 hour'", "'1 day -25 hours'"} {
		err := db.QueryRow(`SELECT admin.change_feed_set_retention($1, `+v+`::interval)`, schema).Scan(new(any))
		if sqlState(err) != "22023" || err == nil || !strings.Contains(err.Error(), "the retention must be a positive interval") {
			t.Errorf("retention %s: err = %v, want 22023 with the function's message (not the table check's 23514)", v, err)
		}
	}
	err := db.QueryRow(`SELECT admin.change_feed_set_retention($1, '1000000000 years')`, schema).Scan(new(any))
	if sqlState(err) != "22023" || err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("an overflowing retention: err = %v, want 22023 'too large'", err)
	}
	if after := storedRetention(t, db); after != before {
		t.Errorf("a refused call changed the retention: %q -> %q", before, after)
	}
	for _, bad := range []string{"", "no_such_schema"} {
		if err := db.QueryRow(`SELECT admin.change_feed_set_retention($1, '1 hour')`, bad).Scan(new(any)); err == nil {
			t.Errorf("schema %q did not raise", bad)
		}
	}
	if err := db.QueryRow(`SELECT admin.change_feed_set_retention(NULL, '1 hour')`).Scan(new(any)); err == nil {
		t.Error("a NULL schema did not raise")
	}

	if _, err := db.Exec(`DELETE FROM change_feed_meta`); err != nil {
		t.Fatal(err)
	}
	err = db.QueryRow(`SELECT admin.change_feed_set_retention($1, '1 hour')`, schema).Scan(new(any))
	if sqlState(err) != "55000" {
		t.Errorf("a missing meta row: err = %v, want 55000", err)
	}
}

// TestTheNextSweepUsesTheNewRetention: a 2-hour-old row survives a sweep at the 7-day default and goes at the next sweep after the retention is set to 1 hour.
func TestTheNextSweepUsesTheNewRetention(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_retention_sweep", false)
	enableFeed(t, db, schema)
	if got := storedRetention(t, db); !strings.HasPrefix(got, "7 days") {
		t.Fatalf("PRECONDITION: the retention is %q, want the 7 day default", got)
	}
	bound := feedXmin(t, db)
	seedFeedRow(t, db, store.tenantID, "retention-run", bound-30, "2 hours")
	sweepOnce(t, store)
	if !feedRowPresent(t, db, "retention-run") {
		t.Fatal("PRECONDITION: a 2 hour old row was swept at the 7 day retention (the known-positive is broken)")
	}
	if _, err := db.Exec(`SELECT admin.change_feed_set_retention($1, '1 hour')`, schema); err != nil {
		t.Fatal(err)
	}
	sweepOnce(t, store)
	if feedRowPresent(t, db, "retention-run") {
		t.Error("the row is still present after a sweep at a 1 hour retention: the sweep did not use the stored value")
	}
}
