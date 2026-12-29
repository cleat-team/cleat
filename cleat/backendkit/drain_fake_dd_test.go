package backendkit

// Test helpers of DropTenantDrained's tests (cleat#3552 S5-4; prefix dd). The environment is child 2's fake worker and
// fake clock plus the in-memory drain record, seeded the way DrainTenant leaves them: the record bound to the tenant's
// incarnation by the bind-only Checkpoint, a suspend-drained authorization recorded through the record directly, and
// the tenant suspended by the fake's operator (never by a helper request, so no suspend-drained arrival is a helper's).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"
)

// ddMode is which way the drain was authorized.
type ddMode string

const (
	// ddFenced: the fake reports a fence, the suspend authorization and every drop carry it.
	ddFenced ddMode = "fenced"
	// ddClockOnly: the fake is pre-S5d (no fence), ClockOnly is set, the authorizations are unfenced.
	ddClockOnly ddMode = "clockOnly"
	// ddFencedClockOnly: the fake reports a fence AND ClockOnly is set: a fence the plan reports is sent regardless.
	ddFencedClockOnly ddMode = "fencedClockOnly"
	// ddFencelessStrict: the fake is pre-S5d and ClockOnly is NOT set: the helper must send nothing.
	ddFencelessStrict ddMode = "fencelessStrict"
)

// ddFlag changes how the environment is seeded.
type ddFlag int

const (
	// ddNoAuth records no suspend authorization: the bind-only record of a drain that found the tenant suspended.
	ddNoAuth ddFlag = 1 << iota
	// ddNoBind leaves the record unbound (and so without an authorization).
	ddNoBind
	// ddLive leaves the tenant live.
	ddLive
)

// ddEach runs f once per authorization mode a leg is stated for: fenced, and ClockOnly.
func ddEach(t *testing.T, f func(t *testing.T, mode ddMode)) {
	t.Helper()
	for _, m := range []ddMode{ddFenced, ddClockOnly} {
		t.Run(string(m), func(t *testing.T) { f(t, m) })
	}
}

// ddRecordWriter is the record the helper is wired to.
type ddRecordWriter interface {
	Checkpoint(ctx context.Context, drainID string, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error)
}

// ddBindingRecord is a record double that WOULD bind on an authorization while unbound: where memDrainRecord refuses
// it (ErrDrainUnbound), this one binds the incarnation it is given and records the authorization. A helper that
// proceeds on an unbound record would therefore succeed against it, so a test over it exercises the helper's own
// refusal and not the record's (design (o11)(c)).
type ddBindingRecord struct{ *memDrainRecord }

func (b ddBindingRecord) Checkpoint(ctx context.Context, drainID string, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error) {
	if auth != nil && inc > 0 && b.snapshot().Incarnation == 0 {
		if _, err := b.memDrainRecord.Checkpoint(ctx, drainID, inc, nil, nil, nil); err != nil {
			return DrainRecord{}, err
		}
	}
	return b.memDrainRecord.Checkpoint(ctx, drainID, inc, add, settle, auth)
}

// ddEnv is one seeded drain.
type ddEnv struct {
	t   *testing.T
	fw  *fakeWorker
	mem *memDrainRecord
	rec ddRecordWriter
	tid string
	inc int64
	// fence is the tenant's fence as seeded (0 on a fake with none); a drop removes the tenant, so it is read first.
	fence int64
	base  *Client
	opt   DrainOptions
}

const ddDrainID = "drain-dd"

// ddSeed builds the fake, a tenant, and the record as DrainTenant leaves them.
func ddSeed(t *testing.T, mode ddMode, flags ...ddFlag) *ddEnv {
	t.Helper()
	var fl ddFlag
	for _, f := range flags {
		fl |= f
	}
	fw := newFakeWorker(t, fwOptions{})
	preS5d := mode == ddClockOnly || mode == ddFencelessStrict
	if preS5d {
		fw.Set(func(o *fwOptions) { o.PreS5d = true })
	}
	tid := fw.NewTenant("dd-tenant")
	snap := fw.Tenant(tid)
	mem := newMemDrainRecord()
	e := &ddEnv{t: t, fw: fw, mem: mem, rec: mem, tid: tid, inc: snap.Incarnation, fence: snap.Fence}
	e.base = New(fw.URL(), WithAPIKey(fw.HelperProvisionKey()))
	e.base.HTTPClient = fw.HTTPClient()
	e.opt = DrainOptions{DrainID: ddDrainID, Checkpoint: e.checkpoint, StallAfter: time.Minute,
		ClockOnly: mode == ddClockOnly || mode == ddFencedClockOnly}
	ctx := context.Background()
	if fl&ddNoBind == 0 {
		if _, err := mem.Checkpoint(ctx, ddDrainID, snap.Incarnation, nil, nil, nil); err != nil {
			t.Fatalf("seed: bind: %v", err)
		}
		if fl&ddNoAuth == 0 {
			a := Authorization{Route: drainRouteSuspend, NotAfter: fw.DB.Now().Add(2 * time.Minute), Incarnation: snap.Incarnation, Wait: 3 * time.Minute}
			if !preS5d {
				f := snap.Fence
				a.Fence = &f
			}
			if _, err := mem.Checkpoint(ctx, ddDrainID, snap.Incarnation, nil, nil, &a); err != nil {
				t.Fatalf("seed: suspend authorization: %v", err)
			}
		}
	}
	if fl&ddLive == 0 {
		if st, b := fw.OpSuspend(tid); st != http.StatusOK {
			t.Fatalf("seed: suspend: %d %s", st, b)
		}
	}
	return e
}

// checkpoint is the helper's Checkpoint: the environment's current record, which a test may swap.
func (e *ddEnv) checkpoint(ctx context.Context, drainID string, inc int64, add []ScheduleRef, settle []ScheduleAck, auth *Authorization) (DrainRecord, error) {
	return e.rec.Checkpoint(ctx, drainID, inc, add, settle, auth)
}

// run is one DropTenantDrained call on the fake clock, with a real-time safety deadline.
func (e *ddEnv) run() (DropResult, error) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return e.runCtx(ctx)
}

func (e *ddEnv) runCtx(ctx context.Context) (DropResult, error) {
	return ddDrop(ctx, e.fw.Clock, e.tid, e.base, e.opt)
}

// ddResult is a call's outcome.
type ddResult struct {
	res DropResult
	err error
}

// runAsync starts a call and returns what waits for its outcome.
func (e *ddEnv) runAsync() func() ddResult {
	ch := make(chan ddResult, 1)
	go func() {
		res, err := e.run()
		ch <- ddResult{res, err}
	}()
	return func() ddResult {
		select {
		case r := <-ch:
			return r
		case <-time.After(90 * time.Second):
			e.t.Fatalf("DropTenantDrained did not return")
			return ddResult{}
		}
	}
}

// helperArrivals are the arrivals of route from the helper's keys.
func (e *ddEnv) helperArrivals(route string) []fwRequest {
	return e.fw.Arrivals(fwMatch{Route: route, Origin: fwOriginHelper})
}

// helperCount is the number of arrivals from the helper's keys.
func (e *ddEnv) helperCount() int {
	n := 0
	for _, r := range e.fw.Log() {
		if r.Origin == fwOriginHelper {
			n++
		}
	}
	return n
}

// drops are the helper's drop-drained arrivals.
func (e *ddEnv) drops() []fwRequest { return e.helperArrivals("drop-drained") }

// authCalls is the number of authorizing Checkpoint calls for route.
func (e *ddEnv) authCalls(route string) int {
	n := 0
	for _, c := range e.mem.log() {
		if c.Auth != nil && c.Auth.Route == route {
			n++
		}
	}
	return n
}

// dropAuths is the number of authorizing calls for drop-drained.
func (e *ddEnv) dropAuths() int { return e.authCalls(drainRouteDrop) }

// assertWire is asserted by every test: the helper sent nothing but drop-plan and drop-drained, no unguarded write,
// and every drop-drained, a resend included, carried X-Confirm equal to the tenant id, X-Audit-Loss: accepted, no
// X-Audit-Expect and no X-Tenant-Incarnation.
func (e *ddEnv) assertWire() {
	e.t.Helper()
	for _, r := range e.fw.Log() {
		if r.Origin != fwOriginHelper {
			continue
		}
		switch r.Route {
		case "drop-plan":
		case "drop-drained":
			if got := r.Header.Values("X-Confirm"); !slices.Equal(got, []string{e.tid}) {
				e.t.Errorf("drop-drained #%d: X-Confirm = %q, want [%s]", r.Seq, got, e.tid)
			}
			if got := r.Header.Values("X-Audit-Loss"); !slices.Equal(got, []string{"accepted"}) {
				e.t.Errorf("drop-drained #%d: X-Audit-Loss = %q, want [accepted]", r.Seq, got)
			}
			if got := r.Header.Values("X-Audit-Expect"); len(got) != 0 {
				e.t.Errorf("drop-drained #%d: X-Audit-Expect = %q, want none", r.Seq, got)
			}
			if got := r.Header.Values("X-Tenant-Incarnation"); len(got) != 0 {
				e.t.Errorf("drop-drained #%d: X-Tenant-Incarnation = %q, want none", r.Seq, got)
			}
		default:
			e.t.Errorf("the helper sent %s %s (route %q), which DropTenantDrained must never send", r.Method, r.Path, r.Route)
		}
	}
	if n := e.fw.UnguardedWrites(fwOriginHelper); n != 0 {
		e.t.Errorf("the helper sent %d unguarded write(s), want 0", n)
	}
}

// ddBody is one drained request's body.
type ddBody struct {
	NotAfter    string `json:"not_after"`
	Fence       *int64 `json:"fence"`
	Incarnation int64  `json:"incarnation"`
	HasFence    bool
}

func ddParseBody(t *testing.T, r fwRequest) ddBody {
	t.Helper()
	var b ddBody
	if err := json.Unmarshal(r.Body, &b); err != nil {
		t.Fatalf("decode drop-drained body %q: %v", r.Body, err)
	}
	var keys map[string]json.RawMessage
	_ = json.Unmarshal(r.Body, &keys)
	_, b.HasFence = keys["fence"]
	return b
}

// assertIdentical fails unless every arrival has the same body and the same X-Confirm and X-Audit-Loss as the first.
func (e *ddEnv) assertIdentical(rs []fwRequest) {
	e.t.Helper()
	for i := 1; i < len(rs); i++ {
		if string(rs[i].Body) != string(rs[0].Body) {
			e.t.Errorf("drop-drained #%d body %s differs from the first's %s", rs[i].Seq, rs[i].Body, rs[0].Body)
		}
		for _, h := range []string{"X-Confirm", "X-Audit-Loss"} {
			if !slices.Equal(rs[i].Header.Values(h), rs[0].Header.Values(h)) {
				e.t.Errorf("drop-drained #%d %s = %q differs from the first's %q", rs[i].Seq, h, rs[i].Header.Values(h), rs[0].Header.Values(h))
			}
		}
	}
}

// reuse is what an operator does to hand the id to a new incarnation: drop it, delete the tombstone, recreate it and
// suspend the new tenant. It returns the new incarnation (I2).
func (e *ddEnv) reuse() int64 {
	e.t.Helper()
	if st, b := e.fw.OpSuspendAndDrop(e.tid); st != http.StatusOK {
		e.t.Fatalf("operator drop: %d %s", st, b)
	}
	return e.recreate()
}

// recreate is reuse's second half, for a tenant that is already dropped.
func (e *ddEnv) recreate() int64 {
	e.t.Helper()
	if st, b := e.fw.OpDeleteTombstone(e.tid); st != http.StatusOK && st != http.StatusNoContent {
		e.t.Fatalf("operator delete tombstone: %d %s", st, b)
	}
	inc2 := e.fw.OpRecreate(e.tid)
	if st, b := e.fw.OpSuspend(e.tid); st != http.StatusOK {
		e.t.Fatalf("suspend I2: %d %s", st, b)
	}
	return inc2
}

// heads is what the fake's drop reply carries for incarnation inc.
func ddHeads(tid string, inc int64) *AuditHeads {
	a, d := fwAuditHeads(&fwTenant{id: tid, incarnation: inc})
	head := func(m map[string]any) *AuditChainHead {
		return &AuditChainHead{Seq: m["seq"].(int64), Hash: m["hash"].(string)}
	}
	return &AuditHeads{Audit: head(a), Domain: head(d)}
}

// ddAs is errors.As to a typed pointer, failing the test with the error when it is not one.
func ddAs[T error](t *testing.T, err error) T {
	t.Helper()
	var target T
	if !errors.As(err, &target) {
		t.Fatalf("error %v (%T) is not a %T", err, err, target)
	}
	return target
}
