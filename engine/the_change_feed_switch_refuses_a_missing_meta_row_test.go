package engine

import (
	"database/sql"
	"strings"
	"testing"
)

// cleat#4553, slice 1b, migration 015. admin.change_feed_enable and _disable used to read the epoch back with an UPDATE ... RETURNING that matches no row when change_feed_meta is
// empty: the call TRUNCATEd the feed, committed, and returned NULL with no epoch changed. Now it raises, and the raise rolls the TRUNCATE back.
//
// In a scratch database, never the shared one: the test deletes the meta row.
func TestTheChangeFeedSwitchRefusesAMissingMetaRow(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_change_feed_meta_row_test")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	const tenant = "aaaaaaaa-0000-4000-8000-000000004553"
	restore := func() {
		if _, err := db.Exec(`INSERT INTO change_feed_meta (id) VALUES (true) ON CONFLICT (id) DO NOTHING`); err != nil {
			t.Fatalf("restoring the meta row: %v", err)
		}
	}
	t.Cleanup(restore)

	seed := func() {
		t.Helper()
		for _, tbl := range changeFeedTables {
			asRole(t, db, "cleat_app", tenant, true, func(tx *sql.Tx) {
				if _, err := tx.Exec(changeFeedInsert[tbl], tenant); err != nil {
					t.Fatalf("seeding %s: %v", tbl, err)
				}
			})
		}
	}
	seed()
	if _, err := db.Exec(`DELETE FROM change_feed_meta`); err != nil {
		t.Fatalf("deleting the meta row: %v", err)
	}

	for _, fn := range []string{"enable", "disable"} {
		var ret sql.NullString
		err := db.QueryRow(`SELECT admin.change_feed_`+fn+`($1)::text`, schema).Scan(&ret)
		if err == nil {
			t.Errorf("admin.change_feed_%s returned %v and no error with the meta row gone: it must raise", fn, ret)
		} else {
			if got := sqlState(err); got != "55000" {
				t.Errorf("admin.change_feed_%s: SQLSTATE %q, want 55000 (%v)", fn, got, err)
			}
			if !strings.Contains(err.Error(), "holds no row") {
				t.Errorf("admin.change_feed_%s: the message does not say the meta row is missing: %v", fn, err)
			}
		}
		for _, tbl := range changeFeedTables {
			if n := countRows(t, db, tbl); n != 1 {
				t.Errorf("admin.change_feed_%s left %d row(s) in %s, want the 1 sentinel row (the call truncated the feed and committed)", fn, n, tbl)
			}
		}
	}

	restore()
	for _, fn := range []string{"enable", "disable", "enable"} {
		before := readSwitch(t, db).epoch
		var ret string
		if err := db.QueryRow(`SELECT admin.change_feed_`+fn+`($1)::text`, schema).Scan(&ret); err != nil {
			t.Fatalf("admin.change_feed_%s with the meta row restored: %v", fn, err)
		}
		if ret == before {
			t.Errorf("admin.change_feed_%s returned the epoch it was already at", fn)
		}
		for _, tbl := range changeFeedTables {
			if n := countRows(t, db, tbl); n != 0 {
				t.Errorf("admin.change_feed_%s left %d row(s) in %s, want 0 (it still empties the feed)", fn, n, tbl)
			}
		}
		seed()
	}
}
