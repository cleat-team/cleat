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

func TestTenantIncarnationUpgrade(t *testing.T) {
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
					if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") || strings.HasSuffix(e.Name(), "_a_tenant_has_an_incarnation.sql") {
						continue
					}
					// The lock function reads the incarnation column. SQL Server binds a procedure's columns when
					// it is created, so the old set, which has no such column, cannot create it. The second Run,
					// which applies the whole set, does.
					if strings.HasSuffix(e.Name(), "_a_lock_tenant_incarnation.sql") {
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
			for _, id := range existing {
				h, err := f.store.DropPlanHeader(t.Context(), id)
				if err != nil || h.Incarnation <= 0 || seen[h.Incarnation] {
					t.Fatalf("migrated %s drop plan = %+v, %v", id, h, err)
				}
				seen[h.Incarnation] = true
				values[id] = h.Incarnation
			}
			if !seen[1] {
				t.Fatalf("migrated incarnations did not start at 1: %v", values)
			}
			loaded, err := f.store.DeleteTombstone(t.Context(), legacy)
			if err != nil || loaded.Incarnation != nil {
				t.Fatalf("pre-S5k tombstone = %+v, %v", loaded, err)
			}
			added := f.provision(t, uuid.New())
			if seen[added] {
				t.Fatalf("runtime insert reused an existing incarnation %d", added)
			}
			if dialect == plugin.DialectPostgres {
				if err := migration.NewRunner(f.owner, migration.DialectPostgres, "../migrations").WithSchema("incarnation_replay").Run(t.Context()); err != nil {
					t.Fatal(err)
				}
				for id, want := range values {
					h, err := f.store.DropPlanHeader(t.Context(), id)
					if err != nil || h.Incarnation != want {
						t.Fatalf("schema replay reassigned %s: %d, want %d (%v)", id, h.Incarnation, want, err)
					}
				}
				if next := f.provision(t, uuid.New()); next <= added {
					t.Fatalf("schema replay reset the sequence from %d to %d", added, next)
				}
			}
		})
	}
}
