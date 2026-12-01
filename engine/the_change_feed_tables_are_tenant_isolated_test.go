package engine

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/lib/pq"
)

const defaultTenantRole = "cleat_tenant_00000000_0000_0000_0000_000000000000"

// TestEachChangeFeedTableShowsATenantOnlyItsOwnRows (cleat#4553): row-level security on each of the feed's three tenant tables, with a known-positive beside every refusal
// (the same read as the owning tenant sees the row, so a refusal is not a broken fixture), run as non-superuser roles on a scratch database.
func TestEachChangeFeedTableShowsATenantOnlyItsOwnRows(t *testing.T) {
	db := bootstrapScratchDB(t, "cleat_change_feed_isolation_test")
	const (
		tenantA = "aaaaaaaa-0000-4000-8000-000000004553"
		tenantB = "bbbbbbbb-0000-4000-8000-000000004553"
	)

	for _, tbl := range changeFeedTables {
		tbl := tbl
		t.Run(tbl, func(t *testing.T) {
			// Plant one row per tenant as cleat_app. This also measures the xid8 default, the identity column and the write check for a non-superuser.
			for _, tenant := range []string{tenantA, tenantB} {
				asRole(t, db, "cleat_app", tenant, true, func(tx *sql.Tx) {
					if _, err := tx.Exec(changeFeedInsert[tbl], tenant); err != nil {
						t.Fatalf("cleat_app cannot insert its own tenant's row: %v", err)
					}
				})
			}
			read := func(as, tenant string) int {
				n := -1
				asRole(t, db, "cleat_app", as, false, func(tx *sql.Tx) {
					if err := tx.QueryRow(`SELECT count(*) FROM `+tbl+` WHERE tenant_id = $1`, tenant).Scan(&n); err != nil {
						t.Fatalf("read as %s: %v", as, err)
					}
				})
				return n
			}
			// Known-positive: tenant A sees its own row.
			if n := read(tenantA, tenantA); n != 1 {
				t.Errorf("tenant A reads %d of its own rows, want 1 (the fixture or the policy is broken)", n)
			}
			// Refusal: tenant B reads none of A's.
			if n := read(tenantB, tenantA); n != 0 {
				t.Errorf("tenant B reads %d of tenant A's rows, want 0", n)
			}
			// Write refusal: B cannot plant a row for A.
			asRole(t, db, "cleat_app", tenantB, false, func(tx *sql.Tx) {
				_, err := tx.Exec(changeFeedInsert[tbl], tenantA)
				if err == nil || !strings.Contains(err.Error(), "row-level security") {
					t.Errorf("tenant B inserting tenant A's row: err = %v, want a row-level security refusal", err)
				}
			})
			// No tenant set: the rows exist, so the predicate is evaluated and refuses. First prove the setting is unset for this role, or the refusal could be vacuous.
			asRole(t, db, "cleat_app", "", false, func(tx *sql.Tx) {
				var set string
				if err := tx.QueryRow(`SELECT coalesce(current_setting('cleat.tenant_id', true), '')`).Scan(&set); err != nil || set != "" {
					t.Fatalf("PRECONDITION FAILED: cleat.tenant_id is already %q for cleat_app (err %v)", set, err)
				}
				var n int
				err := tx.QueryRow(`SELECT count(*) FROM ` + tbl).Scan(&n)
				if err == nil || !strings.Contains(err.Error(), "cleat.tenant_id is not set") {
					t.Errorf("a read with no tenant set: err = %v, want \"cleat.tenant_id is not set\"", err)
				}
			})
			// The default tenant role, with its own tenant set.
			asRole(t, db, defaultTenantRole, "00000000-0000-0000-0000-000000000000", false, func(tx *sql.Tx) {
				if _, err := tx.Exec(changeFeedInsert[tbl], "00000000-0000-0000-0000-000000000000"); err != nil {
					t.Fatalf("the default tenant role cannot insert: %v", err)
				}
				var n int
				if err := tx.QueryRow(`SELECT count(*) FROM ` + tbl).Scan(&n); err != nil || n != 1 {
					t.Errorf("the default tenant role reads %d rows (err %v), want exactly its own 1", n, err)
				}
			})
		})
	}

	t.Run("a tenant role created after the migration can use the feed tables", func(t *testing.T) {
		tenant := "cccccccc-0000-4000-8000-000000004553"
		if _, err := db.Exec(`INSERT INTO admin.tenants (tenant_id, name, display_name) VALUES ($1, $2, $2) ON CONFLICT (tenant_id) DO NOTHING`, tenant, "feed-iso"); err != nil {
			t.Fatalf("seed admin.tenants: %v", err)
		}
		pw := make([]byte, 24)
		_, _ = rand.Read(pw)
		var role sql.NullString
		if err := db.QueryRow(`SELECT admin.create_tenant_role($1, $2)`, tenant, hex.EncodeToString(pw)).Scan(&role); err != nil {
			t.Fatalf("admin.create_tenant_role: %v", err)
		}
		if !role.Valid {
			t.Fatal("admin.create_tenant_role returned NULL (it could not create the role), so every assertion below would be vacuous")
		}
		t.Cleanup(func() {
			_, _ = db.Exec(`DROP OWNED BY ` + pq.QuoteIdentifier(role.String))
			_, _ = db.Exec(`DROP ROLE IF EXISTS ` + pq.QuoteIdentifier(role.String))
		})
		for _, tbl := range append(append([]string{}, changeFeedTables...), "change_feed_meta") {
			for _, priv := range []string{"SELECT", "INSERT"} {
				if tbl == "change_feed_meta" && priv == "INSERT" {
					continue
				}
				var ok bool
				if err := db.QueryRow(`SELECT has_table_privilege($1, $2, $3)`, role.String, tbl, priv).Scan(&ok); err != nil || !ok {
					t.Errorf("a tenant role created after 014 lacks %s on %s (err %v)", priv, tbl, err)
				}
			}
		}
	})

	t.Run("every role that writes a run can take the feed's shared lock, and none needs schema cleat", func(t *testing.T) {
		// A measurement handed to the next slice, not a guard: the built-in is executable by PUBLIC, so nothing in this PR can make the first half fail.
		var schema string
		if err := db.QueryRow(`SELECT current_schema()`).Scan(&schema); err != nil {
			t.Fatal(err)
		}
		for _, role := range []string{defaultTenantRole, "cleat_app", "cleat_sweep"} {
			asRole(t, db, role, "", false, func(tx *sql.Tx) {
				if _, err := tx.Exec(`SELECT pg_catalog.pg_advisory_xact_lock_shared($1, pg_catalog.hashtext($2))`, changeFeedLockNamespace, schema); err != nil {
					t.Errorf("%s cannot take the feed's shared lock: %v", role, err)
				}
			})
		}
		// The premise for having no helper in schema cleat: a tenant role cannot resolve a name there. Assert on the text, because 42501 is also a function-level refusal.
		asRole(t, db, defaultTenantRole, "00000000-0000-0000-0000-000000000000", false, func(tx *sql.Tx) {
			var x any
			err := tx.QueryRow(`SELECT cleat.assert_tenant_set()`).Scan(&x)
			if err == nil {
				t.Error("a tenant role can resolve a name in schema cleat, so the reason for creating no helper there is wrong")
				return
			}
			if sqlState(err) != "42501" || !strings.Contains(err.Error(), "permission denied for schema cleat") {
				t.Errorf("a tenant role calling cleat.assert_tenant_set(): err = %v, want 42501 permission denied for schema cleat", err)
			}
		})
	})
}
