package main

// cleat#3552 S5e-2, (o9): a guarded schedule write is served only where it can take the tenant's admin.tenants
// row lock in the database it writes to. The question is DATABASE IDENTITY, decided once at startup by
// guardedLockVerdicts (the function main.go calls and assigns, nothing more), never handle equality and never
// "the function exists here".
//
// Every refusal is paired with a control that writes, built on the same fixtures, so the refusal is the verdict's
// and not a request that could never have landed. And the cases that need "a database that has the function and a
// matching tenant row but is not the engine's" give it exactly that, because the wrong implementation, "decide it
// from the function's presence", would then SERVE the route and write to it: those are the cases that go red.

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/scheduler"
)

// matchTenantRow gives g a tenant row for id whose incarnation equals inc, as the owner: the row a function-
// presence verdict would find and happily lock.
func (g *guardedScratch) matchTenantRow(t *testing.T, id uuid.UUID, inc int64) {
	t.Helper()
	g.seedTenantRow(t, id)
	g.ownerExec(t, id, `UPDATE admin.tenants SET incarnation = `+g.ph(1)+` WHERE tenant_id = `+g.ph(2), inc, id.String())
	if got := g.incarnation(t, id); got != inc {
		t.Fatalf("UNMEASURED: the matching tenant row reads back incarnation %d, want %d", got, inc)
	}
}

// (o9)(i): the plugin pool is ANOTHER DATABASE, one that holds the function and a tenant row whose incarnation
// matches the key's. A route that served it would take that other database's lock and write there. It answers
// 501, with `guarded`, opens no transaction, and neither database changes.
func TestAGuardedScheduleRouteIsRefusedWhenThePluginPoolIsAnotherDatabase(t *testing.T) {
	for _, d := range guardedScheduleDialects {
		d := d
		t.Run(string(d), func(t *testing.T) {
			requireGuardedScheduleDialect(t, d)
			engineDB, other := newGuardedScratch(t, d), newGuardedScratch(t, d)
			tenant, pid := uuid.New(), uuid.New()
			w := newGuardedWorker(t, engineDB, other.app)
			_, inc := w.provision(tenant)
			other.matchTenantRow(t, tenant, inc)
			other.seedPluginSchedule(t, tenant, pid, false)
			path := "/schedules/" + pid.String() + "/set-enabled-guarded"

			// CONTROL: the very same request with the verdict forced true lands in the OTHER database, which is
			// what a verdict from "the function is there" would have done.
			forced := newGuardedWorkerWithVerdicts(t, engineDB, other.app, true, true)
			rec := directRequest(forced.mux, tenant, inc, true, path, guardedBody(true, inc))
			readGuardedReply(rec).want(t, http.StatusOK, "")
			if enabled, _ := other.pluginSchedule(t, tenant, pid); !enabled {
				t.Fatal("CONTROL: with the verdict forced true the write did not land in the other database, so the refusal below proves nothing")
			}
			off := map[bool]string{true: "false", false: "0"}[d == testutil.DialectPostgres]
			other.ownerExec(t, tenant, `UPDATE schedules SET enabled = `+off+` WHERE id = `+other.ph(1), pid.String())
			if enabled, _ := other.pluginSchedule(t, tenant, pid); enabled {
				t.Fatal("UNMEASURED: could not reset the other database's schedule")
			}

			if w.plugin {
				t.Fatal("the verdict says the plugin route is co-located with a plugin pool on another database")
			}
			begins := w.pdb.begins.Load()
			rec = directRequest(w.mux, tenant, inc, true, path, guardedBody(true, inc))
			readGuardedReply(rec).want(t, http.StatusNotImplemented, "incarnation_lock_unavailable")
			if got := w.pdb.begins.Load() - begins; got != 0 {
				t.Errorf("%d plugin transaction(s) opened before the refusal, want 0", got)
			}
			if enabled, _ := other.pluginSchedule(t, tenant, pid); enabled {
				t.Error("the refused write changed the other database's schedule")
			}
		})
	}
}

// (o9)(ii): the core route behind a ShardedStore. A tenant's row lives on one shard and its schedules on another,
// so the lock would not cover the write. Each shard here holds the function, a matching tenant row and a
// schedule, so a verdict from "the function is there" or "the store can guard" would write. It answers 501 and
// not one shard is called.
func TestAGuardedScheduleCoreRouteBehindShardsIsRefusedAndWritesNothing(t *testing.T) {
	d := testutil.DialectPostgres
	t.Run(string(d), func(t *testing.T) {
		requireGuardedScheduleDialect(t, d)
		shardA, shardB := newGuardedScratch(t, d), newGuardedScratch(t, d)
		tenant, name := uuid.New(), "s5e2-shard-"+uuid.NewString()[:8]
		wA := newGuardedWorker(t, shardA, nil)
		_, inc := wA.provision(tenant)
		shardB.matchTenantRow(t, tenant, inc)
		for _, g := range []*guardedScratch{shardA, shardB} {
			g.seedCoreSchedule(t, tenant, name, true)
		}
		callsA, callsB := new(scheduleCalls), new(scheduleCalls)
		stores := []engine.WorkflowStore{
			&countingScheduleStore{WorkflowStore: engine.NewPostgresStore(shardA.app).WithTenant(tenant.String()), c: callsA},
			&countingScheduleStore{WorkflowStore: engine.NewPostgresStore(shardB.app).WithTenant(tenant.String()), c: callsB},
		}
		sharded, err := engine.NewShardedStore([]engine.ShardConfig{{Name: "A"}, {Name: "B"}}, stores, []func() error{func() error { return nil }, func() error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		path := "/api/schedules/" + name + "/set-enabled-guarded"
		serve := func(store engine.WorkflowStore, sharded bool) (*apiServer, http.Handler) {
			core, _ := guardedLockVerdicts(context.Background(), guardedVerdictInputs{Sharded: sharded, Driver: "postgres", Store: store, DB: shardA.app})
			api := &apiServer{factory: &fakeStoreFactory{fallback: store}, guardedLockColocated: core}
			return api, registerRoutes(http.NewServeMux(), api)
		}
		assertUnchanged := func(t *testing.T) {
			t.Helper()
			for name2, g := range map[string]*guardedScratch{"A": shardA, "B": shardB} {
				if disabled, _ := g.coreSchedule(t, tenant, name); !disabled {
					t.Errorf("shard %s: the refused write enabled the schedule", name2)
				}
			}
			if callsA.total()+callsB.total() != 0 {
				t.Errorf("shard calls A=%d B=%d, want none", callsA.total(), callsB.total())
			}
		}

		// (a) the real sharded store, which does not implement the guarded interface.
		if _, ok := engine.WorkflowStore(sharded).(engine.GuardedScheduleStore); ok {
			t.Fatal("UNMEASURED: a ShardedStore implements engine.GuardedScheduleStore; case (b) below is then the real store")
		}
		_, h := serve(sharded, true)
		readGuardedReply(directRequest(h, tenant, inc, true, path, guardedBody(true, inc))).want(t, http.StatusNotImplemented, "incarnation_lock_unavailable")
		assertUnchanged(t)

		// (b) a double that DOES implement it, behind the same sharding: still refused.
		_, h = serve(stores[0], true)
		readGuardedReply(directRequest(h, tenant, inc, true, path, guardedBody(true, inc))).want(t, http.StatusNotImplemented, "incarnation_lock_unavailable")
		assertUnchanged(t)

		// CONTROL: the same double on an unsharded worker is served, and writes: the refusals above are the
		// sharding's.
		_, h = serve(stores[0], false)
		readGuardedReply(directRequest(h, tenant, inc, true, path, guardedBody(true, inc))).want(t, http.StatusOK, "")
		if callsA.guarded.Load() != 1 {
			t.Errorf("CONTROL: the unsharded worker made %d guarded calls, want 1", callsA.guarded.Load())
		}
		if disabled, _ := shardA.coreSchedule(t, tenant, name); disabled {
			t.Error("CONTROL: the unsharded write did not land")
		}
	})
}

// A sharded worker with no --plugin-db keeps its plugin pool on shard 0, the database that also holds
// admin.tenants, so the PLUGIN route is served there while the core route is not. The verdicts are per route.
func TestAShardedWorkersPluginRouteIsServedOnShardZeroWhileItsCoreRouteIsNot(t *testing.T) {
	d := testutil.DialectPostgres
	t.Run(string(d), func(t *testing.T) {
		requireGuardedScheduleDialect(t, d)
		g := newGuardedScratch(t, d)
		sharded, err := engine.NewShardedStore([]engine.ShardConfig{{Name: "A"}}, []engine.WorkflowStore{g.store}, []func() error{func() error { return nil }})
		if err != nil {
			t.Fatal(err)
		}
		pool := g.openPool(t) // shard 0's database, a second pool on it: the plugin pool of a sharded worker
		core, plug := guardedLockVerdicts(context.Background(), guardedVerdictInputs{Sharded: true, Driver: "postgres", Store: sharded, DB: g.app, PluginDB: pool})
		if core || !plug {
			t.Fatalf("verdicts core=%t plugin=%t, want core=false plugin=true", core, plug)
		}
		w := newGuardedWorkerWithVerdicts(t, g, pool, core, plug)
		tenant, pid, name := uuid.New(), uuid.New(), "s5e2-"+uuid.NewString()[:8]
		_, inc := w.provision(tenant)
		g.seedPluginSchedule(t, tenant, pid, false)
		g.seedCoreSchedule(t, tenant, name, true)
		readGuardedReply(directRequest(w.mux, tenant, inc, true, "/schedules/"+pid.String()+"/set-enabled-guarded", guardedBody(true, inc))).want(t, http.StatusOK, "")
		if enabled, _ := g.pluginSchedule(t, tenant, pid); !enabled {
			t.Error("the plugin write did not land on shard 0")
		}
		readGuardedReply(directRequest(w.mux, tenant, inc, true, "/api/schedules/"+name+"/set-enabled-guarded", guardedBody(true, inc))).want(t, http.StatusNotImplemented, "incarnation_lock_unavailable")
		if disabled, _ := g.coreSchedule(t, tenant, name); !disabled {
			t.Error("the refused core write changed the schedule")
		}
	})
}

// A co-located database with the function present and NO tenant row for the caller's tenant: the lock reads
// nothing, which is "moved" (409), not "unavailable" (501) and not a pass. The request context is built directly,
// for a tenant id that was never provisioned and so has no key either.
func TestAGuardedScheduleWriteForATenantWithNoRowIsMovedNotUnavailable(t *testing.T) {
	forEachGuardedScheduleDialect(t, func(t *testing.T, w *guardedWorker) {
		ghost, pid, name := uuid.New(), uuid.New(), "s5e2-"+uuid.NewString()[:8]
		for _, route := range guardedRoutes {
			route := route
			t.Run(route.name, func(t *testing.T) {
				before := w.calls.guarded.Load()
				rec := directRequest(w.mux, ghost, 7, true, route.path(name, pid), guardedBody(true, 7))
				readGuardedReply(rec).want(t, http.StatusConflict, "incarnation_moved")
				if route.name == "core" && w.calls.guarded.Load()-before != 1 {
					t.Errorf("the core route made %d guarded store call(s), want 1: the refusal should come from the locked read", w.calls.guarded.Load()-before)
				}
			})
		}
	})
}

// (o9)(iii): co-located, with the function absent from the database: 501, nothing written, no fallback to the
// unguarded write. The control writes first, through the same worker, before the routine is dropped.
func TestAGuardedScheduleRouteIsRefusedWhenTheLockFunctionIsAbsentFromItsDatabase(t *testing.T) {
	forEachGuardedScheduleDialect(t, func(t *testing.T, w *guardedWorker) {
		tenant := uuid.New()
		_, inc := w.provision(tenant)
		var coreCtl, coreRef = "s5e2-ctl-" + uuid.NewString()[:8], "s5e2-ref-" + uuid.NewString()[:8]
		pCtl, pRef := uuid.New(), uuid.New()
		w.seedCoreSchedule(t, tenant, coreCtl, true)
		w.seedCoreSchedule(t, tenant, coreRef, true)
		w.seedPluginSchedule(t, tenant, pCtl, false)
		w.seedPluginSchedule(t, tenant, pRef, false)
		serve := func(path string) guardedReply {
			return readGuardedReply(directRequest(w.mux, tenant, inc, true, path, guardedBody(true, inc)))
		}
		serve("/api/schedules/"+coreCtl+"/set-enabled-guarded").want(t, http.StatusOK, "")
		serve("/schedules/"+pCtl.String()+"/set-enabled-guarded").want(t, http.StatusOK, "")
		if d, _ := w.coreSchedule(t, tenant, coreCtl); d {
			t.Fatal("CONTROL: the core write did not land before the routine was dropped")
		}
		if e, _ := w.pluginSchedule(t, tenant, pCtl); !e {
			t.Fatal("CONTROL: the plugin write did not land before the routine was dropped")
		}
		w.dropLockRoutine(t)
		unguarded := w.calls.unguarded.Load()
		serve("/api/schedules/"+coreRef+"/set-enabled-guarded").want(t, http.StatusNotImplemented, "incarnation_lock_unavailable")
		serve("/schedules/"+pRef.String()+"/set-enabled-guarded").want(t, http.StatusNotImplemented, "incarnation_lock_unavailable")
		if d, _ := w.coreSchedule(t, tenant, coreRef); !d {
			t.Error("the refused core write changed the schedule")
		}
		if e, _ := w.pluginSchedule(t, tenant, pRef); e {
			t.Error("the refused plugin write changed the schedule")
		}
		if got := w.calls.unguarded.Load() - unguarded; got != 0 {
			t.Errorf("the unguarded write ran %d time(s) after the lock function was found absent", got)
		}
	})
}

// (o9)(iv): the DEFAULT configuration. With no --plugin-db the plugin pool is a separate *sql.DB on the engine's
// own DSN: a different handle on the SAME database. Handle equality says "not co-located"; identity says it is.
// Both routes answer 200 and the writes land. Also the configuration with no separate pool at all.
func TestAGuardedScheduleRoutesAreServedInTheDefaultConfiguration(t *testing.T) {
	for _, d := range guardedScheduleDialects {
		d := d
		t.Run(string(d), func(t *testing.T) {
			requireGuardedScheduleDialect(t, d)
			g := newGuardedScratch(t, d)
			for _, tc := range []struct {
				name     string
				separate bool
			}{{"a second pool on the engine DSN", true}, {"no separate pool", false}} {
				tc := tc
				t.Run(tc.name, func(t *testing.T) {
					var pool *sql.DB
					if tc.separate {
						pool = g.openPool(t)
					}
					w := newGuardedWorker(t, g, pool)
					if !w.core || !w.plugin {
						t.Fatalf("verdicts core=%t plugin=%t, want both true on the engine's own database", w.core, w.plugin)
					}
					tenant, pid, name := uuid.New(), uuid.New(), "s5e2-"+uuid.NewString()[:8]
					_, inc := w.provision(tenant)
					g.seedCoreSchedule(t, tenant, name, true)
					g.seedPluginSchedule(t, tenant, pid, false)
					readGuardedReply(directRequest(w.mux, tenant, inc, true, "/api/schedules/"+name+"/set-enabled-guarded", guardedBody(true, inc))).want(t, http.StatusOK, "")
					readGuardedReply(directRequest(w.mux, tenant, inc, true, "/schedules/"+pid.String()+"/set-enabled-guarded", guardedBody(true, inc))).want(t, http.StatusOK, "")
					if disabled, _ := g.coreSchedule(t, tenant, name); disabled {
						t.Error("the core write did not land")
					}
					if enabled, _ := g.pluginSchedule(t, tenant, pid); !enabled {
						t.Error("the plugin write did not land")
					}
				})
			}
		})
	}
}

// A failed identity probe fails CLOSED and is logged by code only: a closed pool cannot be probed, so the
// plugin verdict is false, and nothing the log says names the DSN's host or password.
func TestAnIdentityProbeThatFailsRefusesThePluginRouteAndLogsNoDSN(t *testing.T) {
	for _, d := range guardedScheduleDialects {
		d := d
		t.Run(string(d), func(t *testing.T) {
			requireGuardedScheduleDialect(t, d)
			g := newGuardedScratch(t, d)
			pool := g.openPool(t)
			pool.Close()
			var buf bytes.Buffer
			log := slog.New(slog.NewTextHandler(&buf, nil))
			core, plug := guardedLockVerdicts(context.Background(), guardedVerdictInputs{Driver: driverFlag(d), Store: g.store, DB: g.app, PluginDB: pool, Log: log})
			if plug {
				t.Error("a plugin pool whose identity could not be read was called co-located")
			}
			if !core {
				t.Error("the core verdict does not depend on the plugin pool, and was false")
			}
			logged := buf.String()
			if !strings.Contains(logged, "WARN") {
				t.Errorf("a failed probe was not logged at WARN: %q", logged)
			}
			for _, secret := range []string{"127.0.0.1", "cleat-2258-pw", "password"} {
				if strings.Contains(strings.ToLower(logged), strings.ToLower(secret)) {
					t.Errorf("the log carries %q: %s", secret, logged)
				}
			}
		})
	}
}

// The MySQL leg: a MySQL worker has no tenant row to lock. Both routes answer 501 with `guarded` and with NO
// `detail` (D41), not 403 although MySQL's resolver reports no incarnation, and neither reaches a store or a
// transaction. A real MySQL database stands behind the stores, the key resolver and the plugin pool.
func TestAGuardedScheduleRoutesAnswer501OnMySQLAndWriteNothing(t *testing.T) {
	requireGuardedScheduleDialect(t, testutil.DialectMySQL)
	db := testutil.TestDB(t, testutil.DialectMySQL)
	ts, err := auth.NewTenantStoreForDialect(db, auth.DialectMySQL)
	if err != nil {
		t.Fatal(err)
	}
	secret := auth.GenerateAPIKey()
	if err := ts.CreateAPIKey(context.Background(), uuid.MustParse(engine.DefaultTenantUUID), "s5e2", secret); err != nil {
		t.Fatalf("UNMEASURED: seed a key: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM tenant_api_keys WHERE key_hash = ?`, auth.HashAPIKey(secret)) })

	store := engine.NewMySQLStore(db)
	core, plug := guardedLockVerdicts(context.Background(), guardedVerdictInputs{Driver: "mysql", Store: store, DB: db})
	if core || plug {
		t.Fatalf("verdicts core=%t plugin=%t on MySQL, want both false", core, plug)
	}
	calls := new(scheduleCalls)
	api := &apiServer{factory: &fakeStoreFactory{fallback: &countingScheduleStore{WorkflowStore: store, c: calls}}, db: db, guardedNoTenantTable: true, guardedLockColocated: core}
	mux := registerRoutes(http.NewServeMux(), api)
	pdb := &countingPluginDB{PluginDB: getPluginDB(db, nil, plugin.DialectMySQL)}
	p := scheduler.New().(*scheduler.Plugin)
	if err := p.Init(context.Background(), &plugin.Environment{Dialect: plugin.DialectMySQL, DB: pdb, GuardedWriteLockColocated: plug}); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterRoutes(&pluginBodyLimitRouter{mux: mux, defaultLimit: *pluginMaxBodySize, currentPlugin: p.Info().Name}); err != nil {
		t.Fatal(err)
	}
	h := composeAuthChain(mux, mux, authChain{Tenants: ts, Operators: &keyTable{}, Domains: noDomains{asked: new(bool)}})
	stmts := pdb.stmts.Load()
	for name, path := range map[string]string{
		"core":   "/api/schedules/s-1/set-enabled-guarded",
		"plugin": "/schedules/" + uuid.NewString() + "/set-enabled-guarded",
	} {
		name, path := name, path
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, keyedRequest(http.MethodPost, path, secret, `{"enabled":true,"incarnation":1}`))
			readGuardedReply(rec).want(t, http.StatusNotImplemented, "")
			if got, ok := rec.Header()[http.CanonicalHeaderKey(tenantIncarnationHeader)]; ok {
				t.Errorf("%s = %v on MySQL", tenantIncarnationHeader, got)
			}
			if calls.total() != 0 || pdb.begins.Load() != 0 || pdb.stmts.Load() != stmts {
				t.Errorf("store calls %d, plugin transactions %d, plugin statements %d, want none", calls.total(), pdb.begins.Load(), pdb.stmts.Load()-stmts)
			}
		})
	}
}
