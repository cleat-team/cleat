package main

import (
	"context"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine/testutil"
)

// cleat#4515 S4. A grant table nobody can write is a table, not a policy --
// tenant_settings sat in exactly that state for months (cleat#1187), which is
// why the management surface ships with the enforcement.
func TestServiceGrantWorksOnEveryDialect(t *testing.T) {
	for _, tc := range []struct {
		name string
		td   testutil.Dialect
		d    dialect
	}{
		{"postgres", testutil.DialectPostgres, dialectPostgres},
		{"mysql", testutil.DialectMySQL, dialectMySQL},
		{"mssql", testutil.DialectMSSQL, dialectMSSQL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.TestDB(t, tc.td)
			ctx := context.Background()

			// The DEFAULT tenant, not a fresh UUID: the table has a foreign key
			// to tenants, which is deliberate -- it is what makes drop-tenant
			// remove a tenant's grants with it.
			tenant := "00000000-0000-0000-0000-000000000000"
			t.Cleanup(func() {
				for _, s := range []string{"billing", "crm"} {
					_, _ = serviceGrantRemove(context.Background(), db, tc.d, tenant, s)
				}
			})

			// A tenant with no rows must read as an EMPTY set, not an error.
			got, err := serviceGrantList(ctx, db, tc.d, tenant)
			if err != nil {
				t.Fatalf("list on an empty grant set: %v", err)
			}
			if len(got) != 0 {
				t.Fatalf("a fresh tenant already has %v", got)
			}

			if err := serviceGrantAdd(ctx, db, tc.d, tenant, "billing"); err != nil {
				t.Fatalf("add: %v", err)
			}
			// Twice: add is remove-then-insert, so a repeat must not collide on
			// the primary key.
			if err := serviceGrantAdd(ctx, db, tc.d, tenant, "billing"); err != nil {
				t.Fatalf("adding the same service twice: %v", err)
			}
			if err := serviceGrantAdd(ctx, db, tc.d, tenant, "crm"); err != nil {
				t.Fatalf("add crm: %v", err)
			}

			got, err = serviceGrantList(ctx, db, tc.d, tenant)
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			if len(got) != 2 || got[0] != "billing" || got[1] != "crm" {
				t.Fatalf("list returned %v, want the two entries sorted", got)
			}

			n, err := serviceGrantRemove(ctx, db, tc.d, tenant, "billing")
			if err != nil {
				t.Fatalf("remove: %v", err)
			}
			if n != 1 {
				t.Errorf("remove reported %d rows, want 1", n)
			}
			n, err = serviceGrantRemove(ctx, db, tc.d, tenant, "not-granted")
			if err != nil {
				t.Fatalf("remove of an absent service errored: %v", err)
			}
			if n != 0 {
				t.Errorf("removing an absent service reported %d rows, want 0", n)
			}
		})
	}
}

// TestAServiceGrantNameTheWorkerCouldNeverMatchIsRefused covers the names the
// command must not store.
//
// DB-LESS, deliberately, like TestAnUnmatchableEntryIsRefusedRatherThanStored
// beside it: runServiceGrant validates every name BEFORE it calls the store, so
// a refused name reaches no statement at all and needs no database -- and this
// test therefore skips nowhere and needs no skip-ledger line.
func TestAServiceGrantNameTheWorkerCouldNeverMatchIsRefused(t *testing.T) {
	for _, tc := range []struct{ in, why string }{
		{"", "empty"},
		{"a/b", "a path separator"},
		{"a b", "a space"},
		{`a"b`, "a quote"},
		{"a.b", "a dot -- service.operation is not a service name"},
		{"*", "a wildcard"},
		{"x'; DROP TABLE admin.tenants;--", "SQL punctuation"},
	} {
		if err := validateServiceGrantName(tc.in); err == nil {
			t.Errorf("%q was accepted (%s)", tc.in, tc.why)
		}
	}
	for _, ok := range []string{"billing", "bill-ing_2", "Billing", "a"} {
		if err := validateServiceGrantName(ok); err != nil {
			t.Errorf("%q was refused: %v", ok, err)
		}
	}

	// The second reading: even if the charset ever admitted a hostile name, the
	// statement text carries no value and the name is a bound argument. This is
	// the property the charset is not needed for, asserted so a future change
	// that interpolates a name fails here rather than in production.
	const hostile = `x'; DROP TABLE admin.tenants;--`
	for _, d := range []dialect{dialectPostgres, dialectMySQL, dialectMSSQL} {
		stmt, args, err := serviceGrantStmt(serviceGrantInsertSQL, d, "00000000-0000-0000-0000-000000000000", hostile)
		if err != nil {
			t.Fatalf("%s: rebinding the insert: %v", d.query, err)
		}
		if strings.Contains(stmt, "DROP") || strings.Contains(stmt, hostile) {
			t.Fatalf("%s: the statement interpolates the service name: %s", d.query, stmt)
		}
		if len(args) != 2 || args[1] != hostile {
			t.Fatalf("%s: args = %v; want the service name as the second bound argument", d.query, args)
		}
	}
}
