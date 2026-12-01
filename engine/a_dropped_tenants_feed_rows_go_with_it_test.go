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
