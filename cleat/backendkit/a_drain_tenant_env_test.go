package backendkit

// The test environment of DrainTenant (child cleat-3552-s5-3-drain-tenant): dtTestEnv wires the S5 fake worker, its
// fake clock and an in-memory drain record, and dtTestRecord is the record's call log with a hook. Unexported names
// here carry the prefix dtTest.

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

var _ drainClock = (*fakeClock)(nil)

// dtTestCall is one Checkpoint call: the drain id it carried, how many requests the fake had seen when it was made (FwSeq,
// comparable with a request's Seq), and the in-memory record's own memCall.
type dtTestCall struct {
	DrainID string
	FwSeq   int
	memCall
}

// dtTestRecord is the app's drain record for the tests: one memDrainRecord PER DrainID, as an app's table has one row per
// drain, with a call log. hook, when set, runs before each call and may fail it or act on the fake.
type dtTestRecord struct {
	fw   *fakeWorker
	mu   sync.Mutex
	recs map[string]*memDrainRecord
	log  []dtTestCall
	hook func(n int, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) error
}

func newDtTestRecord(fw *fakeWorker) *dtTestRecord {
	return &dtTestRecord{fw: fw, recs: map[string]*memDrainRecord{}}
}

func (r *dtTestRecord) mem(id string) *memDrainRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.recs[id]
	if m == nil {
		m = newMemDrainRecord()
		r.recs[id] = m
	}
	return m
}

func (r *dtTestRecord) Checkpoint(ctx context.Context, drainID string, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error) {
	seq := len(r.fw.Log())
	r.mu.Lock()
	n, hook := len(r.log)+1, r.hook
	r.mu.Unlock()
	var rec DrainRecord
	var err error
	if hook != nil {
		err = hook(n, inc, add, settle, auth)
	}
	if err == nil {
		rec, err = r.mem(drainID).Checkpoint(ctx, drainID, inc, add, settle, auth)
	}
	r.mu.Lock()
	r.log = append(r.log, dtTestCall{DrainID: drainID, FwSeq: seq, memCall: memCall{Inc: inc, Add: slices.Clone(add), Settle: slices.Clone(settle), Auth: memCopyAuth(auth), Rec: rec, Err: err}})
	r.mu.Unlock()
	return rec, err
}

// calls is the call log.
func (r *dtTestRecord) calls() []dtTestCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.log)
}

// writes are the calls that add, settle or authorize (not the read form, not the bind).
func (r *dtTestRecord) writes() []dtTestCall {
	var out []dtTestCall
	for _, c := range r.calls() {
		if len(c.Add) > 0 || len(c.Settle) > 0 || c.Auth != nil {
			out = append(out, c)
		}
	}
	return out
}

// dtTestEnv is one tenant on one fake worker, with its tenant key in the key store.
type dtTestEnv struct {
	t     *testing.T
	fw    *fakeWorker
	rec   *dtTestRecord
	ks    *memoryKeyStore
	base  *Client
	tid   string
	keyID string
	inc   int64
	opt   DrainOptions
}

// dtTestNewEnv builds the environment. Every listing answers the authoritative header by default (the fake sends it only
// when scripted); a leg that tests the header overrides Script.
func dtTestNewEnv(t *testing.T, fo fwOptions) *dtTestEnv {
	t.Helper()
	always := func(int) bool { return true }
	if fo.Script.CoreGuarded == nil {
		fo.Script.CoreGuarded = always
	}
	if fo.Script.PluginGuarded == nil {
		fo.Script.PluginGuarded = always
	}
	fw := newFakeWorker(t, fo)
	e := &dtTestEnv{t: t, fw: fw, rec: newDtTestRecord(fw), ks: &memoryKeyStore{}}
	e.base = &Client{BaseURL: fw.URL(), HTTPClient: fw.HTTPClient(), APIKey: fw.HelperProvisionKey()}
	e.tid = fw.NewTenant("dt")
	e.keyID, _ = fw.MintTenantKey(e.tid, e.ks)
	e.inc = fw.Tenant(e.tid).Incarnation
	e.opt = DrainOptions{DrainID: "drain-1", Checkpoint: e.rec.Checkpoint, StallAfter: time.Minute}
	return e
}

// run is one attempt against the fake clock, bounded by a real-time context.
func (e *dtTestEnv) run(opt DrainOptions) error {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return dtDrain(ctx, e.fw.Clock, e.tid, e.ks, e.base, opt)
}

// runDefault is run with the environment's options.
func (e *dtTestEnv) runDefault() error { return e.run(e.opt) }

// noUnguarded fails the test when a helper-origin request was an unguarded write.
func (e *dtTestEnv) noUnguarded() {
	e.t.Helper()
	if n := e.fw.UnguardedWrites(fwOriginHelper); n != 0 {
		e.t.Errorf("the helper sent %d unguarded write(s), want 0", n)
	}
}

// arrivals are the helper-origin arrivals of route, in order.
func (e *dtTestEnv) arrivals(route string) []fwRequest {
	var out []fwRequest
	for _, r := range e.fw.Arrivals(fwMatch{Route: route}) {
		if r.Origin != fwOriginOperator { // an unresolved key (a 401) has no origin
			out = append(out, r)
		}
	}
	return out
}

func (e *dtTestEnv) count(route string) int { return len(e.arrivals(route)) }

// after is the helper-origin arrivals of route whose Seq is above seq.
func (e *dtTestEnv) after(route string, seq int) int {
	n := 0
	for _, r := range e.arrivals(route) {
		if r.Seq > seq {
			n++
		}
	}
	return n
}

// lastSeq is the Seq of the last arrival of route (0 when none).
func (e *dtTestEnv) lastSeq(route string) int {
	a := e.arrivals(route)
	if len(a) == 0 {
		return 0
	}
	return a[len(a)-1].Seq
}

// firstSeq is the Seq of the first arrival of route (0 when none).
func (e *dtTestEnv) firstSeq(route string) int {
	a := e.arrivals(route)
	if len(a) == 0 {
		return 0
	}
	return a[0].Seq
}

// mutating is the helper-origin requests that are not reads.
func (e *dtTestEnv) mutating() []fwRequest {
	var out []fwRequest
	for _, r := range e.fw.Log() {
		if r.Origin != fwOriginHelper {
			continue
		}
		switch r.Route {
		case "drop-plan", "keys-list", "list-workflows", "core-schedules", "plugin-schedules":
			continue
		}
		out = append(out, r)
	}
	return out
}

// asBlocked unwraps the verdict as an *ErrDrainBlocked (the plain type, never the unsupported one).
func dtTestAsBlocked(t *testing.T, err error) *ErrDrainBlocked {
	t.Helper()
	var b *ErrDrainBlocked
	if !errors.As(err, &b) {
		t.Fatalf("err = %v (%T), want *ErrDrainBlocked", err, err)
	}
	return b
}

func dtTestAsUnsupported(t *testing.T, err error) *ErrDrainUnsupported {
	t.Helper()
	var u *ErrDrainUnsupported
	if !errors.As(err, &u) {
		t.Fatalf("err = %v (%T), want *ErrDrainUnsupported", err, err)
	}
	return u
}

func dtTestContains(s, sub string) bool { return strings.Contains(s, sub) }

// dtTestGo runs f on its own goroutine with its own context and, at cleanup, cancels and joins it, so nothing reports
// after the test has ended.
func dtTestGo(t *testing.T, f func(ctx context.Context) error) (wait func() error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	done := make(chan error, 1)
	go func() { done <- f(ctx) }()
	var once sync.Once
	var res error
	wait = func() error {
		once.Do(func() { res = <-done; cancel() })
		return res
	}
	t.Cleanup(func() { cancel(); _ = wait() })
	return wait
}

// dtOnTick runs f at every tick; n counts them from 1.
func (e *dtTestEnv) onTick(f func(n int)) {
	n := 0
	e.fw.Clock.OnTick(func(time.Time) { n++; f(n) })
}

// planBody is a current drop-plan reply for tenant e.tid at incarnation inc, for fw.Script.
func (e *dtTestEnv) planBody(inc int64, unsettled int) map[string]any {
	return map[string]any{
		"tenant_id": e.tid, "name": "dt", "suspended": false, "unsettled_runs": unsettled,
		"tables": []any{}, "total_rows": 0, "retained": []any{},
		"incarnation": inc, "now": e.fw.DB.Now().UTC().Format(time.RFC3339Nano), "fence": 100,
	}
}

// scriptGuarded scripts one guarded reply of status and detail on route (the first match, or the nth).
func (e *dtTestEnv) scriptGuarded(route string, nth, status int, detail string) {
	body := map[string]any{}
	if detail != "" {
		body["detail"] = detail
	}
	e.fw.Script(fwMatch{Route: route, Nth: nth}, fwReply{Status: status, Guarded: true, Body: body})
}

// elapsed is the fake time since the clock began.
func (e *dtTestEnv) elapsed() time.Duration { return e.fw.Clock.Now().Sub(fakeClockEpoch) }
