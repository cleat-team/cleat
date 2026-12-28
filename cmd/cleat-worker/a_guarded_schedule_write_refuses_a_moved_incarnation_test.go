package main

// cleat#3552 S5e-2, (o6) for the two `set-enabled-guarded` schedule routes, as the runtime login through the real
// auth chain and the real stores, on PostgreSQL and SQL Server.
//
// THE QUESTION. A request authenticates as incarnation I1 of tenant T. Before its handler runs, T is dropped,
// its tombstone cleared and the id recreated as I2. The id is the same; the tenant is not. A write that lands on
// "T's schedule" has landed on I2's. The guarded routes answer 409 incarnation_moved, with `guarded`, and I2's
// schedule is as it was.
//
// HOW IT IS HELD. newHeldChain composes the real chain around an inner handler that signals, blocks and then
// calls the router, so the request is authenticated (as I1, with I1's key) and has not yet reached its handler
// while the tenant is recreated. I2's schedules are READ FROM THE DATABASE after the reply and before it is
// inspected, and every refusal is paired with a control that writes, so "unchanged" is a comparison of readings.

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine/testutil"
)

// heldScheduleCase is one run of the held scenario.
type heldScheduleCase struct {
	route   guardedRoute
	enabled bool // what the request asks for
	reuse   bool // the tenant is dropped and recreated while the request is held
}

// heldOutcome is what the scenario left behind.
type heldOutcome struct {
	reply guardedReply
	i1    int64
	i2    int64 // 0 without a reuse
	// the schedule the request addressed, on whichever incarnation holds the id when it ran.
	coreName string
	pluginID uuid.UUID
	tenant   uuid.UUID
	// the schedules' state after the reply: core disabled, plugin enabled.
	coreDisabled   bool
	pluginEnabled  bool
	coreWasDisable bool // the seeded state, so a flip is visible
	pluginWasOn    bool
}

// runHeld holds a request authenticated as I1, optionally drops and recreates the tenant while it is held,
// releases it and reads the schedules back. The schedule is seeded in the state OPPOSITE to what the request
// asks, so a write that lands is visible as a flip.
func (w *guardedWorker) runHeld(t *testing.T, c heldScheduleCase) heldOutcome {
	t.Helper()
	id := uuid.New()
	key1, i1 := w.provision(id)
	out := heldOutcome{i1: i1, tenant: id, coreName: "s5e2-" + uuid.NewString()[:8], pluginID: uuid.New()}
	out.coreWasDisable, out.pluginWasOn = c.enabled, !c.enabled // opposite of the request: enabled=true wants a disabled schedule
	seed := func() {
		w.seedCoreSchedule(t, id, out.coreName, out.coreWasDisable)
		w.seedPluginSchedule(t, id, out.pluginID, out.pluginWasOn)
	}
	if !c.reuse {
		seed()
	}
	held := w.held.Hold(keyedRequest(http.MethodPost, c.route.path(out.coreName, out.pluginID), key1, guardedBody(c.enabled, i1)))
	if !held.Seen.HasIncarnation || held.Seen.Incarnation != i1 {
		t.Fatalf("the chain handed the held request incarnation %+v, want %d", held.Seen, i1)
	}
	if c.reuse {
		_, i2 := w.recreate(id)
		if i2 == i1 {
			t.Fatalf("UNMEASURED: the recreated tenant has incarnation %d, the same as the first; the case needs two", i2)
		}
		out.i2 = i2
		seed() // I2's schedule: same name, same id
	}
	held.NoReplyYet()
	w.held.Release()
	rec := held.Wait()
	// State first, reply second: what the database says is not derived from what the route said.
	out.coreDisabled, _ = w.coreSchedule(t, id, out.coreName)
	out.pluginEnabled, _ = w.pluginSchedule(t, id, out.pluginID)
	out.reply = readGuardedReply(rec)
	return out
}

func forEachGuardedScheduleDialect(t *testing.T, fn func(t *testing.T, w *guardedWorker)) {
	for _, d := range guardedScheduleDialects {
		d := d
		t.Run(string(d), func(t *testing.T) {
			requireGuardedScheduleDialect(t, d)
			g := newGuardedScratch(t, d)
			fn(t, newGuardedWorker(t, g, nil))
		})
	}
}

func TestAGuardedScheduleWriteRefusesAnIncarnationThatMovedWhileItWasHeld(t *testing.T) {
	forEachGuardedScheduleDialect(t, func(t *testing.T, w *guardedWorker) {
		for _, route := range guardedRoutes {
			for _, enabled := range []bool{true, false} {
				route, enabled := route, enabled
				t.Run(route.name+"/enabled="+strconv.FormatBool(enabled), func(t *testing.T) {
					w.held = newHeldChain(t, w.mux, w.mux, w.chain())
					o := w.runHeld(t, heldScheduleCase{route: route, enabled: enabled, reuse: true})
					o.reply.want(t, http.StatusConflict, "incarnation_moved")
					if got := o.reply.Header.Get(tenantIncarnationHeader); got != strconv.FormatInt(o.i1, 10) {
						t.Errorf("the reply names incarnation %q, want the key's own, %d (I2 is %d)", got, o.i1, o.i2)
					}
					// I2's schedules are as they were seeded.
					if o.coreDisabled != o.coreWasDisable {
						t.Errorf("I2's core schedule changed: disabled=%t, was %t", o.coreDisabled, o.coreWasDisable)
					}
					if o.pluginEnabled != o.pluginWasOn {
						t.Errorf("I2's plugin schedule changed: enabled=%t, was %t", o.pluginEnabled, o.pluginWasOn)
					}
				})
			}
		}
	})
}

// The control for the case above: the same hold with no reuse. The request lands, so the refusal above is the
// guard's and not a request that could never write.
func TestAGuardedScheduleWriteWithoutAReuseLandsTheWrite(t *testing.T) {
	forEachGuardedScheduleDialect(t, func(t *testing.T, w *guardedWorker) {
		for _, route := range guardedRoutes {
			for _, enabled := range []bool{true, false} {
				route, enabled := route, enabled
				t.Run(route.name+"/enabled="+strconv.FormatBool(enabled), func(t *testing.T) {
					w.held = newHeldChain(t, w.mux, w.mux, w.chain())
					o := w.runHeld(t, heldScheduleCase{route: route, enabled: enabled, reuse: false})
					o.reply.want(t, http.StatusOK, "")
					want := map[bool]string{true: "enabled", false: "disabled"}[enabled]
					if o.reply.Status != want {
						t.Errorf("status = %q, want %q", o.reply.Status, want)
					}
					if got := o.reply.Header.Get(tenantIncarnationHeader); got != strconv.FormatInt(o.i1, 10) {
						t.Errorf("the reply names incarnation %q, want %d", got, o.i1)
					}
					if route.name == "core" && o.coreDisabled == o.coreWasDisable {
						t.Errorf("the write did not land: core schedule disabled=%t, seeded %t", o.coreDisabled, o.coreWasDisable)
					}
					if route.name == "plugin" && o.pluginEnabled == o.pluginWasOn {
						t.Errorf("the write did not land: plugin schedule enabled=%t, seeded %t", o.pluginEnabled, o.pluginWasOn)
					}
				})
			}
		}
	})
}

// chain is the auth chain main.go composes, over this worker's resolver.
func (w *guardedWorker) chain() authChain {
	return authChain{Tenants: w.ts, Operators: &keyTable{}, Domains: noDomains{asked: new(bool)}}
}

// The known positive for the held case. TODAY'S unguarded routes, held the same way, write to I2's schedule: the
// hole the guarded routes close. Without it a held case that "refuses" could be a held case that cannot write.
func TestAnUnguardedScheduleEnableHeldTheSameWayWritesToTheRecreatedTenantsSchedule(t *testing.T) {
	forEachGuardedScheduleDialect(t, func(t *testing.T, w *guardedWorker) {
		for _, tc := range []struct {
			route string
			req   func(key, name string, pid uuid.UUID) *http.Request
		}{
			{"core /enable", func(key, name string, _ uuid.UUID) *http.Request {
				return keyedRequest(http.MethodPost, "/api/schedules/"+name+"/enable", key, "")
			}},
			{"plugin PUT", func(key, _ string, pid uuid.UUID) *http.Request {
				return keyedRequest(http.MethodPut, "/schedules/"+pid.String(), key, `{"enabled":true}`)
			}},
		} {
			t.Run(tc.route, func(t *testing.T) {
				w.held = newHeldChain(t, w.mux, w.mux, w.chain())
				id := uuid.New()
				key1, _ := w.provision(id)
				name, pid := "s5e2-"+uuid.NewString()[:8], uuid.New()
				held := w.held.Hold(tc.req(key1, name, pid))
				_, _ = w.recreate(id)
				// I2's schedules, DISABLED: an enable that lands is a flip.
				if _, ok := w.coreSchedule(t, id, name); !ok {
					w.seedCoreSchedule(t, id, name, true)
				}
				if _, ok := w.pluginSchedule(t, id, pid); !ok {
					w.seedPluginSchedule(t, id, pid, false)
				}
				w.held.Release()
				rec := held.Wait()
				if rec.Code != http.StatusOK {
					t.Fatalf("the unguarded route answered %d %s", rec.Code, rec.Body.String())
				}
				if tc.route == "core /enable" {
					if disabled, _ := w.coreSchedule(t, id, name); disabled {
						t.Error("the unguarded enable did not enable I2's core schedule: the held case could not have caught a write")
					}
				} else if enabled, _ := w.pluginSchedule(t, id, pid); !enabled {
					t.Error("the unguarded PUT did not enable I2's plugin schedule: the held case could not have caught a write")
				}
			})
		}
	})
}

// lazyBody is a request body whose bytes arrive when the test says so, after the request is held.
type lazyBody struct {
	r io.Reader
	w *io.PipeWriter
}

func newLazyBody() *lazyBody {
	pr, pw := io.Pipe()
	return &lazyBody{r: pr, w: pw}
}

func (l *lazyBody) Read(p []byte) (int, error) { return l.r.Read(p) }
func (l *lazyBody) send(s string) {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); _, _ = io.WriteString(l.w, s); l.w.Close() }()
}

// (o6), the current incarnation named by an EARLIER key. The request authenticated as I1 and its body names I2,
// the tenant that holds the id by the time the body is read. The key and the body disagree, so the route refuses
// BEFORE opening a transaction: zero guarded-store calls, zero plugin transactions, and I2 unchanged.
//
// The body is a pipe that is written only after the tenant is recreated, because at hold time I2 does not exist
// and afterwards I1's key is gone: this is the one construction in which an I1 key carries an I2 body through
// the real chain.
func TestAGuardedScheduleWriteNamesTheCurrentIncarnationWithAnEarlierKey(t *testing.T) {
	forEachGuardedScheduleDialect(t, func(t *testing.T, w *guardedWorker) {
		for _, route := range guardedRoutes {
			route := route
			t.Run(route.name, func(t *testing.T) {
				w.held = newHeldChain(t, w.mux, w.mux, w.chain())
				id := uuid.New()
				key1, i1 := w.provision(id)
				name, pid := "s5e2-"+uuid.NewString()[:8], uuid.New()
				body := newLazyBody()
				req := httptest.NewRequest(http.MethodPost, route.path(name, pid), body)
				req.Header.Set("Authorization", "Bearer "+key1)
				held := w.held.Hold(req)
				_, i2 := w.recreate(id)
				w.seedCoreSchedule(t, id, name, true)
				w.seedPluginSchedule(t, id, pid, false)
				body.send(guardedBody(true, i2))
				calls, begins, stmts := w.calls.total(), w.pdb.begins.Load(), w.pdb.stmts.Load()
				w.held.Release()
				rec := held.Wait()
				coreDisabled, _ := w.coreSchedule(t, id, name)
				pluginEnabled, _ := w.pluginSchedule(t, id, pid)
				reply := readGuardedReply(rec)
				if i1 == i2 {
					t.Fatalf("UNMEASURED: both incarnations are %d", i1)
				}
				reply.want(t, http.StatusConflict, "incarnation_moved")
				if got := reply.Header.Get(tenantIncarnationHeader); got != strconv.FormatInt(i1, 10) {
					t.Errorf("the reply names incarnation %q, want the key's, %d", got, i1)
				}
				if got := w.calls.total() - calls; got != 0 {
					t.Errorf("%d store write call(s) reached the store, want 0: the key and the body disagreed, so no transaction should have opened", got)
				}
				if got := w.pdb.begins.Load() - begins; got != 0 {
					t.Errorf("%d plugin transaction(s) opened, want 0", got)
				}
				if got := w.pdb.stmts.Load() - stmts; got != 0 {
					t.Errorf("%d plugin statement(s) ran, want 0", got)
				}
				if !coreDisabled || pluginEnabled {
					t.Errorf("I2's schedules changed: core disabled=%t (seeded true), plugin enabled=%t (seeded false)", coreDisabled, pluginEnabled)
				}
			})
		}
	})
}

// (o6), a held drop. A session holds the tenant's row with the statement a drop takes; the guarded request,
// not held by the chain, authenticates and then WAITS in the lock. The holder changes the incarnation and
// commits: the request, which authenticated as the old one, then answers 409 and writes nothing. The wait is
// observed from the SERVER (pg_blocking_pids / sys.dm_exec_requests), not from a sleep.
//
// A bump of `incarnation` stands in for delete-and-recreate (foreign keys from the tenant's children block a
// bare delete); the lock and the locked compare are the same ones.
func TestAGuardedScheduleWriteWaitsForAHeldDropAndThenRefuses(t *testing.T) {
	forEachGuardedScheduleDialect(t, func(t *testing.T, w *guardedWorker) {
		for _, route := range guardedRoutes {
			route := route
			t.Run(route.name, func(t *testing.T) {
				id := uuid.New()
				key1, i1 := w.provision(id)
				name, pid := "s5e2-"+uuid.NewString()[:8], uuid.New()
				w.seedCoreSchedule(t, id, name, true)
				w.seedPluginSchedule(t, id, pid, false)

				// The holder: the drop's own lock statement on the tenant's row.
				holder, err := w.owner.Conn(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Close()
				tx, err := holder.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				var pid64 int64
				var lockQ, pidQ, bump string
				if w.dialect == testutil.DialectPostgres {
					pidQ = `SELECT pg_backend_pid()`
					lockQ = `SELECT incarnation FROM admin.tenants WHERE tenant_id = $1 FOR UPDATE`
					bump = `UPDATE admin.tenants SET incarnation = incarnation + 1000 WHERE tenant_id = $1`
				} else {
					pidQ = `SELECT @@SPID`
					lockQ = `SELECT incarnation FROM admin.tenants WITH (UPDLOCK, ROWLOCK) WHERE tenant_id = @p1`
					bump = `UPDATE admin.tenants SET incarnation = incarnation + 1000 WHERE tenant_id = @p1`
				}
				if err := tx.QueryRow(pidQ).Scan(&pid64); err != nil {
					t.Fatal(err)
				}
				var held int64
				if err := tx.QueryRow(lockQ, id.String()).Scan(&held); err != nil || held != i1 {
					t.Fatalf("UNMEASURED: the holder read incarnation %d, %v; want %d", held, err, i1)
				}

				done := make(chan struct{})
				var rec *httptest.ResponseRecorder
				go func() {
					defer close(done)
					rec = httptest.NewRecorder()
					w.held.Handler.ServeHTTP(rec, keyedRequest(http.MethodPost, route.path(name, pid), key1, guardedBody(false, i1)))
				}()
				w.waitBlocked(t, pid64, done)
				if _, err := tx.Exec(bump, id.String()); err != nil {
					t.Fatalf("UNMEASURED: change the incarnation: %v", err)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				<-done
				coreDisabled, _ := w.coreSchedule(t, id, name)
				pluginEnabled, _ := w.pluginSchedule(t, id, pid)
				reply := readGuardedReply(rec)
				reply.want(t, http.StatusConflict, "incarnation_moved")
				if !coreDisabled || pluginEnabled {
					t.Errorf("the schedules changed: core disabled=%t (seeded true), plugin enabled=%t (seeded false)", coreDisabled, pluginEnabled)
				}
				if strings.TrimSpace(reply.Raw) == "" {
					t.Error("empty reply")
				}
			})
		}
	})
}
