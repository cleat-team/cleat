package engine

import (
	"context"
	"testing"
)

// cleat#4553, slice 1b. The design lists "AFTER UPDATE OF status fires only when status is in the SET list" as INFERRED from the documentation. This measures it on the PostgreSQL the
// tests run against, with a counting trigger that has no WHEN clause. The counter is a permanent table in the scratch database (a TEMP table would be visible to one pooled connection only).
func TestAStatusTriggerFiresOnlyForAnUpdateThatSetsStatus(t *testing.T) {
	store, db, _ := newFeedStore(t, "cleat_feed_status_fires", false)
	ctx := context.Background()
	var version string
	if err := db.QueryRow(`SHOW server_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	t.Logf("MEASURED on PostgreSQL %s", version)
	for _, stmt := range []string{
		`CREATE TABLE status_trigger_fired (n int NOT NULL)`,
		`INSERT INTO status_trigger_fired VALUES (0)`,
		`CREATE FUNCTION count_status_trigger() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN UPDATE status_trigger_fired SET n = n + 1; RETURN NULL; END $$`,
		`CREATE TRIGGER count_status AFTER UPDATE OF status ON workflow_leases FOR EACH ROW EXECUTE FUNCTION count_status_trigger()`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	id := newIntentWorkflow(t, ctx, store, "status-fires")
	fired := func() int {
		var n int
		if err := db.QueryRow(`SELECT n FROM status_trigger_fired`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := fired()
	if _, err := db.Exec(`UPDATE workflow_leases SET heartbeat_at = now() WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if got := fired() - before; got != 0 {
		t.Errorf("an UPDATE that does not name status fired the AFTER UPDATE OF status trigger %d time(s), want 0", got)
	}
	// The known-positive: the same trigger does fire when status is named, even to the value it already holds.
	if _, err := db.Exec(`UPDATE workflow_leases SET status = status WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if got := fired() - before; got != 1 {
		t.Errorf("an UPDATE that names status fired the trigger %d time(s), want 1: the counting trigger does not work, so the 0 above proves nothing", got)
	}
}
