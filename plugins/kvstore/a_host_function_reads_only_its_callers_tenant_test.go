package kvstore

// The cross-tenant known-positive for the workflow-callable reads (design row
// 10): a row belonging to ANOTHER tenant is never read by get or list, on
// every dialect.
//
// This is a statement-level guard on MySQL -- where `WHERE tenant_id` is the
// only layer -- and a second layer on PostgreSQL and SQL Server, whose
// row-level policy the ordinary test role bypasses (the role is a superuser;
// see kv_store_has_a_policy_behind_its_predicate_test.go's own comment). So the
// rows are real and the assertion is on what the FUNCTION returns, and it is
// the WHERE clause the swapped-bind mutant exercises.
//
// Design section 6's separate per-dialect "no usable tenant" test is NOT in
// this slice: the refusal and its ordering are proven without a database by
// TestKvstoreRequireTenant and TestKvstoreRefusesTheTenantBeforeAnyStatement.
// What is UNMEASURED here is that refusal observed through the real engine
// bridge on each dialect.

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/google/uuid"
)

// newDialectTestPlugin wires a kvstore Plugin to one real dialect, running the
// plugin's migrations first. TestDB Fatals a configured-but-unreachable DSN
// and Skips by name for an unset MySQL/MSSQL one, which is what the two skip
// ledger fragments declare.
func newDialectTestPlugin(t *testing.T, d testutil.Dialect) *Plugin {
	t.Helper()
	db := testutil.TestDB(t, d)
	t.Cleanup(func() { _ = db.Close() })

	pd := plugin.Dialect(string(d))
	if err := plugin.RunMigrations(context.Background(), db, pd, nil,
		[]*plugin.LoadedPlugin{{Plugin: &Plugin{}, Healthy: true}}); err != nil {
		t.Fatalf("RunMigrations(%s): %v", d, err)
	}
	return &Plugin{
		db:      &engine.SQLDBAdapter{DB: db, Dialect: pd},
		dialect: pd,
		logger:  slog.Default(),
		config:  Config{MaxValueSize: 1 << 20},
	}
}

// callCtx is the context a host call carries: the tenant's session scope AND
// the CallContext. A direct call does not pass through engine.pluginCallContext,
// which is what bridges the two on the real path.
func callCtx(tid uuid.UUID) context.Context {
	return plugin.WithCallContext(plugin.ForTenant(context.Background(), tid),
		&plugin.CallContext{TenantID: tid.String()})
}

// seedDialectKV writes one row THROUGH THE ADAPTER, not the raw *sql.DB:
// plugin.ForTenant only puts the tenant in the context, and it is
// engine.beginTenantTx, reached through the adapter, that sets the session
// context PostgreSQL and SQL Server need.
func seedDialectKV(t *testing.T, p *Plugin, tid uuid.UUID, key, value string) {
	t.Helper()
	stmt := `INSERT INTO kv_store (tenant_id, ` + plugin.QuoteIdent("key", p.dialect) + `, value) VALUES ($1, $2, $3)`
	if _, err := p.db.Exec(plugin.ForTenant(context.Background(), tid), stmt, tid, key, plugin.JSONColumn{Raw: []byte(value)}); err != nil {
		t.Fatalf("seed %q for %s: %v", key, tid, err)
	}
}

// cleanupDialectKV deletes only this test's own rows, under each tenant's own
// context. Never testutil.CleanupPostgresTestData: its DELETE is unqualified
// and would reach other packages' fixtures.
func cleanupDialectKV(p *Plugin, tid uuid.UUID, keys []string) {
	stmt := `DELETE FROM kv_store WHERE tenant_id = $1 AND ` + plugin.QuoteIdent("key", p.dialect) + ` = $2`
	for _, k := range keys {
		_, _ = p.db.Exec(plugin.ForTenant(context.Background(), tid), stmt, tid, k)
	}
}

func TestAHostFunctionReadsOnlyItsCallersTenant(t *testing.T) {
	for _, d := range []testutil.Dialect{testutil.DialectPostgres, testutil.DialectMySQL, testutil.DialectMSSQL} {
		t.Run(string(d), func(t *testing.T) {
			p := newDialectTestPlugin(t, d)

			tidA, tidB := uuid.New(), uuid.New()
			suffix := uuid.NewString()
			kShared := "shared-" + suffix
			kAOnly := "aonly-" + suffix
			kBOnly := "bonly-" + suffix
			t.Cleanup(func() {
				cleanupDialectKV(p, tidA, []string{kShared, kAOnly})
				cleanupDialectKV(p, tidB, []string{kShared, kBOnly})
			})

			// The values differ in encoded length, which is what lets a `list`
			// entry -- which carries no value -- still identify whose row it is.
			seedDialectKV(t, p, tidA, kShared, `{"who":"A"}`)
			seedDialectKV(t, p, tidA, kAOnly, `{"who":"A-own"}`)
			seedDialectKV(t, p, tidB, kShared, `{"who":"BBBBBBBB"}`)
			seedDialectKV(t, p, tidB, kBOnly, `{"who":"B-own"}`)

			jsonEq := func(t *testing.T, raw json.RawMessage, want string) {
				t.Helper()
				var w, h any
				if err := json.Unmarshal([]byte(want), &w); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &h); err != nil {
					t.Fatalf("value is not JSON: %v (%s)", err, raw)
				}
				if !reflect.DeepEqual(w, h) {
					t.Fatalf("value = %s, want JSON-equal to %s", raw, want)
				}
			}

			gotA, err := p.get(callCtx(tidA), GetInput{Key: kShared})
			if err != nil {
				t.Fatalf("get as A: %v", err)
			}
			if !gotA.Found || gotA.Version != 1 {
				t.Fatalf("get as A: found=%v version=%d, want true/1", gotA.Found, gotA.Version)
			}
			jsonEq(t, gotA.Value, `{"who":"A"}`)

			gotB, err := p.get(callCtx(tidB), GetInput{Key: kShared})
			if err != nil {
				t.Fatalf("get as B: %v", err)
			}
			if !gotB.Found {
				t.Fatal("get as B: the shared key must be visible to its own tenant")
			}
			jsonEq(t, gotB.Value, `{"who":"BBBBBBBB"}`)

			if gotA.Size == gotB.Size {
				t.Fatalf("both tenants report size %d; the fixture cannot tell them apart", gotA.Size)
			}

			// The row the guard must exclude.
			if out, err := p.get(callCtx(tidA), GetInput{Key: kBOnly}); err != nil {
				t.Fatalf("get(kBOnly) as A: %v", err)
			} else if out.Found {
				t.Fatalf("get as A read tenant B's row %q", kBOnly)
			}

			// The swapped-bind direction: A's listing of the shared prefix must
			// return A's OWN row, identified by its own get size.
			listA, err := p.list(callCtx(tidA), ListInput{Prefix: kShared})
			if err != nil {
				t.Fatalf("list as A: %v", err)
			}
			if len(listA.Entries) != 1 || listA.Entries[0].Key != kShared {
				t.Fatalf("list as A = %+v, want exactly %q", listA.Entries, kShared)
			}
			if listA.Entries[0].Size != gotA.Size {
				t.Fatalf("list entry size = %d, A's get size = %d; a swapped bind returns B's row", listA.Entries[0].Size, gotA.Size)
			}

			// The absent-row direction: the other tenant's key is never listed.
			if out, err := p.list(callCtx(tidA), ListInput{Prefix: kBOnly}); err != nil {
				t.Fatalf("list(kBOnly) as A: %v", err)
			} else if len(out.Entries) != 0 || out.Entries == nil {
				t.Fatalf("list(kBOnly) as A = %+v, want an empty non-nil page", out.Entries)
			}
			if out, err := p.list(callCtx(tidB), ListInput{Prefix: kAOnly}); err != nil {
				t.Fatalf("list(kAOnly) as B: %v", err)
			} else if len(out.Entries) != 0 || out.Entries == nil {
				t.Fatalf("list(kAOnly) as B = %+v, want an empty non-nil page", out.Entries)
			}

			// S2 writes nothing: a read leaves the version where it was.
			if after, err := p.get(callCtx(tidA), GetInput{Key: kShared}); err != nil {
				t.Fatalf("get after reads: %v", err)
			} else if after.Version != gotA.Version {
				t.Fatalf("version moved from %d to %d across reads", gotA.Version, after.Version)
			}
		})
	}
}
