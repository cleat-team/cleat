package main

// cleat#3552 S5e-3, (o6) for `cancel-guarded`, as the runtime login through the real auth chain and the real stores, on PostgreSQL and
// SQL Server. The schedule routes' own version is a_guarded_schedule_write_refuses_a_moved_incarnation_test.go; this is the same question
// asked of a run.
//
// THE QUESTION. A request authenticates as incarnation I1 of tenant T and names a run id. Before its handler runs, T is dropped, its
// tombstone cleared and the id recreated as I2, and a `running` run with the SAME id is made under I2. The tenant id is the same and the
// run id is the same; the tenant is not. A cancel that lands has cancelled I2's run. `cancel-guarded` answers 409 incarnation_moved with
// `guarded` and the header naming I1, and I2's run is as it was: status, generation and cancellation flag, READ FROM THE DATABASE after the
// reply and before it is inspected.
//
// "Zero store calls" below means two counters, both zero: store RESOLUTIONS (the factory's OpenStore, which every read the handler's
// prelude makes goes through) and GUARDED calls (CancelWorkflowGuardedReceipt and RequestCancellationGuardedReceipt on the store the
// handler was given). A request refused before the prelude resolves no store at all.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// settleCalls counts what reached the engine through the cancel route.
type settleCalls struct {
	opens   atomic.Int64 // store resolutions (StoreFactory.OpenStore)
	guarded atomic.Int64 // guarded cancels that reached a store
}

// zero reports whether nothing was resolved and nothing was written.
func (c *settleCalls) zero() bool { return c.opens.Load() == 0 && c.guarded.Load() == 0 }

// countingSettleFactory counts every store its inner factory opens and wraps it in countingSettleStore.
type countingSettleFactory struct {
	engine.StoreFactory
	c *settleCalls
}

func (f countingSettleFactory) OpenStore(ctx context.Context, tenantID string, queues ...string) (engine.WorkflowStore, io.Closer, error) {
	f.c.opens.Add(1)
	st, closer, err := f.StoreFactory.OpenStore(ctx, tenantID, queues...)
	if err != nil {
		return nil, nil, err
	}
	return &countingSettleStore{WorkflowStore: st, c: f.c}, closer, nil
}

// countingSettleStore embeds engine.WorkflowStore, so it exposes the verbs and nothing else of the store it wraps, and adds the two guarded
// receipts, counted, which forward to the wrapped store's own.
type countingSettleStore struct {
	engine.WorkflowStore
	c *settleCalls
}

func (s *countingSettleStore) CancelWorkflowGuardedReceipt(ctx context.Context, id, reason string, incarnation int64) (engine.SettleReceipt, error) {
	s.c.guarded.Add(1)
	gs, ok := s.WorkflowStore.(engine.GuardedSettleStore)
	if !ok {
		return engine.SettleReceipt{}, fmt.Errorf("%T does not implement engine.GuardedSettleStore", s.WorkflowStore)
	}
	return gs.CancelWorkflowGuardedReceipt(ctx, id, reason, incarnation)
}

func (s *countingSettleStore) RequestCancellationGuardedReceipt(ctx context.Context, id, reason string, incarnation int64) (engine.SettleReceipt, error) {
	s.c.guarded.Add(1)
	gs, ok := s.WorkflowStore.(engine.GuardedSettleStore)
	if !ok {
		return engine.SettleReceipt{}, fmt.Errorf("%T does not implement engine.GuardedSettleStore", s.WorkflowStore)
	}
	return gs.RequestCancellationGuardedReceipt(ctx, id, reason, incarnation)
}

// guardedCancelWorker is guardedWorker (the provisioning, the recreate, the auth.TenantStore resolving keys, all as the runtime login) with
// the cancel route served over the counting factory. guardedWorker's own mux serves the schedule routes and is not used here.
type guardedCancelWorker struct {
	*guardedWorker
	cc   *settleCalls
	cmux *http.ServeMux
}

func newGuardedCancelWorker(t *testing.T, g *guardedScratch) *guardedCancelWorker {
	t.Helper()
	w := &guardedCancelWorker{guardedWorker: newGuardedWorker(t, g, nil), cc: new(settleCalls)}
	api := &apiServer{
		factory:              countingSettleFactory{StoreFactory: g.factory, c: w.cc},
		db:                   g.app,
		guardedNoTenantTable: g.dialect == testutil.DialectMySQL,
		guardedLockColocated: true,
	}
	w.cmux = registerRoutes(http.NewServeMux(), api)
	return w
}

// hold returns a chain that holds the marked requests after authentication and then serves the cancel route.
func (w *guardedCancelWorker) hold() *heldChain {
	return newHeldChain(w.t, w.cmux, w.cmux, w.chain())
}

func cancelGuardedBody(preemptive bool, incarnation int64) string {
	return fmt.Sprintf(`{"reason":"s5e3","preemptive":%t,"incarnation":%d}`, preemptive, incarnation)
}

func cancelGuardedPath(runID string) string { return "/api/workflows/" + runID + "/cancel-guarded" }

// cancelRunState is what a cancel can change on a run, read as the owner.
type cancelRunState struct {
	Status     string
	Generation int64
	CancelReq  bool
	Found      bool
}

func (g *guardedScratch) runState(t *testing.T, tenant uuid.UUID, id string) cancelRunState {
	t.Helper()
	c, done := g.ownerConn(t, tenant)
	defer done()
	table := "workflow_leases"
	if g.dialect == testutil.DialectMSSQL {
		table = "workflow_instances"
	}
	var s cancelRunState
	err := c.QueryRowContext(context.Background(),
		`SELECT status, generation, cancellation_requested FROM `+table+` WHERE tenant_id = `+g.ph(1)+` AND id = `+g.ph(2), tenant.String(), id).
		Scan(&s.Status, &s.Generation, &s.CancelReq)
	switch {
	case err == sql.ErrNoRows:
		return cancelRunState{}
	case err != nil:
		t.Fatalf("UNMEASURED: read run %s: %v", id, err)
	}
	s.Found = true
	return s
}

// seedCancelTarget makes the run runID under tenant's CURRENT incarnation, as the owner: an `auth` definition, a started run, and the run set
// to `running` held by a worker. Both are then read back through the RUNTIME store the route resolves, and a seed that does not read back
// fails the test as UNMEASURED, so a missing seed can never read as the prelude's 404.
func (w *guardedCancelWorker) seedCancelTarget(t *testing.T, tenant uuid.UUID, runID string) {
	t.Helper()
	ctx := context.Background()
	var owner interface {
		DeployWorkflowDef(context.Context, *engine.WorkflowDef) error
		StartNewRun(ctx context.Context, runID, defName string, defVersion int, input json.RawMessage, idempotencyKey string, tenantID string, priority int) (string, bool, error)
	}
	switch w.dialect {
	case testutil.DialectPostgres:
		owner = engine.NewPostgresStore(w.owner).WithTenant(tenant.String())
	default:
		owner = engine.NewMSSQLStore(w.owner).WithTenant(tenant.String())
	}
	def := "s5e3-" + uuid.NewString()[:8]
	if err := owner.DeployWorkflowDef(ctx, &engine.WorkflowDef{Name: def, Version: 1, WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, ABIVersion: 1, MinVersion: 1, Exposure: engine.ExposureAuth}); err != nil {
		t.Fatalf("UNMEASURED: seed the definition: %v", err)
	}
	if _, _, err := owner.StartNewRun(ctx, runID, def, 1, json.RawMessage(`{}`), "", tenant.String(), 0); err != nil {
		t.Fatalf("UNMEASURED: seed the run: %v", err)
	}
	table := "workflow_leases"
	if w.dialect == testutil.DialectMSSQL {
		table = "workflow_instances"
	}
	w.ownerExec(t, tenant, `UPDATE `+table+` SET status = 'running', assigned_to = 'w-seed' WHERE tenant_id = `+w.ph(1)+` AND id = `+w.ph(2), tenant.String(), runID)

	st, closer, err := w.factory.OpenStore(ctx, tenant.String())
	if err != nil {
		t.Fatalf("UNMEASURED: open the runtime store for the seed's read-back: %v", err)
	}
	defer closer.Close()
	if d, err := st.GetWorkflowDef(ctx, def, 1); err != nil || d == nil || d.Exposure != engine.ExposureAuth {
		t.Fatalf("UNMEASURED: the definition does not read back through the runtime store: %v, %v", d, err)
	}
	if inst, err := st.GetWorkflowByID(ctx, runID); err != nil || inst == nil || inst.Status != "running" {
		t.Fatalf("UNMEASURED: the run does not read back as running through the runtime store: %v, %v", inst, err)
	}
	if got := w.runState(t, tenant, runID); !got.Found || got.Status != "running" || got.CancelReq {
		t.Fatalf("UNMEASURED: the seeded run reads back as %+v", got)
	}
}

func forEachGuardedCancelDialect(t *testing.T, fn func(t *testing.T, w *guardedCancelWorker)) {
	for _, d := range guardedScheduleDialects {
		d := d
		t.Run(string(d), func(t *testing.T) {
			requireGuardedScheduleDialect(t, d)
			g := newGuardedScratch(t, d)
			fn(t, newGuardedCancelWorker(t, g))
		})
	}
}

// heldCancel is runHeld for cancel-guarded: a request authenticated as I1, held, optionally with the tenant dropped and recreated and
// the run made under I2, then released.
type heldCancel struct {
	reply         guardedReply
	i1, i2        int64
	tenant        uuid.UUID
	runID         string
	before, after cancelRunState
}

func (w *guardedCancelWorker) runHeldCancel(t *testing.T, preemptive, reuse bool) heldCancel {
	t.Helper()
	w.held = w.hold()
	id := uuid.New()
	key1, i1 := w.provision(id)
	out := heldCancel{i1: i1, tenant: id, runID: uuid.NewString()}
	if !reuse {
		w.seedCancelTarget(t, id, out.runID)
	}
	held := w.held.Hold(keyedRequest(http.MethodPost, cancelGuardedPath(out.runID), key1, cancelGuardedBody(preemptive, i1)))
	if !held.Seen.HasIncarnation || held.Seen.Incarnation != i1 {
		t.Fatalf("the chain handed the held request incarnation %+v, want %d", held.Seen, i1)
	}
	if reuse {
		_, i2 := w.recreate(id)
		if i2 == i1 {
			t.Fatalf("UNMEASURED: the recreated tenant has incarnation %d, the same as the first; the case needs two", i2)
		}
		out.i2 = i2
		w.seedCancelTarget(t, id, out.runID) // I2's run: the same id, running
	}
	out.before = w.runState(t, id, out.runID)
	held.NoReplyYet()
	w.held.Release()
	rec := held.Wait()
	// State first, reply second: what the database says is not derived from what the route said.
	out.after = w.runState(t, id, out.runID)
	out.reply = readGuardedReply(rec)
	return out
}

func TestAGuardedCancelRefusesAnIncarnationThatMovedWhileItWasHeld(t *testing.T) {
	forEachGuardedCancelDialect(t, func(t *testing.T, w *guardedCancelWorker) {
		for _, preemptive := range []bool{true, false} {
			preemptive := preemptive
			t.Run("preemptive="+strconv.FormatBool(preemptive), func(t *testing.T) {
				o := w.runHeldCancel(t, preemptive, true)
				o.reply.want(t, http.StatusConflict, "incarnation_moved")
				if got := o.reply.Header.Get(tenantIncarnationHeader); got != strconv.FormatInt(o.i1, 10) {
					t.Errorf("the reply names incarnation %q, want the key's own, %d (I2 is %d)", got, o.i1, o.i2)
				}
				if !o.before.Found || o.after != o.before {
					t.Errorf("I2's run changed: %+v -> %+v", o.before, o.after)
				}
			})
		}
	})
}

// The control for the case above: the same hold with no reuse. The request lands, so the refusal above is the guard's and not a request
// that could never write.
func TestAGuardedCancelWithoutAReuseCancelsTheRun(t *testing.T) {
	forEachGuardedCancelDialect(t, func(t *testing.T, w *guardedCancelWorker) {
		for _, preemptive := range []bool{true, false} {
			preemptive := preemptive
			t.Run("preemptive="+strconv.FormatBool(preemptive), func(t *testing.T) {
				o := w.runHeldCancel(t, preemptive, false)
				o.reply.want(t, http.StatusOK, "")
				want := map[bool]string{true: "cancelled", false: "cancellation_requested"}[preemptive]
				if o.reply.Status != want {
					t.Errorf("status = %q, want %q", o.reply.Status, want)
				}
				if got := o.reply.Header.Get(tenantIncarnationHeader); got != strconv.FormatInt(o.i1, 10) {
					t.Errorf("the reply names incarnation %q, want %d", got, o.i1)
				}
				if o.after == o.before {
					t.Errorf("the write did not land: the run is %+v, seeded %+v", o.after, o.before)
				}
				if preemptive && o.after.Status != "cancelled" {
					t.Errorf("a pre-emptive cancel left the run %q, want cancelled", o.after.Status)
				}
				if !preemptive && !o.after.CancelReq {
					t.Errorf("a cooperative cancel set no flag: %+v", o.after)
				}
			})
		}
	})
}

// (o6), the current incarnation named by an EARLIER key. The request authenticated as I1 and its body names I2, the tenant that holds the
// id by the time the body is read. The key and the body disagree, so the route refuses BEFORE it resolves a store: zero resolutions, zero
// guarded calls, and I2's run unchanged.
//
// The body is a pipe written only after the tenant is recreated, because at hold time I2 does not exist and afterwards I1's key is gone:
// the one construction in which an I1 key carries an I2 body through the real chain.
func TestAGuardedCancelNamesTheCurrentIncarnationWithAnEarlierKey(t *testing.T) {
	forEachGuardedCancelDialect(t, func(t *testing.T, w *guardedCancelWorker) {
		for _, preemptive := range []bool{true, false} {
			preemptive := preemptive
			t.Run("preemptive="+strconv.FormatBool(preemptive), func(t *testing.T) {
				w.held = w.hold()
				id := uuid.New()
				key1, i1 := w.provision(id)
				runID := uuid.NewString()
				body := newLazyBody()
				req := httptest.NewRequest(http.MethodPost, cancelGuardedPath(runID), body)
				req.Header.Set("Authorization", "Bearer "+key1)
				held := w.held.Hold(req)
				_, i2 := w.recreate(id)
				w.seedCancelTarget(t, id, runID)
				before := w.runState(t, id, runID)
				body.send(cancelGuardedBody(preemptive, i2))
				opens, guarded := w.cc.opens.Load(), w.cc.guarded.Load()
				w.held.Release()
				rec := held.Wait()
				after := w.runState(t, id, runID)
				reply := readGuardedReply(rec)
				if i1 == i2 {
					t.Fatalf("UNMEASURED: both incarnations are %d", i1)
				}
				reply.want(t, http.StatusConflict, "incarnation_moved")
				if got := reply.Header.Get(tenantIncarnationHeader); got != strconv.FormatInt(i1, 10) {
					t.Errorf("the reply names incarnation %q, want the key's, %d", got, i1)
				}
				if got := w.cc.opens.Load() - opens; got != 0 {
					t.Errorf("%d store resolution(s), want 0: the key and the body disagreed, so nothing should have been read", got)
				}
				if got := w.cc.guarded.Load() - guarded; got != 0 {
					t.Errorf("%d guarded call(s) reached the store, want 0", got)
				}
				if !before.Found || after != before {
					t.Errorf("I2's run changed: %+v -> %+v", before, after)
				}
			})
		}
	})
}

// (o6), a held drop. A session holds the tenant's row with the statement a drop takes; the guarded request, not held by the chain,
// authenticates and then WAITS in the lock function. The holder changes the incarnation and commits: the request, which authenticated as
// the old one, then answers 409 and cancels nothing. The wait is observed from the SERVER (pg_blocking_pids / sys.dm_exec_requests), not
// from a sleep.
//
// A bump of `incarnation` stands in for delete-and-recreate (foreign keys from the tenant's children block a bare delete); the lock and the
// locked compare are the same ones. The control is the same hold released WITHOUT a bump: the cancel then proceeds, so the wait was the
// cancel waiting on the lock and not a cancel that could never run.
func TestAGuardedCancelWaitsForAHeldDropAndThenRefuses(t *testing.T) {
	forEachGuardedCancelDialect(t, func(t *testing.T, w *guardedCancelWorker) {
		for _, bumped := range []bool{true, false} {
			bumped := bumped
			name := "the holder moves the incarnation"
			if !bumped {
				name = "the holder changes nothing"
			}
			t.Run(name, func(t *testing.T) {
				id := uuid.New()
				key1, i1 := w.provision(id)
				runID := uuid.NewString()
				w.seedCancelTarget(t, id, runID)
				before := w.runState(t, id, runID)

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

				chain := w.hold()
				done := make(chan struct{})
				var rec *httptest.ResponseRecorder
				go func() {
					defer close(done)
					rec = httptest.NewRecorder()
					chain.Handler.ServeHTTP(rec, keyedRequest(http.MethodPost, cancelGuardedPath(runID), key1, cancelGuardedBody(true, i1)))
				}()
				w.waitBlocked(t, pid64, done)
				if bumped {
					if _, err := tx.Exec(bump, id.String()); err != nil {
						t.Fatalf("UNMEASURED: change the incarnation: %v", err)
					}
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				<-done
				after := w.runState(t, id, runID)
				reply := readGuardedReply(rec)
				if bumped {
					reply.want(t, http.StatusConflict, "incarnation_moved")
					if after != before {
						t.Errorf("the run changed: %+v -> %+v", before, after)
					}
					return
				}
				reply.want(t, http.StatusOK, "")
				if after == before {
					t.Errorf("the cancel that waited on a release that changed nothing did not land: %+v", after)
				}
			})
		}
	})
}

// The known positive for the held case. TODAY'S /cancel, held the same way, cancels I2's run: the hole cancel-guarded closes. Without
// it a held case that "refuses" could be a held case that cannot write.
func TestAnUnguardedCancelHeldTheSameWayCancelsTheRecreatedTenantsRun(t *testing.T) {
	forEachGuardedCancelDialect(t, func(t *testing.T, w *guardedCancelWorker) {
		w.held = w.hold()
		id := uuid.New()
		key1, _ := w.provision(id)
		runID := uuid.NewString()
		held := w.held.Hold(keyedRequest(http.MethodPost, "/api/workflows/"+runID+"/cancel", key1, `{"reason":"s5e3","preemptive":true}`))
		_, _ = w.recreate(id)
		w.seedCancelTarget(t, id, runID)
		before := w.runState(t, id, runID)
		w.held.Release()
		rec := held.Wait()
		if rec.Code != http.StatusOK {
			t.Fatalf("the unguarded /cancel answered %d %s", rec.Code, rec.Body.String())
		}
		if after := w.runState(t, id, runID); after.Status != "cancelled" || after == before {
			t.Errorf("the unguarded cancel did not cancel I2's run (%+v -> %+v): the held case could not have caught a write", before, after)
		}
	})
}
