package auth_test

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/migration"
	"github.com/cleat-team/cleat/plugin"
)

// TestTenantDrainFenceUpgrade is S5d (a): migrating a database that already holds tenants gives every one of
// them its own value of the global sequence, a tenant created afterwards a larger one, and leaves a tombstone
// written before the column NULL. It runs as subtests postgres and mssql, with the runtime role of
// newCheckedDropDB, so what is read back is read by cleat_app (or a member of cleat_app_role alone).
func TestTenantDrainFenceUpgrade(t *testing.T) {
	for _, dialect := range []plugin.Dialect{plugin.DialectPostgres, plugin.DialectMSSQL} {
		t.Run(string(dialect), func(t *testing.T) {
			existing := []uuid.UUID{uuid.New(), uuid.New()}
			legacy := uuid.New()
			f := newCheckedDropDB(t, dialect, func(t *testing.T, db *sql.DB) {
				dir := "../migrations/" + string(dialect)
				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				old := fstest.MapFS{}
				for _, e := range entries {
					if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") || strings.HasSuffix(e.Name(), "_a_tenant_has_a_drain_fence.sql") {
						continue
					}
					body, err := os.ReadFile(dir + "/" + e.Name())
					if err != nil {
						t.Fatal(err)
					}
					old[string(dialect)+"/"+e.Name()] = &fstest.MapFile{Data: body}
				}
				runner := migration.NewRunner(db, migration.Dialect(dialect), "../migrations")
				if err := runner.WithFS(old).Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				ph := []string{"$1", "$2", "$3"}
				if dialect == plugin.DialectMSSQL {
					ph = []string{"@p1", "@p2", "@p3"}
				}
				for i, id := range existing {
					checkedDropExec(t, db, "INSERT INTO admin.tenants (tenant_id, name, org_id) VALUES ("+
						strings.Join(ph, ", ")+")", id.String(), fmt.Sprintf("existing-%d", i), auth.DefaultOrgUUID)
				}
				checkedDropExec(t, db, "INSERT INTO admin.tenant_tombstones (dropped_tenant_id, name, org_id, dropped_by) VALUES ("+
					strings.Join(ph, ", ")+", 'legacy-admin')", legacy.String(), "legacy", auth.DefaultOrgUUID)
				if err := migration.NewRunner(db, migration.Dialect(dialect), "../migrations").Run(t.Context()); err != nil {
					t.Fatal(err)
				}
			})
			existing = append(existing, uuid.Nil)
			values := make(map[uuid.UUID]int64, len(existing))
			seen := map[int64]bool{}
			var highest int64
			for _, id := range existing {
				h, err := f.store.DropPlanHeader(t.Context(), id)
				if err != nil || h.DrainFence <= 0 || seen[h.DrainFence] {
					t.Fatalf("migrated %s drop plan = %+v, %v", id, h, err)
				}
				seen[h.DrainFence] = true
				values[id] = h.DrainFence
				highest = max(highest, h.DrainFence)
			}

			var fence sql.NullInt64
			query := "SELECT drain_fence FROM admin.tenant_tombstones WHERE dropped_tenant_id = " + f.placeholder()
			if err := f.owner.QueryRowContext(t.Context(), query, legacy.String()).Scan(&fence); err != nil {
				t.Fatal(err)
			}
			if fence.Valid {
				t.Fatalf("a tombstone written before the column holds drain_fence %d, want NULL", fence.Int64)
			}

			id := uuid.New()
			f.provision(t, id)
			h, err := f.store.DropPlanHeader(t.Context(), id)
			if err != nil || h.DrainFence <= highest {
				t.Fatalf("a tenant created after the migration holds %+v (%v), want a fence above %d", h, err, highest)
			}

			if dialect == plugin.DialectPostgres {
				if err := migration.NewRunner(f.owner, migration.DialectPostgres, "../migrations").WithSchema("drain_fence_replay").Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				for id, want := range values {
					h, err := f.store.DropPlanHeader(t.Context(), id)
					if err != nil || h.DrainFence != want {
						t.Fatalf("schema replay reassigned %s: %d, want %d (%v)", id, h.DrainFence, want, err)
					}
				}
				later := uuid.New()
				f.provision(t, later)
				if next, err := f.store.DropPlanHeader(t.Context(), later); err != nil || next.DrainFence <= h.DrainFence {
					t.Fatalf("schema replay reset the sequence: next fence %+v (%v), want above %d", next, err, h.DrainFence)
				}
			}
		})
	}
}
