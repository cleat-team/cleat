package engine

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// cleat#4553, slice 1b. The rows the TRIGGERS write are tenant-isolated: a trigger runs as the role that wrote the run (SECURITY INVOKER), so its INSERTs into the feed's tables are checked
// by the same row-level security as any tenant write. The scratch database is owned by a superuser, which bypasses row-level security, so the interesting writes here are made after
// SET LOCAL ROLE to a real tenant role (admin.create_tenant_role): that is the non-superuser path.

// newTenantWithRole registers a tenant, creates its role, deploys the intent definition for it and starts one run. It returns the tenant id, the role and the run id.
func newTenantWithRole(t *testing.T, ctx context.Context, db *sql.DB, label string) (tenant, role, runID string) {
	t.Helper()
	id := uuid.New()
	tenant = id.String()
	const pw = "0123456789abcdef0123456789abcdef" // >= 32 characters
	if _, err := db.ExecContext(ctx, `INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES ($1, $2, $2) ON CONFLICT (tenant_id) DO NOTHING`, tenant, "t-"+tenant[:8]); err != nil {
		t.Fatalf("seed tenant %s: %v", label, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT admin.create_tenant_role($1, $2)`, tenant, pw).Scan(&role); err != nil {
		t.Fatalf("create_tenant_role(%s): %v", label, err)
	}
	t.Cleanup(func() {
		free := context.WithoutCancel(ctx)
		_, _ = db.ExecContext(free, fmt.Sprintf("DROP OWNED BY %q CASCADE", role))
		_, _ = db.ExecContext(free, fmt.Sprintf("DROP ROLE IF EXISTS %q", role))
	})
	deployDefForTenants(t, db, "feed-iso-def", 1, tenant)
	runID = "iso-" + label + "-" + tenant[:8]
	if _, _, err := NewPostgresStore(db).WithTenant(tenant).StartNewRun(ctx, runID, "feed-iso-def", 1, []byte(`{}`), "", tenant, 0); err != nil {
		t.Fatalf("start a run for %s: %v", label, err)
	}
	return tenant, role, runID
}

func TestATriggerWrittenFeedRowIsSeenOnlyByItsTenant(t *testing.T) {
	_, db, schema := newFeedStore(t, "cleat_feed_trigger_isolation", false)
	ctx := context.Background()
	enableFeed(t, db, schema)
	tenantA, roleA, runA := newTenantWithRole(t, ctx, db, "a")
	tenantB, roleB, runB := newTenantWithRole(t, ctx, db, "b")

	// Writes by each tenant's own non-superuser role: the state trigger fires as that role and writes the feed row under row-level security.
	for _, w := range []struct{ tenant, role, run string }{{tenantA, roleA, runA}, {tenantB, roleB, runB}} {
		asRole(t, db, w.role, w.tenant, true, func(tx *sql.Tx) {
			if _, err := tx.Exec(`UPDATE workflow_payloads SET query_state = '{"by":"role"}'::jsonb WHERE id = $1`, w.run); err != nil {
				t.Fatalf("a state write by %s failed (the trigger runs as that role): %v", w.role, err)
			}
		})
	}
	read := func(as, role, table, run string) int {
		n := -1
		asRole(t, db, role, as, false, func(tx *sql.Tx) {
			col := "run_id"
			if err := tx.QueryRow(`SELECT count(*) FROM `+table+` WHERE `+col+` = $1`, run).Scan(&n); err != nil {
				t.Fatalf("read %s as %s: %v", table, role, err)
			}
		})
		return n
	}
	for _, table := range []string{"workflow_changes", "workflow_change_heads"} {
		// Known-positive: each tenant sees its own rows, so a 0 below is not a broken fixture.
		if n := read(tenantA, roleA, table, runA); n < 1 {
			t.Errorf("tenant A reads %d of its own rows in %s, want at least 1 (the fixture, or the trigger's write, is broken)", n, table)
		}
		if n := read(tenantB, roleB, table, runB); n < 1 {
			t.Errorf("tenant B reads %d of its own rows in %s, want at least 1", n, table)
		}
		if n := read(tenantB, roleB, table, runA); n != 0 {
			t.Errorf("tenant B reads %d of tenant A's rows in %s, want 0", n, table)
		}
		if n := read(tenantA, roleA, table, runB); n != 0 {
			t.Errorf("tenant A reads %d of tenant B's rows in %s, want 0", n, table)
		}
	}
	// A row of A written while acting as B is refused.
	asRole(t, db, roleB, tenantB, false, func(tx *sql.Tx) {
		_, err := tx.Exec(`INSERT INTO workflow_changes (tenant_id, def_name, run_id, change_seq, kind) VALUES ($1, 'd', 'forged', 1, 'created')`, tenantA)
		if err == nil || !strings.Contains(err.Error(), "row-level security") {
			t.Errorf("tenant B writing a feed row for tenant A: err = %v, want a row-level security refusal", err)
		}
	})
}

// TestATenantRoleNeedsTheFeedGrantsToWriteARunOnceTheTriggersExist is the label for migration 014's comment in admin.grant_core_tables_to_tenant_role ("a trigger the next slice adds runs
// as the role that wrote the run, so every such role needs these"): with the switch off a writing role needs only SELECT on change_feed_meta, and with it on it needs INSERT on the
// feed's tables too.
func TestATenantRoleNeedsTheFeedGrantsToWriteARunOnceTheTriggersExist(t *testing.T) {
	_, db, schema := newFeedStore(t, "cleat_feed_grants", false)
	ctx := context.Background()
	tenant, role, run := newTenantWithRole(t, ctx, db, "g")
	write := func(want string) {
		t.Helper()
		var err error
		func() {
			tx, berr := db.BeginTx(ctx, nil)
			if berr != nil {
				t.Fatal(berr)
			}
			defer tx.Rollback()
			if _, berr := tx.Exec(`SET LOCAL ROLE ` + `"` + role + `"`); berr != nil {
				t.Fatal(berr)
			}
			if _, berr := tx.Exec(`SELECT set_config('cleat.tenant_id', $1, true)`, tenant); berr != nil {
				t.Fatal(berr)
			}
			if _, err = tx.Exec(`UPDATE workflow_payloads SET query_state = jsonb_build_object('n', $2::text) WHERE id = $1`, run, uniq("n")); err == nil {
				err = tx.Commit()
			}
		}()
		got := sqlState(err)
		if want == "" && err != nil || want != "" && got != want {
			t.Errorf("a state write by the tenant role: SQLSTATE %q (err %v), want %q", got, err, want)
		}
	}
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	quoted := `"` + role + `"`

	write("") // the feed is off and the role holds every grant 014 gives it
	enableFeed(t, db, schema)
	write("") // on, every grant present

	exec(`REVOKE SELECT ON change_feed_meta FROM ` + quoted)
	write("42501") // the trigger reads change_feed_meta first, on or off: a role without SELECT cannot write a run at all
	exec(`GRANT SELECT ON change_feed_meta TO ` + quoted)

	exec(`REVOKE INSERT ON workflow_changes FROM ` + quoted)
	write("42501") // on: the trigger cannot write the row
	if _, err := db.Exec(`SELECT admin.change_feed_disable($1)`, schema); err != nil {
		t.Fatal(err)
	}
	write("") // off: the missing INSERT is never reached
	exec(`GRANT INSERT ON workflow_changes TO ` + quoted)
}
