package backendkit

// Test helpers for BackOutDrain (cleat#3552, child cleat-3552-s5-6-back-out-drain). Every identifier is bo-prefixed, and
// child 2's fake is used as it is: nothing here edits it.
//
//   - boEnv       dtTestEnv (the fake worker, an in-memory record per DrainID, the key store, the provision-scoped base
//                 client) plus the pieces a back-out adds: a Finish log, the fake operator behind opt.Resume, and a
//                 response tap on the helper's HTTP client.
//   - boOperator  the fake operator: Resume forwards to fw.OpResumeDrained and decodes the reply into a ResumeReport. A
//                 per-call script can wrap the forward (release a gate before or after it, strip `fence`, fail it).
//   - boTap       a RoundTripper that records every reply's status and body, so a held request's refusal is named by its
//                 `detail` and not only by its status.
//   - boTickGuard the invariant the design states for (o6): never "restored" while a held request is unresolved, and never
//                 "restored" beside a suspended tenant, at every fake-clock tick.
//
// AttemptsDone returns at once. That models an app whose attempt is past AttemptTimeout with its request still on the
// wire, which is the case steps 3 and 4 exist for.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type boTapped struct {
	Path   string
	Status int
	Body   []byte
}

// boTap records every reply that passes through it.
type boTap struct {
	inner http.RoundTripper
	mu    sync.Mutex
	log   []boTapped
	// after, when set, runs after each reply is recorded, with its path and status.
	after func(path string, status int)
}

func (t *boTap) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	b, rerr := io.ReadAll(resp.Body)
	resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(b))
	if rerr == nil {
		t.mu.Lock()
		t.log = append(t.log, boTapped{Path: req.URL.Path, Status: resp.StatusCode, Body: b})
		after := t.after
		t.mu.Unlock()
		if after != nil {
			after(req.URL.Path, resp.StatusCode)
		}
	}
	return resp, err
}

// replies are the recorded replies whose path ends in suffix, in order.
func (t *boTap) replies(suffix string) []boTapped {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []boTapped
	for _, r := range t.log {
		if strings.HasSuffix(r.Path, suffix) {
			out = append(out, r)
		}
	}
	return out
}

// setAfter installs the after hook.
func (t *boTap) setAfter(f func(path string, status int)) {
	t.mu.Lock()
	t.after = f
	t.mu.Unlock()
}

// boJSONField is the text of a top-level field of a JSON object body ("" when absent or not an object).
func boJSONField(body []byte, name string) string {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil {
		return ""
	}
	if v, ok := m[name]; ok {
		return fmt.Sprint(v)
	}
	return ""
}

// boIsAbandoned reports ErrDrainAbandoned.
func boIsAbandoned(err error) bool { return errors.Is(err, ErrDrainAbandoned) }

// detail is the JSON `detail` of a recorded reply.
func (r boTapped) detail() string {
	var b struct {
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(r.Body, &b)
	return b.Detail
}

// boOperator is the fake operator behind BackOutOptions.Resume.
type boOperator struct {
	e      *boEnv
	mu     sync.Mutex
	incs   []int64
	seqs   []int
	reps   []ResumeReport
	script func(n int, forward func() ResumeReport) (ResumeReport, error)
}

// boForward is one resume-drained to the fake with the operator's admin key, decoded.
func (o *boOperator) forward(tid string, inc int64) ResumeReport {
	st, body := o.e.fw.OpResumeDrained(tid, inc)
	var b struct {
		Guarded     bool   `json:"guarded"`
		Detail      string `json:"detail"`
		Fence       *int64 `json:"fence"`
		Incarnation *int64 `json:"incarnation"`
	}
	_ = json.Unmarshal(body, &b)
	return ResumeReport{Status: st, Detail: b.Detail, Guarded: b.Guarded, Fence: b.Fence, Incarnation: b.Incarnation}
}

// Resume is BackOutOptions.Resume. n counts the calls from 1 and is the argument to script.
func (o *boOperator) Resume(ctx context.Context, tid string, inc int64) (ResumeReport, error) {
	o.mu.Lock()
	o.incs = append(o.incs, inc)
	o.seqs = append(o.seqs, len(o.e.fw.Log()))
	n, script := len(o.incs), o.script
	o.mu.Unlock()
	var rep ResumeReport
	var err error
	if script == nil {
		rep = o.forward(tid, inc)
	} else {
		rep, err = script(n, func() ResumeReport { return o.forward(tid, inc) })
	}
	o.mu.Lock()
	o.reps = append(o.reps, rep)
	o.mu.Unlock()
	return rep, err
}

// calls is the incarnation each Resume call carried.
func (o *boOperator) calls() []int64 {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.incs)
}

// boEnv is one tenant on one fake worker, with a back-out wired to its record.
type boEnv struct {
	*dtTestEnv
	tap *boTap
	op  *boOperator

	mu       sync.Mutex
	finishes []string
	flips    int
	// flipSeq is how many requests the fake had seen at the flip, flipAt the fake time.
	flipSeq int
	flipAt  time.Time
	// preJoin runs before an attempt is joined at cleanup, so a parked Checkpoint cannot keep a failed test from ending.
	preJoin []func()
	// attemptsDone is step 2; the default returns at once.
	attemptsDone func(ctx context.Context) error
}

// boNewEnv builds the environment. The helper's HTTP client is tapped; every listing answers the authoritative header, as
// dtTestNewEnv sets, so a DrainTenant attempt reaches its suspend instead of stalling on rule 2.
func boNewEnv(t *testing.T, fo fwOptions) *boEnv {
	t.Helper()
	d := dtTestNewEnv(t, fo)
	tap := &boTap{inner: d.fw.HTTPClient().Transport}
	d.base = &Client{BaseURL: d.fw.URL(), HTTPClient: &http.Client{Transport: tap}, APIKey: d.fw.HelperProvisionKey()}
	e := &boEnv{dtTestEnv: d, tap: tap}
	e.op = &boOperator{e: e}
	return e
}

// opts is BackOutOptions over the environment's record.
func (e *boEnv) opts() BackOutOptions {
	m := e.rec.mem(e.opt.DrainID)
	return BackOutOptions{
		DrainID: e.opt.DrainID,
		Flip: func(ctx context.Context, id string) (DrainRecord, error) {
			e.mu.Lock()
			e.flips++
			e.flipSeq, e.flipAt = len(e.fw.Log()), e.fw.Clock.Now()
			e.mu.Unlock()
			return m.Flip(ctx, id)
		},
		AttemptsDone: func(ctx context.Context) error {
			if e.attemptsDone != nil {
				return e.attemptsDone(ctx)
			}
			return nil
		},
		Resume: e.op.Resume,
		Finish: func(ctx context.Context, id, state string) error {
			e.mu.Lock()
			e.finishes = append(e.finishes, state)
			e.mu.Unlock()
			return m.Finish(ctx, id, state)
		},
	}
}

// backOutWith runs one back-out on the fake clock, bounded by a real-time context.
func (e *boEnv) backOutWith(opt BackOutOptions) (BackOutResult, error) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return boBackOut(ctx, e.fw.Clock, e.tid, e.ks, e.base, opt)
}

// backOut is backOutWith with the environment's options.
func (e *boEnv) backOut() (BackOutResult, error) { return e.backOutWith(e.opts()) }

// finished is the Finish log.
func (e *boEnv) finished() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.finishes)
}

// state is the record's state as it stands.
func (e *boEnv) state() string { return e.record().State }

// boAttempt is one DrainTenant attempt on its own goroutine.
type boAttempt struct {
	done chan struct{}
	err  error
	// drop is DropTenantDrained's result, for a drop attempt.
	drop DropResult
}

// async runs f on its own goroutine, bounded by a real-time context, and joins it at cleanup.
func (e *boEnv) async(f func(ctx context.Context) error) *boAttempt {
	return e.start(&boAttempt{done: make(chan struct{})}, f)
}

// start runs f as a's body.
func (e *boEnv) start(a *boAttempt, f func(ctx context.Context) error) *boAttempt {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	go func() {
		defer close(a.done)
		a.err = f(ctx)
	}()
	e.t.Cleanup(func() {
		cancel()
		for _, f := range e.preJoin {
			f()
		}
		<-a.done
	})
	return a
}

// attempt starts one DrainTenant attempt under opt on the fake clock.
func (e *boEnv) attempt(opt DrainOptions) *boAttempt {
	return e.async(func(ctx context.Context) error {
		return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, opt)
	})
}

// dropAttempt starts one DropTenantDrained attempt under opt, on clk.
func (e *boEnv) dropAttempt(clk drainClock, opt DrainOptions) *boAttempt {
	a := &boAttempt{done: make(chan struct{})}
	return e.start(a, func(ctx context.Context) error {
		dr, err := ddDrop(ctx, clk, e.tid, e.base, opt)
		a.drop = dr
		return err
	})
}

// boDiesOnSleep is a clock whose Sleep fails: an attempt that would wait (the resend after a lost reply) returns instead.
// It models an attempt past its AttemptTimeout.
type boDiesOnSleep struct{ drainClock }

var boErrAttemptTimeout = errors.New("bo: the attempt's timeout ended")

func (boDiesOnSleep) Sleep(context.Context, time.Duration) error { return boErrAttemptTimeout }

// boDiesWhen is a clock whose Sleep fails once when() holds, and otherwise sleeps on the underlying clock.
type boDiesWhen struct {
	drainClock
	when func() bool
}

func (c boDiesWhen) Sleep(ctx context.Context, d time.Duration) error {
	if c.when() {
		return boErrAttemptTimeout
	}
	return c.drainClock.Sleep(ctx, d)
}

// wait joins the attempt and returns its error.
func (a *boAttempt) wait(t *testing.T, fw *fakeWorker) error {
	t.Helper()
	select {
	case <-a.done:
		return a.err
	case <-fw.waitCtx.Done():
		t.Fatal("the attempt never returned")
		return nil
	}
}

// awaitGate returns once g's request has arrived, and fails at once, on the test goroutine, if the attempt returned first.
func (e *boEnv) awaitGate(g *fwGate, a *boAttempt) {
	e.t.Helper()
	select {
	case <-g.arrived:
	case <-a.done:
		e.t.Fatalf("the attempt returned (%v) before its gated request arrived", a.err)
	case <-e.fw.waitCtx.Done():
		e.t.Fatalf("gate %s was never reached", g.match)
	}
}

// hold starts an attempt whose nth request on route is held on a gate between arrival and apply, and returns once that
// request has arrived. The gate counts from its creation, so nth 1 is the first request after this call.
func (e *boEnv) hold(route string, nth int, opt DrainOptions) (*fwGate, *boAttempt) {
	e.t.Helper()
	g := e.fw.Gate(fwMatch{Route: route, Nth: nth})
	a := e.attempt(opt)
	e.awaitGate(g, a)
	return g, a
}

// holdDrop starts a DropTenantDrained attempt whose drop-drained request is held on a gate.
func (e *boEnv) holdDrop(opt DrainOptions) (*fwGate, *boAttempt) {
	e.t.Helper()
	g := e.fw.Gate(fwMatch{Route: "drop-drained"})
	a := e.dropAttempt(boDiesOnSleep{e.fw.Clock}, opt)
	e.awaitGate(g, a)
	return g, a
}

// release lets the held request run and waits for its attempt to see the reply and return.
func (e *boEnv) release(g *fwGate, a *boAttempt) error {
	e.t.Helper()
	g.Release()
	return a.wait(e.t, e.fw)
}

// boTickGuard fails the test at any tick where the record reads "restored" while unresolved() says a held request is still
// open, or beside a suspended tenant. A test calls fw.Clock.Advance after the back-out returns to check later ticks.
func (e *boEnv) boTickGuard(unresolved func() bool) {
	e.fw.Clock.OnTick(func(time.Time) {
		if e.state() != "restored" {
			return
		}
		if unresolved != nil && unresolved() {
			e.t.Errorf("the record reads restored while a held request is unresolved")
		}
		if e.fw.Tenant(e.tid).Suspended {
			e.t.Errorf("the record reads restored beside a suspended tenant")
		}
	})
}

// boFlag is a bool a hook sets and a guard reads.
type boFlag struct{ v atomic.Bool }

func (f *boFlag) set()       { f.v.Store(true) }
func (f *boFlag) open() bool { return !f.v.Load() }

// ticks advances the fake clock n times, a minute each, so a guard sees every later tick.
func (e *boEnv) ticks(n int) {
	for i := 0; i < n; i++ {
		e.fw.Clock.Advance(time.Minute)
	}
}

// requireRestored asserts the end state every leg that ends restored shares.
func (e *boEnv) requireRestored(res BackOutResult, err error) {
	e.t.Helper()
	if err != nil || res.Outcome != "restored" {
		e.t.Fatalf("BackOutDrain = %+v, %v; want restored, nil", res, err)
	}
	if got := e.finished(); !slices.Equal(got, []string{"restored"}) {
		e.t.Fatalf("Finish calls = %v, want [restored]", got)
	}
	if e.state() != "restored" {
		e.t.Fatalf("record state = %q, want restored", e.state())
	}
}

// requireRestoring asserts the end state every leg that stops short shares: the record still owes the restore, and
// Finish was never called.
func (e *boEnv) requireRestoring() {
	e.t.Helper()
	if got := e.finished(); len(got) != 0 {
		e.t.Fatalf("Finish calls = %v, want none", got)
	}
	if e.state() != "restoring" {
		e.t.Fatalf("record state = %q, want restoring", e.state())
	}
}

// requireDropped asserts the end state every dropped leg shares.
func (e *boEnv) requireDropped(res BackOutResult, err error) {
	e.t.Helper()
	if err != nil || res.Outcome != "dropped" {
		e.t.Fatalf("BackOutDrain = %+v, %v; want dropped, nil", res, err)
	}
	if got := e.finished(); !slices.Equal(got, []string{"dropped"}) {
		e.t.Fatalf("Finish calls = %v, want [dropped]", got)
	}
}

// tenantLive reports whether the tenant exists and is not suspended.
func (e *boEnv) tenantLive() bool {
	t := e.fw.Tenant(e.tid)
	return t.Exists && !t.Suspended
}

// boRefs adds n disabled schedules (core ones, then plugin ones) to the tenant and returns their refs.
func (e *boEnv) boSchedules(core, plugin int) []ScheduleRef {
	var refs []ScheduleRef
	for i := 0; i < core; i++ {
		refs = append(refs, ScheduleRef{Kind: ScheduleKindCore, ID: e.fw.AddSchedule(e.tid, fwSchedSpec{Name: "core-" + string(rune('a'+i)), Enabled: true})})
	}
	for i := 0; i < plugin; i++ {
		refs = append(refs, ScheduleRef{Kind: ScheduleKindPlugin, ID: e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: true})})
	}
	return refs
}

// allEnabled reports whether every ref is enabled at the fake.
func (e *boEnv) allEnabled(refs []ScheduleRef) bool {
	for _, r := range refs {
		if !e.scheduleEnabled(r.ID) {
			return false
		}
	}
	return true
}

// enabledCount is how many of refs are enabled at the fake.
func (e *boEnv) enabledCount(refs []ScheduleRef) int {
	n := 0
	for _, r := range refs {
		if e.scheduleEnabled(r.ID) {
			n++
		}
	}
	return n
}

// plansBetween counts the drop-plan arrivals whose Seq is above after and at or below upto.
func (e *boEnv) plansBetween(after, upto int) int {
	n := 0
	for _, r := range e.fw.Arrivals(fwMatch{Route: "drop-plan"}) {
		if r.Seq > after && r.Seq <= upto {
			n++
		}
	}
	return n
}

// resumeSeqs is how many requests the fake had seen at each Resume call.
func (o *boOperator) callSeqs() []int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.seqs)
}

// reports are the ResumeReports Resume returned.
func (o *boOperator) reports() []ResumeReport {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.reps)
}

// reuse drops the tenant (suspending it first), deletes the tombstone and recreates the id: it is now I2, live. I2 gets an
// enabled or disabled schedule under every saved ref (a core one by name, a plugin one under the saved id), so a write that
// reaches it is visible. With publish, I2's key is written to the key store as Current, as an app that provisioned the new
// tenant would. With suspend, I2 is suspended and settled.
func (e *boEnv) reuse(saved []ScheduleRef, enabled, publish, suspend bool) int64 {
	e.t.Helper()
	// An enabled schedule starts a run every round: suspend first, then settle what is left, as an operator must before a
	// drop (the drop refuses a tenant with an unsettled run).
	if st, b := e.fw.OpSuspend(e.tid); st != http.StatusOK {
		e.t.Fatalf("reuse: suspend: %d %s", st, b)
	}
	for _, r := range e.fw.Runs(e.tid) {
		if fwUnsettled(r.Status) {
			e.fw.OpForceFail(r.ID)
		}
	}
	if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
		e.t.Fatalf("reuse: suspend and drop: %d %s", st, b)
	}
	if st, b := e.fw.OpDeleteTombstone(e.tid); st != http.StatusOK && st != http.StatusNoContent {
		e.t.Fatalf("reuse: delete tombstone: %d %s", st, b)
	}
	i2 := e.fw.OpRecreate(e.tid)
	for _, ref := range saved {
		if ref.Kind == ScheduleKindCore {
			e.fw.AddSchedule(e.tid, fwSchedSpec{Name: ref.ID, Enabled: enabled})
			continue
		}
		rsSetScheduleID(e.fw, e.fw.AddSchedule(e.tid, fwSchedSpec{Plugin: true, Enabled: enabled}), ref.ID)
	}
	if publish {
		e.fw.MintTenantKey(e.tid, e.ks)
	}
	if suspend {
		if st, b := e.fw.OpSuspend(e.tid); st != http.StatusOK {
			e.t.Fatalf("reuse: suspend I2: %d %s", st, b)
		}
	}
	return i2
}

// loseKey replaces the key store's record with a key the worker never issued: the next request carrying it is a definitive
// 401, and the store holds the same key on reload.
func (e *boEnv) loseKey() {
	e.fw.storeKey(e.ks, e.tid, StoredKey{KeyID: "kid-lost", Secret: "not-a-key-the-worker-knows", Confirmed: true})
}
