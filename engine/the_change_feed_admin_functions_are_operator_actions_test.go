package engine

import (
	"database/sql"
	"testing"
)

// cleat#4553, slice 3b. Who may call admin.change_feed_set_retention and admin.change_feed_reset_epoch: EXECUTE only, as for the switch
// (TestTheChangeFeedSwitchIsAnOperatorAction).
func TestTheChangeFeedRetentionSetterAndResetEpochAreOperatorActions(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_change_feed_privilege_3b_test")
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	fns := []struct{ name, call, sig string }{
		{"set_retention", `SELECT admin.change_feed_set_retention($1, '2 days')`, "admin.change_feed_set_retention(text,interval)"},
		{"reset_epoch", `SELECT admin.change_feed_reset_epoch($1)`, "admin.change_feed_reset_epoch(text)"},
	}
	for _, fn := range fns {
		if err := db.QueryRow(fn.call, schema).Scan(new(any)); err != nil {
			t.Errorf("a superuser cannot call %s: %v", fn.name, err)
		}
		asRole(t, db, "cleat_app", "", false, func(tx *sql.Tx) {
			if err := tx.QueryRow(fn.call, schema).Scan(new(any)); err != nil {
				t.Errorf("cleat_app cannot call %s: %v", fn.name, err)
			}
		})
		asRole(t, db, defaultTenantRole, "00000000-0000-0000-0000-000000000000", false, func(tx *sql.Tx) {
			if err := tx.QueryRow(fn.call, schema).Scan(new(any)); sqlState(err) != "42501" {
				t.Errorf("a tenant role calling %s: err = %v, want 42501", fn.name, err)
			}
		})
		var public bool
		if err := db.QueryRow(`SELECT has_function_privilege('public', $1, 'EXECUTE')`, fn.sig).Scan(&public); err != nil || public {
			t.Errorf("PUBLIC can execute %s (err %v)", fn.sig, err)
		}
	}
	asRole(t, db, "cleat_app", "", false, func(tx *sql.Tx) {
		_, err := tx.Exec(`UPDATE change_feed_meta SET retention = '1 hour'`)
		if sqlState(err) != "42501" {
			t.Errorf("cleat_app updating the retention directly: err = %v, want 42501", err)
		}
	})
}
