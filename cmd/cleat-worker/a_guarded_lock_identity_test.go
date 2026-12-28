package main

// cleat#3552 S5e-2. What guardedLockVerdicts decides from, with no route in the way: the identity probes and the
// startup decision table. The routes' own behaviour under each verdict is a_guarded_schedule_route_is_served_only_
// on_its_tenant_database_test.go.

import (
	"context"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// plainStore is a store with the unguarded verbs only: it does not implement engine.GuardedScheduleStore.
type plainStore struct{ engine.WorkflowStore }

// The decision table, as startup makes it. No database: the plugin pool is absent (`--max-plugin-connections 0`),
// which is co-located by construction, so the table is about the CORE verdict and the dialect.
func TestGuardedLockVerdictsDecideFromDialectShardingAndTheStoreAndNotFromTheFunction(t *testing.T) {
	guarded := &countingScheduleStore{c: new(scheduleCalls)}
	for _, tc := range []struct {
		name         string
		in           guardedVerdictInputs
		core, plugin bool
	}{
		{"unsharded PostgreSQL, a guarding store", guardedVerdictInputs{Driver: "postgres", Store: guarded}, true, true},
		{"unsharded SQL Server, a guarding store", guardedVerdictInputs{Driver: "mssql", Store: guarded}, true, true},
		{"sharded PostgreSQL: the tenant's row and its schedules are on different shards", guardedVerdictInputs{Sharded: true, Driver: "postgres", Store: guarded}, false, true},
		{"a store that cannot guard", guardedVerdictInputs{Driver: "postgres", Store: plainStore{}}, false, true},
		{"MySQL has no tenant row to lock", guardedVerdictInputs{Driver: "mysql", Store: guarded}, false, false},
		// `sqlserver` is the Go driver's name, never a --driver value: the flag says `mssql`. A verdict that
		// compared it would be false on every SQL Server worker.
		{"the driver is the flag's value, not the Go driver's name", guardedVerdictInputs{Driver: "sqlserver", Store: guarded}, false, false},
		{"an empty driver", guardedVerdictInputs{Store: guarded}, false, false},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			core, plugin := guardedLockVerdicts(context.Background(), tc.in)
			if core != tc.core || plugin != tc.plugin {
				t.Errorf("verdicts core=%t plugin=%t, want core=%t plugin=%t", core, plugin, tc.core, tc.plugin)
			}
		})
	}
}

// The probes: two pools on ONE database are the same identity, two databases are not. A handle comparison says
// the opposite of the first, and that is the default configuration.
func TestTheGuardedLockIdentityTellsTwoPoolsOnOneDatabaseFromTwoDatabases(t *testing.T) {
	for _, d := range guardedScheduleDialects {
		d := d
		t.Run(string(d), func(t *testing.T) {
			requireGuardedScheduleDialect(t, d)
			a, b := newGuardedScratch(t, d), newGuardedScratch(t, d)
			probe := probeGuardedLockIdentity
			if d == "mssql" {
				probe = probeMSSQLGuardedLockIdentity
			}
			ctx := context.Background()
			first, err := probe(ctx, a.app, "first pool")
			if err != nil {
				t.Fatalf("the runtime login could not read its database's identity: %v", err)
			}
			if first.server == "" || first.database == "" {
				t.Fatalf("an empty identity %+v", first)
			}
			second, err := probe(ctx, a.openPool(t), "second pool, same database")
			if err != nil {
				t.Fatal(err)
			}
			if first != second {
				t.Errorf("two pools on one database have identities %+v and %+v, want equal", first, second)
			}
			other, err := probe(ctx, b.app, "another database")
			if err != nil {
				t.Fatal(err)
			}
			if first == other {
				t.Errorf("two databases have the same identity %+v", first)
			}
			if first.server != other.server {
				t.Errorf("both scratch databases are on one server, but their server identities differ: %q and %q", first.server, other.server)
			}
		})
	}
}
