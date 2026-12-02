package engine

import (
	"context"
	"testing"
)

// TestDroppingATenantDeletesItsChangeFeedRowsAndNoOneElses (cleat#4553). No foreign key reaches the feed's tables, so nothing cascades: admin.drop_tenant has to name them. On a scratch
// database owned by a superuser, so this tests WHICH rows are deleted, not row-level security (the migration-set test, whose owner is not a superuser, covers that).
func TestDroppingATenantDeletesItsChangeFeedRowsAndNoOneElses(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_change_feed_drop_test")
	ctx := context.Background()
	const (
		victim    = "d0d0d0d0-0000-4000-8000-000000004553"
		bystander = "b0b0b0b0-0000-4000-8000-000000004553"
	)
	var schema string
	if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	for _, tn := range []struct{ id, tag string }{{victim, "v4553"}, {bystander, "b4553"}} {
		def := "feed-drop-def-" + tn.tag
		deployDefForTenants(t, db, def, 1, tn.id)
		dropTenantFixture(t, ctx, db, tn.id, def, tn.tag, false, false)
		for _, tbl := range changeFeedTables {
			if _, err := db.ExecContext(ctx, changeFeedInsert[tbl], tn.id); err != nil {
				t.Fatalf("seeding %s for %s: %v", tbl, tn.tag, err)
			}
		}
	}
	count := func(tbl, tenant string) int {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+tbl+` WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", tbl, err)
		}
		return n
	}
	tables := append(append([]string{}, changeFeedTables...), "workflow_instances")
	for _, tenant := range []string{victim, bystander} {
		for _, tbl := range tables {
			if count(tbl, tenant) == 0 {
				t.Fatalf("PRECONDITION FAILED: %s holds no row of %s before the drop", tbl, tenant)
			}
		}
	}
	bystanderBefore := map[string]int{}
	for _, tbl := range tables {
		bystanderBefore[tbl] = count(tbl, bystander)
	}

	if _, err := db.ExecContext(ctx, `SELECT admin.drop_tenant($1, $2)`, victim, schema); err != nil {
		t.Fatalf("admin.drop_tenant: %v", err)
	}
	for _, tbl := range tables {
		if n := count(tbl, victim); n != 0 {
			t.Errorf("%d row(s) of the dropped tenant remain in %s", n, tbl)
		}
		if n := count(tbl, bystander); n != bystanderBefore[tbl] {
			t.Errorf("another tenant's rows in %s went from %d to %d", tbl, bystanderBefore[tbl], n)
		}
	}
}

// TestDroppingATenantWithTheFeedOnLeavesNoFeedRows (cleat#4553, slice 1b): with the triggers installed and the feed on, admin.drop_tenant deletes the tenant's runs, which fires the
// delete trigger INSIDE a SECURITY DEFINER body with search_path = pg_catalog (the schema-qualified bodies are what make that work), and the tombstones that writes are deleted by the
// same call because the feed tables come after workflow_instances in its list. Another tenant's rows remain: the known-positive.
func TestDroppingATenantWithTheFeedOnLeavesNoFeedRows(t *testing.T) {
	store, db, schema := newFeedStore(t, "cleat_feed_drop_on", false)
	_ = store
	ctx := context.Background()
	const (
		victim    = "d1d1d1d1-0000-4000-8000-000000004553"
		bystander = "b1b1b1b1-0000-4000-8000-000000004553"
	)
	deployDefForTenants(t, db, "feed-drop-on-def", 1, victim, bystander)
	enableFeed(t, db, schema)
	for _, tn := range []string{victim, bystander} {
		for i := 0; i < 3; i++ {
			if _, _, err := NewPostgresStore(db).WithTenant(tn).StartNewRun(ctx, uniq("drop-on-"+tn[:4]), "feed-drop-on-def", 1, []byte(`{}`), "", tn, 0); err != nil {
				t.Fatalf("start a run for %s: %v", tn, err)
			}
		}
	}
	count := func(tbl, tenant string) int {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+tbl+` WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, tn := range []string{victim, bystander} {
		for _, tbl := range []string{"workflow_changes", "workflow_change_heads"} {
			if count(tbl, tn) == 0 {
				t.Fatalf("PRECONDITION FAILED: the triggers wrote no row to %s for %s", tbl, tn)
			}
		}
	}
	bystanderChanges, bystanderHeads := count("workflow_changes", bystander), count("workflow_change_heads", bystander)
	if _, err := db.ExecContext(ctx, `SELECT admin.drop_tenant($1, $2)`, victim, schema); err != nil {
		t.Fatalf("admin.drop_tenant with the feed on: %v", err)
	}
	for _, tbl := range []string{"workflow_changes", "workflow_change_heads", "workflow_change_marks", "workflow_instances", "workflow_leases", "workflow_payloads"} {
		if n := count(tbl, victim); n != 0 {
			t.Errorf("%d row(s) of the dropped tenant remain in %s", n, tbl)
		}
	}
	if n := count("workflow_changes", bystander); n != bystanderChanges {
		t.Errorf("another tenant's rows in workflow_changes went from %d to %d", bystanderChanges, n)
	}
	if n := count("workflow_change_heads", bystander); n != bystanderHeads {
		t.Errorf("another tenant's rows in workflow_change_heads went from %d to %d", bystanderHeads, n)
	}
}
