package main

// cleat#3552 S5e-2, (o6) strict decode and the older worker. No database: a store whose only reachable methods
// are the two schedule writes, counted, and a plugin DB that opens nothing. The point is what the routes do
// BEFORE a store is reached, so "zero calls" is the assertion and a control that reaches the store (one call)
// is what makes it mean something.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/plugin"
	"github.com/cleat-team/cleat/plugins/scheduler"
)

var errDeadDB = errors.New("the fake plugin database has no database")

// deadPluginDB counts what a plugin route does to its database and fails every statement.
type deadPluginDB struct {
	begins atomic.Int64
	stmts  atomic.Int64
}

type deadRow struct{}

func (deadRow) Scan(...any) error { return errDeadDB }

func (d *deadPluginDB) Begin(context.Context) (plugin.PluginTx, error) {
	d.begins.Add(1)
	return nil, errDeadDB
}
func (d *deadPluginDB) Exec(context.Context, string, ...any) (int64, error) {
	d.stmts.Add(1)
	return 0, errDeadDB
}
func (d *deadPluginDB) Query(context.Context, string, ...any) (plugin.Rows, error) {
	d.stmts.Add(1)
	return nil, errDeadDB
}
func (d *deadPluginDB) QueryRow(context.Context, string, ...any) plugin.RowScanner {
	d.stmts.Add(1)
	return deadRow{}
}
func (d *deadPluginDB) Ping(context.Context) error { return errDeadDB }

// fakeGuardedWorker serves both routes with no database. verdict is the core and plugin verdict at once.
type fakeGuardedWorker struct {
	api   *apiServer
	mux   *http.ServeMux
	calls *scheduleCalls
	pdb   *deadPluginDB
}

type nopCloserFn struct{}

func (nopCloserFn) Close() error { return nil }

var _ io.Closer = nopCloserFn{}

func newFakeGuardedWorker(t *testing.T, verdict bool, dialect plugin.Dialect, filter func(pattern string) bool) *fakeGuardedWorker {
	t.Helper()
	calls := new(scheduleCalls)
	api := &apiServer{
		factory:              &fakeStoreFactory{fallback: &countingScheduleStore{c: calls}},
		guardedNoTenantTable: dialect == plugin.DialectMySQL,
		guardedLockColocated: verdict,
	}
	mux := registerRoutes(http.NewServeMux(), api)
	pdb := new(deadPluginDB)
	p := scheduler.New().(*scheduler.Plugin)
	if err := p.Init(context.Background(), &plugin.Environment{Dialect: dialect, DB: pdb, GuardedWriteLockColocated: verdict}); err != nil {
		t.Fatal(err)
	}
	var router plugin.Router = &pluginBodyLimitRouter{mux: mux, defaultLimit: *pluginMaxBodySize, currentPlugin: p.Info().Name}
	if filter != nil {
		router = &filteringRouter{Router: router, keep: filter}
	}
	if err := p.RegisterRoutes(router); err != nil {
		t.Fatal(err)
	}
	return &fakeGuardedWorker{api: api, mux: mux, calls: calls, pdb: pdb}
}

// filteringRouter registers only the patterns keep admits: the plugin mux of a worker that predates a route.
type filteringRouter struct {
	plugin.Router
	keep func(pattern string) bool
}

func (f *filteringRouter) Handle(pattern string, h http.Handler) {
	if f.keep(pattern) {
		f.Router.Handle(pattern, h)
	}
}

func (f *filteringRouter) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	if f.keep(pattern) {
		f.Router.HandleFunc(pattern, h)
	}
}

// touched is what has reached a database or a store: guarded and unguarded schedule writes, plugin
// transactions and plugin statements.
func (w *fakeGuardedWorker) touched() int64 {
	return w.calls.total() + w.pdb.begins.Load() + w.pdb.stmts.Load()
}

func TestAGuardedScheduleRouteDecodesItsBodyStrictlyAndWritesNothingOnA400(t *testing.T) {
	const ia = 7
	w := newFakeGuardedWorker(t, true, plugin.DialectPostgres, nil)
	tenant, pid := uuid.New(), uuid.New()
	paths := map[string]string{
		"core":   "/api/schedules/s-1/set-enabled-guarded",
		"plugin": "/schedules/" + pid.String() + "/set-enabled-guarded",
	}
	bad := map[string]string{
		"an unknown field":                   `{"enabled":true,"incarnation":7,"extra":1}`,
		"enabled absent":                     `{"incarnation":7}`,
		"incarnation absent":                 `{"enabled":true}`,
		"enabled null":                       `{"enabled":null,"incarnation":7}`,
		"incarnation null":                   `{"enabled":true,"incarnation":null}`,
		"incarnation zero":                   `{"enabled":true,"incarnation":0}`,
		"incarnation negative":               `{"enabled":true,"incarnation":-3}`,
		"incarnation not an integer":         `{"enabled":true,"incarnation":7.5}`,
		"incarnation a string":               `{"enabled":true,"incarnation":"7"}`,
		"enabled a string":                   `{"enabled":"true","incarnation":7}`,
		"data after the object":              `{"enabled":true,"incarnation":7} {}`,
		"stray punctuation after the object": `{"enabled":true,"incarnation":7},`,
		"an array":                           `[true,7]`,
		"an empty body":                      ``,
		"not JSON":                           `enabled=true`,
	}
	for route, path := range paths {
		route, path := route, path
		t.Run(route, func(t *testing.T) {
			// CONTROL: a valid body for a request whose key and body agree gets past the decode and reaches the
			// store (the fake then fails it), so the zero below is the decode's and not a route that cannot
			// reach one.
			before := w.touched()
			rec := directRequest(w.mux, tenant, ia, true, path, `{"enabled":true,"incarnation":7}`)
			if got := w.touched() - before; got < 1 {
				t.Fatalf("CONTROL: a valid body reached nothing (%d %s), so the cases below prove nothing", rec.Code, rec.Body.String())
			}
			for name, body := range bad {
				name, body := name, body
				t.Run(name, func(t *testing.T) {
					before := w.touched()
					reply := readGuardedReply(directRequest(w.mux, tenant, ia, true, path, body))
					reply.want(t, http.StatusBadRequest, "")
					if reply.Error == "" {
						t.Errorf("a 400 with no error text: %s", reply.Raw)
					}
					if got := w.touched() - before; got != 0 {
						t.Errorf("%d store or database call(s) were made for a body that does not decode, want 0", got)
					}
					if got := reply.Header.Get(tenantIncarnationHeader); got != "7" {
						t.Errorf("%s = %q on a 400, want 7: the header is on every reply the key's incarnation reaches", tenantIncarnationHeader, got)
					}
				})
			}
		})
	}
}

// The core route's body bound is its own, and its 413 names the guarded schedule endpoints, not the drained
// tenant endpoints whose helper it must not borrow.
func TestAGuardedScheduleCoreRouteAnswers413PastItsFixedBound(t *testing.T) {
	w := newFakeGuardedWorker(t, true, plugin.DialectPostgres, nil)
	body := `{"enabled":true,"incarnation":7,"pad":"` + strings.Repeat("x", guardedScheduleBodyLimit) + `"}`
	before := w.touched()
	reply := readGuardedReply(directRequest(w.mux, uuid.New(), 7, true, "/api/schedules/s-1/set-enabled-guarded", body))
	reply.want(t, http.StatusRequestEntityTooLarge, "")
	if !strings.Contains(reply.Error, "guarded schedule endpoints") || strings.Contains(reply.Error, "drained") {
		t.Errorf("the 413 says %q, want the guarded schedule endpoints named and not the drained ones", reply.Error)
	}
	if got := w.touched() - before; got != 0 {
		t.Errorf("%d call(s) for an oversized body, want 0", got)
	}
}

// An OLDER worker has neither route. The core family's own miss and the plugin mux's own miss are an unguarded
// 404, which is how a caller tells "this worker cannot do the guarded act" from "the guarded act was refused",
// and nothing was written.
func TestAnOlderWorkerAnswersAnUnguarded404ForBothGuardedRoutesAndWritesNothing(t *testing.T) {
	const guardedOp = "set-enabled-guarded"
	pid := uuid.New()
	t.Run("core", func(t *testing.T) {
		w := newFakeGuardedWorker(t, true, plugin.DialectPostgres, nil)
		// The family as an older worker built it: every operation but this one. A copy, so no global moves.
		old := *schedulesSubtreeRoute
		old.ops = nil
		for _, op := range schedulesSubtreeRoute.ops {
			if !strings.HasSuffix(op.template, guardedOp) {
				old.ops = append(old.ops, op)
			}
		}
		if len(old.ops) != len(schedulesSubtreeRoute.ops)-1 {
			t.Fatalf("UNMEASURED: removed %d operations, want exactly the guarded one", len(schedulesSubtreeRoute.ops)-len(old.ops))
		}
		for _, tc := range []struct {
			name    string
			route   *apiRoute
			code    int
			guarded bool
		}{
			{"current worker (control)", schedulesSubtreeRoute, http.StatusInternalServerError, true},
			{"older worker", &old, http.StatusNotFound, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := w.touched()
				req := httptest.NewRequest(http.MethodPost, "/api/schedules/s-1/set-enabled-guarded", strings.NewReader(`{"enabled":true,"incarnation":7}`))
				req = req.WithContext(auth.WithTenantIncarnation(req.Context(), 7))
				rec := httptest.NewRecorder()
				parts, ok := routeSegments(req, schedulesSubtreeRoute.pattern)
				if !ok {
					t.Fatal("route segments")
				}
				st, _, _ := w.api.factory.OpenStore(context.Background(), uuid.NewString())
				w.api.walkFamily(tc.route, rec, req, parts, st)
				reply := readGuardedReply(rec)
				if tc.guarded {
					// The control: the current table serves the route. The fake store fails the write, which is a 500.
					if reply.Code == http.StatusNotFound || w.touched() == before {
						t.Fatalf("CONTROL: the current table did not serve the route: %d %s", reply.Code, reply.Raw)
					}
					return
				}
				if reply.Code != http.StatusNotFound || reply.Guarded || reply.Detail != "" {
					t.Errorf("older worker = %d guarded=%t detail=%q (%s), want an unguarded 404", reply.Code, reply.Guarded, reply.Detail, reply.Raw)
				}
				if got := w.touched() - before; got != 0 {
					t.Errorf("%d call(s) on an older worker, want 0", got)
				}
			})
		}
	})
	t.Run("plugin", func(t *testing.T) {
		older := newFakeGuardedWorker(t, true, plugin.DialectPostgres, func(p string) bool { return !strings.HasSuffix(p, guardedOp) })
		current := newFakeGuardedWorker(t, true, plugin.DialectPostgres, nil)
		path := "/schedules/" + pid.String() + "/" + guardedOp
		// CONTROL: the current mux serves the route, so the older mux's 404 is the missing pattern's.
		before := current.touched()
		if rec := directRequest(current.mux, uuid.New(), 7, true, path, `{"enabled":true,"incarnation":7}`); rec.Code == http.StatusNotFound || current.touched() == before {
			t.Fatalf("CONTROL: the current mux did not serve the route: %d %s", rec.Code, rec.Body.String())
		}
		before = older.touched()
		reply := readGuardedReply(directRequest(older.mux, uuid.New(), 7, true, path, `{"enabled":true,"incarnation":7}`))
		if reply.Code != http.StatusNotFound || reply.Guarded {
			t.Errorf("older plugin mux = %d guarded=%t (%s), want an unguarded 404", reply.Code, reply.Guarded, reply.Raw)
		}
		if got := older.touched() - before; got != 0 {
			t.Errorf("%d call(s) on an older plugin mux, want 0", got)
		}
	})
}
