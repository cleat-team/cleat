package backendkit

// Test helpers for RestoreSchedules (cleat#3552, child cleat-3552-s5-5-restore-schedules). Every identifier is
// rs-prefixed, and child 2's fake is used as it is: nothing here edits it.
//
//   - rsEnv      the fake worker, a key store holding the tenant's I1 key, the provision-scoped base client, and the
//                tenant's saved schedules.
//   - rsHooks    runs a callback once, after the Nth reply whose path ends in a suffix. The hook sits on the HELPER's
//                http.Client only: fw.Op* and fw.Do use the fake's own client, so the callback's requests never pass
//                through it.
//   - rsReuse    the id is dropped, its tombstone deleted, and it is recreated: the tenant is now I2, holding
//                disabled schedules under the saved names and ids.
//   - rsI2Writes / rsI2Probes   what arrived authenticated with I2's key.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type rsRule struct {
	suffix string
	nth    int
	seen   int
	fired  bool
	fn     func()
}

type rsHooks struct {
	mu    sync.Mutex
	rules []*rsRule
	fails []*rsFail
}

// rsFail makes the nth request whose path ends in suffix fail with a transport error, before it reaches the fake.
type rsFail struct {
	suffix string
	nth    int
	seen   int
}

// failTransport registers a transport error for the nth request whose path ends in suffix.
func (h *rsHooks) failTransport(suffix string, nth int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fails = append(h.fails, &rsFail{suffix: suffix, nth: nth})
}

// shouldFail reports whether this request is one a failTransport rule selects, counting it.
func (h *rsHooks) shouldFail(path string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	hit := false
	for _, f := range h.fails {
		if !strings.HasSuffix(path, f.suffix) {
			continue
		}
		f.seen++
		if f.seen == f.nth {
			hit = true
		}
	}
	return hit
}

// after registers fn to run once, after the nth reply to a request whose path ends in suffix.
func (h *rsHooks) after(suffix string, nth int, fn func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rules = append(h.rules, &rsRule{suffix: suffix, nth: nth, fn: fn})
}

func (h *rsHooks) fire(path string) {
	var run []func()
	h.mu.Lock()
	for _, r := range h.rules {
		if r.fired || !strings.HasSuffix(path, r.suffix) {
			continue
		}
		r.seen++
		if r.seen >= r.nth {
			r.fired = true // set before the callback runs, so a callback that sends requests cannot re-enter it
			run = append(run, r.fn)
		}
	}
	h.mu.Unlock()
	for _, fn := range run {
		fn()
	}
}

type rsTransport struct {
	inner http.RoundTripper
	hooks *rsHooks
}

func (t rsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.hooks.shouldFail(req.URL.Path) {
		return nil, errors.New("rs: injected transport error")
	}
	resp, err := t.inner.RoundTrip(req)
	if err == nil {
		t.hooks.fire(req.URL.Path)
	}
	return resp, err
}

type rsEnv struct {
	t     *testing.T
	fw    *fakeWorker
	ks    *memoryKeyStore
	base  *Client
	hooks *rsHooks
	id    string
	inc   int64
	ctx   context.Context
}

// rsNewEnv builds the world: one tenant at I1 with a confirmed key in the key store.
func rsNewEnv(t *testing.T, opts fwOptions) *rsEnv {
	t.Helper()
	fw := newFakeWorker(t, opts)
	hooks := &rsHooks{}
	// A NEW http.Client over the fake's transport: the hook sees the helper's requests and nothing the test sends
	// through fw.Do or fw.Op*.
	base := &Client{
		BaseURL:    fw.URL(),
		HTTPClient: &http.Client{Transport: rsTransport{inner: fw.HTTPClient().Transport, hooks: hooks}},
		APIKey:     fw.HelperProvisionKey(),
	}
	ks := &memoryKeyStore{}
	id := fw.NewTenant("rs-tenant")
	fw.MintTenantKey(id, ks)
	ctx, cancel := fwWaitContext(t)
	t.Cleanup(cancel)
	return &rsEnv{t: t, fw: fw, ks: ks, base: base, hooks: hooks, id: id, inc: fw.Tenant(id).Incarnation, ctx: ctx}
}

// core adds a disabled core schedule and returns its ref.
func (e *rsEnv) core(name string) ScheduleRef {
	return ScheduleRef{Kind: ScheduleKindCore, ID: e.fw.AddSchedule(e.id, fwSchedSpec{Name: name})}
}

// plugin adds a disabled plugin schedule and returns its ref.
func (e *rsEnv) plugin() ScheduleRef {
	return ScheduleRef{Kind: ScheduleKindPlugin, ID: e.fw.AddSchedule(e.id, fwSchedSpec{Plugin: true})}
}

// restore calls the exported function with the world's defaults.
func (e *rsEnv) restore(saved []ScheduleRef) (RestoreResult, error) {
	return NewProvisioner(e.base).RestoreSchedules(e.ctx, e.id, e.inc, e.ks, e.base, saved)
}

// enabled reports whether the fake holds the schedule enabled, for the tenant id.
func (e *rsEnv) enabled(ref ScheduleRef) bool {
	e.t.Helper()
	for _, s := range e.fw.Schedules() {
		if s.Tenant == e.id && s.Plugin == (ref.Kind == ScheduleKindPlugin) && (s.Name == ref.ID || s.ID == ref.ID) {
			return s.Enabled
		}
	}
	e.t.Fatalf("the fake holds no schedule %+v for tenant %s", ref, e.id)
	return false
}

// rsSetScheduleID gives the fake's schedule oldID the id newID (fwSchedSpec has no ID field).
func rsSetScheduleID(fw *fakeWorker, oldID, newID string) {
	fw.mu.Lock()
	defer fw.mu.Unlock()
	for _, s := range fw.scheds {
		if s.id == oldID {
			s.id = newID
			return
		}
	}
	fw.t.Fatalf("rsSetScheduleID: no schedule %s", oldID)
}

// rsReuse drops the tenant, deletes the tombstone and recreates the id: it is now I2. I2 gets a DISABLED schedule under
// every saved ref (a core one by name, a plugin one under the saved id), so a write that reaches it is visible as an
// enabled schedule. With publish, I2's key is written to the key store, as an app that provisioned the new tenant would.
func (e *rsEnv) reuse(saved []ScheduleRef, publish bool) int64 {
	e.t.Helper()
	if st, b := e.fw.OpSuspendAndDrop(e.id); st != http.StatusOK {
		e.t.Fatalf("rsReuse: suspend and drop: %d %s", st, b)
	}
	if st, b := e.fw.OpDeleteTombstone(e.id); st != http.StatusOK && st != http.StatusNoContent {
		e.t.Fatalf("rsReuse: delete tombstone: %d %s", st, b)
	}
	i2 := e.fw.OpRecreate(e.id)
	for _, ref := range saved {
		if ref.Kind == ScheduleKindCore {
			e.fw.AddSchedule(e.id, fwSchedSpec{Name: ref.ID})
			continue
		}
		rsSetScheduleID(e.fw, e.fw.AddSchedule(e.id, fwSchedSpec{Plugin: true}), ref.ID)
	}
	if publish {
		e.fw.MintTenantKey(e.id, e.ks)
	}
	return i2
}

// rsI2Writes counts the schedule requests that arrived authenticated with an I2 key.
func rsI2Writes(fw *fakeWorker, i2 int64) int {
	n := 0
	for _, e := range fw.Log() {
		if e.KeyIncarnation == i2 && (strings.HasPrefix(e.Route, "core-") || strings.HasPrefix(e.Route, "plugin-")) && e.Route != "core-schedules" && e.Route != "plugin-schedules" {
			n++
		}
	}
	return n
}

// rsI2Probes counts the key probes that arrived authenticated with an I2 key.
func rsI2Probes(fw *fakeWorker, i2 int64) int {
	n := 0
	for _, e := range fw.Log() {
		if e.KeyIncarnation == i2 && e.Route == "keys-list" {
			n++
		}
	}
	return n
}

// rsWrites counts the arrivals of the guarded schedule writes, whoever sent them and whatever key they carried.
func rsWrites(fw *fakeWorker) int {
	return len(fw.Arrivals(fwMatch{Route: "core-set-enabled-guarded"})) + len(fw.Arrivals(fwMatch{Route: "plugin-set-enabled-guarded"}))
}

// rsNoUnguarded fails when any unguarded write arrived from anything but the operator. It counts by ROUTE, not by origin:
// a request whose key did not resolve has no origin, and fw.UnguardedWrites would miss it.
func rsNoUnguarded(t *testing.T, fw *fakeWorker) {
	t.Helper()
	if n := fw.UnguardedWrites(fwOriginHelper); n != 0 {
		t.Fatalf("the helper sent %d unguarded write(s)", n)
	}
	for route := range fwUnguardedRoutes {
		for _, e := range fw.Arrivals(fwMatch{Route: route}) {
			if e.Origin != fwOriginOperator {
				t.Fatalf("an unguarded %s arrived from origin %q: %s %s", route, e.Origin, e.Method, e.Path)
			}
		}
	}
}

type rsOutcomeRes struct {
	res RestoreResult
	dr  DropResult
	err error
}

// rsAsync runs rsRestore in a goroutine.
func rsAsync(e *rsEnv, saved []ScheduleRef) <-chan rsOutcomeRes {
	ch := make(chan rsOutcomeRes, 1)
	go func() {
		res, dr, err := rsRestore(e.ctx, e.id, e.inc, e.ks, e.base, saved, nil)
		ch <- rsOutcomeRes{res, dr, err}
	}()
	return ch
}

// rsAwait waits for rsAsync's result.
func rsAwait(t *testing.T, e *rsEnv, ch <-chan rsOutcomeRes) rsOutcomeRes {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-e.fw.waitCtx.Done():
		t.Fatal("the restore never returned")
		return rsOutcomeRes{}
	}
}

// rsWaitGate waits until g has been reached, and fails at once, on the test goroutine, if the restore returned first:
// that means it never sent the gated request.
func rsWaitGate(t *testing.T, e *rsEnv, g *fwGate, ch <-chan rsOutcomeRes) {
	t.Helper()
	select {
	case <-g.arrived:
	case r := <-ch:
		t.Fatalf("the restore returned before the gated request arrived: %+v", r)
	case <-e.fw.waitCtx.Done():
		t.Fatalf("gate %s was never reached", g.match)
	}
}

// rsDropAuth is a drop-drained authorization for the tenant as it stands (the fence a suspend leaves untouched), good
// for an hour on the fake's database clock.
func rsDropAuth(e *rsEnv) *Authorization {
	f := e.fw.Tenant(e.id).Fence
	return &Authorization{Route: drainRouteDrop, NotAfter: e.fw.DB.Now().Add(time.Hour), Fence: &f, Incarnation: e.inc, Wait: time.Minute}
}
