package schedulecoverage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The admission routes and the gate over the reference controller, with fake databases: no
// SQL here, so these run unconditionally. The dual-dialect legs are in engine/ and cmd/cleat-worker/.

const (
	tWorker   = "worker-token"
	tOperator = "operator-token"
	tAdmA     = "admission-token-a"
	tAdmB     = "admission-token-b"
)

type admFixture struct {
	*lcFixture
	srv *Server
	ts  *httptest.Server
	gp  Permit // A's live permit
}

// newAdmFixture activates lineage A (alias "a") and leaves B (alias "b") unreconciled.
func newAdmFixture(t *testing.T) *admFixture {
	t.Helper()
	f := newLC(t)
	f.recoverController(f.A)
	gp := f.activate(f.A)
	srv := NewServer(f.ctl, tWorker, tOperator)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := srv.EnableAdmissions(ctx, map[uuid.UUID]string{f.A: tAdmA, f.B: tAdmB}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return &admFixture{lcFixture: f, srv: srv, ts: ts, gp: gp}
}

// post sends a raw body, so a malformed one and an unknown field can be sent.
func (f *admFixture) post(path, token, body string) (int, AdmissionResponse) {
	f.t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.ts.URL+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out AdmissionResponse
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (f *admFixture) admit(token, alias string) (int, AdmissionResponse) {
	f.t.Helper()
	return f.post(AdmissionsPath, token, `{"alias":"`+alias+`"}`)
}

func (f *admFixture) redeemBody(handle string, p PermitBody) string {
	b, _ := json.Marshal(AdmissionRequest{AdmissionID: handle, Permit: p})
	return string(b)
}

func (f *admFixture) inflight(l uuid.UUID) int {
	f.t.Helper()
	st, err := f.ctl.Status(l)
	if err != nil {
		f.t.Fatal(err)
	}
	return st.InFlight
}

func (f *admFixture) client(token string) *AdmissionClient {
	f.t.Helper()
	c, err := NewAdmissionClient(f.ts.URL, token)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

func TestAdmissionRoutesAuthenticateBeforeAnything(t *testing.T) {
	f := newAdmFixture(t)
	_, good := f.admit(tAdmA, "a")
	if good.AdmissionID == "" {
		t.Fatal("the control Admit failed: a 401 below would prove nothing")
	}
	unauthorized := AdmissionResponse{Status: "rejected", Code: "unauthorized", Reason: "unauthorized"}
	bodies := map[string]string{
		"a valid body":      `{"alias":"a"}`,
		"a malformed body":  `{"alias":`,
		"an unknown field":  `{"alias":"a","x":1}`,
		"an unknown handle": `{"admission_id":"` + strings.Repeat("0", 32) + `"}`,
	}
	for _, path := range []string{AdmissionsPath, RedeemPath, ReleasePath, AdmissionsPath + "/other"} {
		for who, token := range map[string]string{"absent": "", "worker": tWorker, "operator": tOperator, "unknown": "nope"} {
			for bn, body := range bodies {
				status, resp := f.post(path, token, body)
				if status != http.StatusUnauthorized || resp != unauthorized {
					t.Errorf("%s with a %s token and %s: got %d %+v, want the one identical 401", path, who, bn, status, resp)
				}
			}
		}
	}
	// The enrollment token opens no admission route, and an admission token opens no
	// enrollment route.
	if status, _ := f.post(AdmissionsPath, tWorker, `{"alias":"a"}`); status != http.StatusUnauthorized {
		t.Fatalf("the worker token admitted: %d", status)
	}
	if status, _ := f.post(EnrollPath, tAdmA, `{}`); status != http.StatusUnauthorized {
		t.Fatalf("an admission token reached the enrollment route: %d", status)
	}
	// With a valid token, an alias that is not the caller's lineage's answers the same 401:
	// unknown, another lineage's, and a long one.
	for name, alias := range map[string]string{"unknown": "zzz", "another lineage's": "b", "a clone's": "c", "over-long": strings.Repeat("x", 300)} {
		if status, resp := f.admit(tAdmA, alias); status != http.StatusUnauthorized || resp != unauthorized {
			t.Errorf("alias %s: got %d %+v, want the identical 401", name, status, resp)
		}
	}
	// B is a lineage with a token but not reconciled: its OWN alias answers a refusal, so
	// the 401 above was the alias check and not a missing registry entry.
	if status, resp := f.admit(tAdmB, "b"); status != http.StatusConflict || resp.Code != "not_reconciled" {
		t.Fatalf("an unreconciled lineage's own alias: %d %+v", status, resp)
	}
	// Authenticated but wrong method or path is not found/405, after authentication.
	if status, _ := f.post(AdmissionsPath+"/other", tAdmA, `{}`); status != http.StatusNotFound {
		t.Fatalf("an unknown admission path: %d", status)
	}
	req, _ := http.NewRequest(http.MethodGet, f.ts.URL+AdmissionsPath, nil)
	req.Header.Set("Authorization", "Bearer "+tAdmA)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %v %v", resp, err)
	}
}

func TestAnAdmissionHandleIsBoundToItsTupleAndLineage(t *testing.T) {
	f := newAdmFixture(t)
	f.recoverController(f.B)
	pb := f.activate(f.B)
	_, a := f.admit(tAdmA, "a")
	_, b := f.admit(tAdmB, "b")
	if a.AdmissionID == "" || b.AdmissionID == "" || a.AdmissionID == b.AdmissionID {
		t.Fatalf("handles: %q %q", a.AdmissionID, b.AdmissionID)
	}
	if len(a.AdmissionID) != 32 {
		t.Fatalf("a handle is %d characters, want 32 hex digits (128 bits)", len(a.AdmissionID))
	}
	if *a.Permit != *permitBody(f.gp) || *b.Permit != *permitBody(pb) {
		t.Fatalf("the grants do not carry their lineage's permit: %+v %+v", a.Permit, b.Permit)
	}
	stale := func(status int, resp AdmissionResponse, what string) {
		t.Helper()
		if status != http.StatusConflict || resp.Code != "stale_generation" {
			t.Fatalf("%s: got %d %+v, want 409 stale_generation", what, status, resp)
		}
	}
	// A handle nobody issued, another lineage's handle, and a handle with a tampered tuple
	// are indistinguishable.
	status, resp := f.post(RedeemPath, tAdmA, f.redeemBody(strings.Repeat("a", 32), *a.Permit))
	stale(status, resp, "a random handle")
	status, resp = f.post(RedeemPath, tAdmA, f.redeemBody(b.AdmissionID, *b.Permit))
	stale(status, resp, "B's handle with A's token")
	tampered := *a.Permit
	tampered.GenerationID = uuid.NewString()
	status, resp = f.post(RedeemPath, tAdmA, f.redeemBody(a.AdmissionID, tampered))
	stale(status, resp, "a tampered tuple")
	// None of that dropped anything: B's handle still redeems, A's handle still redeems.
	if status, _ := f.post(RedeemPath, tAdmB, f.redeemBody(b.AdmissionID, *b.Permit)); status != http.StatusOK {
		t.Fatalf("B's entry was damaged by A's refusals: %d", status)
	}
	// Release of a foreign handle is a 200 no-op that ends nothing.
	before := f.inflight(f.B)
	if status, _ := f.post(ReleasePath, tAdmA, `{"admission_id":"`+b.AdmissionID+`"}`); status != http.StatusOK {
		t.Fatalf("a foreign release: %d", status)
	}
	if f.inflight(f.B) != before {
		t.Fatal("A's token released B's admission")
	}
	if status, _ := f.post(RedeemPath, tAdmB, f.redeemBody(b.AdmissionID, *b.Permit)); status != http.StatusOK {
		t.Fatalf("B no longer redeems after A's foreign release: %d", status)
	}
	// An unknown handle's release is a 200 no-op, like a repeated one.
	for i := 0; i < 2; i++ {
		if status, _ := f.post(ReleasePath, tAdmA, `{"admission_id":"`+a.AdmissionID+`"}`); status != http.StatusOK {
			t.Fatalf("release %d: %d", i, status)
		}
	}
	if f.inflight(f.A) != 0 {
		t.Fatal("A's release left the admission in flight")
	}
	status, resp = f.post(RedeemPath, tAdmA, f.redeemBody(a.AdmissionID, *a.Permit))
	stale(status, resp, "a released handle")
}

func TestARefusedRedeemDropsTheHandle(t *testing.T) {
	f := newAdmFixture(t)
	_, a := f.admit(tAdmA, "a")
	if f.inflight(f.A) != 1 {
		t.Fatal("no admission in flight")
	}
	if err := f.ctl.BeginRevoke(f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	status, resp := f.post(RedeemPath, tAdmA, f.redeemBody(a.AdmissionID, *a.Permit))
	if status != http.StatusConflict || resp.Code != "stale_generation" {
		t.Fatalf("redeem during a revoke: %d %+v", status, resp)
	}
	// The refusal released the controller's admission with the handle: the revoke's drain
	// is not held by it, and the sticky Release that follows finds nothing to do.
	if n := f.inflight(f.A); n != 0 {
		t.Fatalf("a refused redeem left %d admissions in flight", n)
	}
	f.srv.adm.mu.Lock()
	left := len(f.srv.adm.handles)
	f.srv.adm.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d handles remain after a refused redeem", left)
	}
	drain, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := f.ctl.FinishRevoke(drain, f.ctx(), f.A); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 3*time.Second || drain.Err() != nil {
		t.Fatalf("the revoke waited out its drain deadline (%v)", time.Since(start))
	}
	if status, _ := f.post(ReleasePath, tAdmA, `{"admission_id":"`+a.AdmissionID+`"}`); status != http.StatusOK {
		t.Fatalf("the sticky release after the refusal: %d", status)
	}

	// A controller without a lifecycle cannot admit: 503, and nothing is held.
	reg := f.reg
	bare := NewController(reg, f.ledger, nil)
	srv := NewServer(bare, tWorker, "")
	if err := srv.EnableAdmissions(t.Context(), map[uuid.UUID]string{f.A: tAdmA}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	req, _ := http.NewRequest(http.MethodPost, ts.URL+AdmissionsPath, strings.NewReader(`{"alias":"a"}`))
	req.Header.Set("Authorization", "Bearer "+tAdmA)
	r, err := http.DefaultClient.Do(req)
	if err != nil || r.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("an unconfigured controller: %v %v", r, err)
	}
	r.Body.Close()
}

func TestAnExpiredAdmissionIsReleased(t *testing.T) {
	f := newAdmFixture(t)
	now := time.Now()
	var mu sync.Mutex
	f.srv.adm.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }

	_, gone := f.admit(tAdmA, "a")
	_, renewed := f.admit(tAdmA, "a")
	if f.inflight(f.A) != 2 {
		t.Fatal("two admissions expected")
	}
	advance(admissionLease - time.Second)
	// A successful redeem renews the lease.
	if status, _ := f.post(RedeemPath, tAdmA, f.redeemBody(renewed.AdmissionID, *renewed.Permit)); status != http.StatusOK {
		t.Fatalf("redeem: %d", status)
	}
	advance(2 * time.Second) // gone: 31 s old; renewed: 2 s since its renewal
	f.srv.adm.sweep(uuid.Nil)
	if n := f.inflight(f.A); n != 1 {
		t.Fatalf("after the sweep %d admissions are in flight, want 1 (the renewed one)", n)
	}
	status, resp := f.post(RedeemPath, tAdmA, f.redeemBody(gone.AdmissionID, *gone.Permit))
	if status != http.StatusConflict || resp.Code != "stale_generation" {
		t.Fatalf("an expired handle redeems: %d %+v", status, resp)
	}
	if status, _ := f.post(RedeemPath, tAdmA, f.redeemBody(renewed.AdmissionID, *renewed.Permit)); status != http.StatusOK {
		t.Fatalf("the renewed handle did not survive: %d", status)
	}
	// Admit sweeps its own lineage first, so an expired handle is released without a ticker.
	advance(admissionLease + time.Second)
	f.admit(tAdmA, "a")
	if n := f.inflight(f.A); n != 1 {
		t.Fatalf("Admit did not sweep: %d in flight, want only its own", n)
	}
	// An expired handle that is redeemed before any sweep is refused and released.
	_, late := f.admit(tAdmA, "a")
	advance(admissionLease + time.Second)
	before := f.inflight(f.A)
	if status, _ := f.post(RedeemPath, tAdmA, f.redeemBody(late.AdmissionID, *late.Permit)); status != http.StatusConflict {
		t.Fatalf("an expired handle redeemed before the sweep: %d", status)
	}
	if f.inflight(f.A) != before-1 {
		t.Fatal("the refused expired redeem did not release its admission")
	}
}

func TestOneLineageAtItsCapDoesNotRefuseAnother(t *testing.T) {
	f := newAdmFixture(t)
	f.recoverController(f.B)
	f.activate(f.B)
	f.srv.adm.maxPerLineage = 3
	for i := 0; i < 3; i++ {
		if status, resp := f.admit(tAdmA, "a"); status != http.StatusOK {
			t.Fatalf("admit %d: %d %+v", i, status, resp)
		}
	}
	if status, resp := f.admit(tAdmA, "a"); status != http.StatusServiceUnavailable || resp.Code != "busy" {
		t.Fatalf("at the cap: %d %+v", status, resp)
	}
	if f.inflight(f.A) != 3 {
		t.Fatalf("a refused admit left %d in flight, want 3", f.inflight(f.A))
	}
	if status, resp := f.admit(tAdmB, "b"); status != http.StatusOK {
		t.Fatalf("another lineage was refused by A's cap: %d %+v", status, resp)
	}
	// A release makes room again.
	_, r := f.admit(tAdmB, "b")
	f.post(ReleasePath, tAdmB, `{"admission_id":"`+r.AdmissionID+`"}`)
}

func TestAReleaseOnACancelledContextStillReleases(t *testing.T) {
	f := newAdmFixture(t)
	gate := NewGate(f.client(tAdmA), "a", func(context.Context, Permit) error { return nil })

	ctx, cancel := context.WithCancel(context.Background())
	e := gate.Acquire(ctx)
	if !e.Eligible() || f.inflight(f.A) != 1 {
		t.Fatalf("acquire: eligible=%v in flight=%d", e.Eligible(), f.inflight(f.A))
	}
	cancel()
	e.Release(ctx)
	if n := f.inflight(f.A); n != 0 {
		t.Fatalf("Eligibility.Release on a cancelled context left %d admissions", n)
	}

	// Acquire's own failure path: the read fails, the context is cancelled by then, and the
	// admission is still released.
	ctx2, cancel2 := context.WithCancel(context.Background())
	failing := NewGate(f.client(tAdmA), "a", func(context.Context, Permit) error { cancel2(); return errors.New("read failed") })
	e2 := failing.Acquire(ctx2)
	if e2.Eligible() || f.inflight(f.A) != 0 {
		t.Fatalf("a failed read: eligible=%v in flight=%d", e2.Eligible(), f.inflight(f.A))
	}
}

func TestEnableAdmissionsRefusesSharedOrReusedTokens(t *testing.T) {
	f := newLC(t)
	for name, tc := range map[string]struct {
		tokens map[uuid.UUID]string
		want   string
	}{
		"empty":          {map[uuid.UUID]string{f.A: ""}, "empty"},
		"the worker's":   {map[uuid.UUID]string{f.A: tWorker}, "worker token"},
		"the operator's": {map[uuid.UUID]string{f.A: tOperator}, "operator token"},
		"shared":         {map[uuid.UUID]string{f.A: "same", f.B: "same"}, "share"},
		"no lineage":     {map[uuid.UUID]string{uuid.New(): "x"}, "not in the registry"},
		"none":           {map[uuid.UUID]string{}, "no admission token"},
	} {
		srv := NewServer(f.ctl, tWorker, tOperator)
		err := srv.EnableAdmissions(t.Context(), tc.tokens)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, tc.want)
		}
		if err != nil && (strings.Contains(err.Error(), tWorker) || strings.Contains(err.Error(), "same")) {
			t.Errorf("%s: the refusal echoes a token: %v", name, err)
		}
		if srv.adm != nil {
			t.Errorf("%s: admissions were enabled despite the refusal", name)
		}
	}
	srv := NewServer(f.ctl, tWorker, "")
	if err := srv.EnableAdmissions(t.Context(), map[uuid.UUID]string{f.A: tAdmA}); err != nil {
		t.Fatal(err)
	}
	if err := srv.EnableAdmissions(t.Context(), map[uuid.UUID]string{f.B: tAdmB}); err == nil {
		t.Fatal("admissions were enabled twice")
	}
}

func TestTheAdmissionClientNeverEchoesItsTokenAndDoesNotRetry(t *testing.T) {
	var calls atomic.Int32
	var reply atomic.Value
	reply.Store(`{"status":"ok"}`)
	status := atomic.Int32{}
	status.Store(200)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(status.Load()))
		_, _ = w.Write([]byte(reply.Load().(string)))
	}))
	const secret = "very-secret-admission-token"
	c, err := NewAdmissionClient(ts.URL, secret)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	grant := AdmissionGrant{ID: "h", Permit: Permit{uuid.New(), uuid.New(), uuid.New(), uuid.New()}}

	// A 503 is one attempt: no retry, no backoff.
	status.Store(503)
	reply.Store(`{"status":"unavailable","code":"busy"}`)
	for name, call := range map[string]func() error{
		"Admit":   func() error { _, err := c.Admit(ctx, "a"); return err },
		"Redeem":  func() error { return c.Redeem(ctx, grant) },
		"Release": func() error { return c.Release(ctx, grant) },
	} {
		before := calls.Load()
		err := call()
		var ref *AdmissionRefusedError
		if !errors.As(err, &ref) || ref.Status != 503 || ref.Code != "busy" {
			t.Fatalf("%s: %v", name, err)
		}
		if calls.Load() != before+1 {
			t.Fatalf("%s made %d requests, want 1", name, calls.Load()-before)
		}
	}
	// Malformed 200s are refused: an empty handle, a non-UUID id, a zero id, no permit.
	status.Store(200)
	for name, body := range map[string]string{
		"no handle":  `{"status":"ok","permit":{"deployment_id":"` + uuid.NewString() + `"}}`,
		"no permit":  `{"status":"ok","admission_id":"h"}`,
		"a bad id":   `{"status":"ok","admission_id":"h","permit":{"deployment_id":"x","lineage_id":"x","destination_incarnation_id":"x","generation_id":"x"}}`,
		"a zero id":  `{"status":"ok","admission_id":"h","permit":{"deployment_id":"` + uuid.Nil.String() + `","lineage_id":"` + uuid.NewString() + `","destination_incarnation_id":"` + uuid.NewString() + `","generation_id":"` + uuid.NewString() + `"}}`,
		"not ok":     `{"status":"refused","admission_id":"h"}`,
		"not a json": `<html>`,
	} {
		reply.Store(body)
		if _, err := c.Admit(ctx, "a"); err == nil {
			t.Errorf("%s: a malformed admission answer was accepted", name)
		}
	}
	// A transport error names neither the URL nor the token.
	ts.Close()
	for _, err := range []error{func() error { _, err := c.Admit(ctx, "a"); return err }(), c.Redeem(ctx, grant), c.Release(ctx, grant)} {
		if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), ts.URL) || strings.Contains(err.Error(), "127.0.0.1") {
			t.Fatalf("transport error: %v", err)
		}
	}
	// URL rules: plaintext only to loopback, no userinfo, never an empty token.
	for _, bad := range []string{"http://example.com", "http://u:p@127.0.0.1:1", "ftp://127.0.0.1", "not a url"} {
		if _, err := NewAdmissionClient(bad, secret); err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "u:p") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, err := NewAdmissionClient("http://127.0.0.1:1", ""); err == nil {
		t.Error("an empty token was accepted")
	}
}

// fakeAdmitter records the calls of a gate and can fail each layer.
type fakeAdmitter struct {
	mu                       sync.Mutex
	admitErr, redeemErr      error
	admits, redeems, release int
	live                     int
}

func (a *fakeAdmitter) Admit(context.Context, string) (AdmissionGrant, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.admits++
	if a.admitErr != nil {
		return AdmissionGrant{}, a.admitErr
	}
	a.live++
	return AdmissionGrant{ID: "h", Permit: Permit{uuid.New(), uuid.New(), uuid.New(), uuid.New()}}, nil
}

func (a *fakeAdmitter) Redeem(context.Context, AdmissionGrant) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.redeems++
	return a.redeemErr
}

func (a *fakeAdmitter) Release(ctx context.Context, _ AdmissionGrant) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	a.release++
	a.live--
	return nil
}

func TestTheGateWithholdsWhenEitherLayerRefuses(t *testing.T) {
	ok := func(context.Context, Permit) error { return nil }
	fail := errors.New("evidence unreadable")

	// The positive control: both layers agree. A helper that could not report eligible would
	// make every refusal below meaningless, so an always-failing read must fail it.
	positive := func(t *testing.T, g *Gate) *Eligibility {
		t.Helper()
		e := g.Acquire(t.Context())
		if !e.Eligible() || !e.Recheck(t.Context()) {
			t.Fatalf("the positive control is not eligible: %s", e.Reason())
		}
		return e
	}
	a := &fakeAdmitter{}
	e := positive(t, NewGate(a, "x", ok))
	if _, has := e.Permit(); !has || e.Reason() != "" {
		t.Fatal("an eligible request has no permit or carries a reason")
	}
	e.Release(t.Context())
	e.Release(t.Context()) // idempotent
	if a.release != 1 || a.live != 0 || e.Eligible() {
		t.Fatalf("release: %d calls, %d live, eligible=%v", a.release, a.live, e.Eligible())
	}
	if e.Recheck(t.Context()) {
		t.Fatal("a released request rechecked true")
	}

	// An always-failing read fails the positive control.
	if e := NewGate(&fakeAdmitter{}, "x", func(context.Context, Permit) error { return fail }).Acquire(t.Context()); e.Eligible() {
		t.Fatal("an always-failing read produced an eligible request: the positive helper cannot go red")
	}

	// The controller refuses to admit: ineligible, the read never runs.
	reads := 0
	refuses := &fakeAdmitter{admitErr: &AdmissionRefusedError{Status: 401}}
	if e := NewGate(refuses, "x", func(context.Context, Permit) error { reads++; return nil }).Acquire(t.Context()); e.Eligible() || reads != 0 || !strings.Contains(e.Reason(), "no admission") {
		t.Fatalf("refused admit: eligible=%v reads=%d %q", e.Eligible(), reads, e.Reason())
	}
	// The read fails after admission: ineligible, and the admission is released.
	a = &fakeAdmitter{}
	if e := NewGate(a, "x", func(context.Context, Permit) error { return fail }).Acquire(t.Context()); e.Eligible() || a.live != 0 || a.release != 1 {
		t.Fatalf("failed read: eligible=%v live=%d released=%d", e.Eligible(), a.live, a.release)
	}
	// A later failure of either layer is final: sticky, released, and never revived.
	for name, mutate := range map[string]func(a *fakeAdmitter, fail *bool){
		"the controller stops redeeming": func(a *fakeAdmitter, _ *bool) {
			a.redeemErr = &AdmissionRefusedError{Status: 409, Code: "stale_generation"}
		},
		"the database stops matching": func(_ *fakeAdmitter, f *bool) { *f = true },
	} {
		a, failing := &fakeAdmitter{}, false
		e := positive(t, NewGate(a, "x", func(context.Context, Permit) error {
			if failing {
				return fail
			}
			return nil
		}))
		mutate(a, &failing)
		if e.Recheck(t.Context()) || e.Eligible() || a.live != 0 {
			t.Fatalf("%s: eligible=%v live=%d", name, e.Eligible(), a.live)
		}
		a.redeemErr, failing = nil, false
		if e.Recheck(t.Context()) {
			t.Fatalf("%s: a request that failed once became eligible again", name)
		}
		if _, has := e.Permit(); has || e.Reason() == "" {
			t.Fatalf("%s: permit exposed or no reason", name)
		}
	}

	// No gate, and a withheld gate, are ineligible with their own reasons and call nothing.
	var none *Gate
	if e := none.Acquire(t.Context()); e.Eligible() || e.Reason() != ReasonNotRegistryAware || e.Recheck(t.Context()) {
		t.Fatalf("nil gate: %+v", e)
	}
	w := WithheldGate("a sharded or split topology cannot hold positive coverage (r4)")
	if e := w.Acquire(t.Context()); e.Eligible() || !strings.Contains(e.Reason(), "r4") || e.Recheck(t.Context()) {
		t.Fatalf("withheld gate: %+v", e)
	}
	none.Acquire(t.Context()).Release(t.Context()) // releasing a never-admitted request is a no-op
	w.Acquire(t.Context()).Release(t.Context())
}

func TestTheRegistryReadsAdmissionTokenEnv(t *testing.T) {
	line := func(extra string) []byte {
		return []byte(`{"engine_targets":[{"aliases":["a"],"lineage_id":"` + uuid.NewString() + `","destination_id":"` + uuid.NewString() +
			`","dialect":"postgres","mark_writer_dsn_env":"W"` + extra + `}]}`)
	}
	reg, err := parseRegistry(line(`,"admission_token_env":"ADM_A"`))
	if err != nil || reg.Engines[0].AdmissionTokenEnv != "ADM_A" {
		t.Fatalf("%v %+v", err, reg)
	}
	reg, err = parseRegistry(line(""))
	if err != nil || reg.Engines[0].AdmissionTokenEnv != "" {
		t.Fatalf("optional: %v %+v", err, reg)
	}
	var buf bytes.Buffer
	buf.Write(line(`,"admission_token":"x"`))
	if _, err := parseRegistry(buf.Bytes()); err == nil {
		t.Fatal("a registry field that would hold the credential itself was accepted")
	}
}
