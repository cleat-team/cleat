package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
)

// cleat#3552 S5c-2b: the HTTP mapping of the three drained tenant routes, over the real chain with fakes. The
// store's own behaviour (the order of the checks, the locks) is auth's tests'; what is pinned here is what the
// handlers do with each answer, and that EVERY reply of the three carries `"guarded": true`, because a reply
// without it is how a caller learns the worker has no such route.

const drainedTenantID = "aaaaaaaa-0000-4000-8000-000000000001"

// drainedFake is the fake provisioner plus the two methods the routes assert.
type drainedFake struct {
	*fakeProvisioner
	suspendCalls, resumeCalls int
	gotSuspend                auth.DrainedSuspendRequest
	gotResumeTenant           uuid.UUID
	gotResumeInc              int64
	fence                     auth.TenantFence
	suspendErr, resumeErr     error
}

func (d *drainedFake) SuspendDrained(_ context.Context, req auth.DrainedSuspendRequest) (auth.TenantFence, error) {
	d.suspendCalls++
	d.gotSuspend = req
	return d.fence, d.suspendErr
}

func (d *drainedFake) ResumeDrained(_ context.Context, id uuid.UUID, inc int64) (auth.TenantFence, error) {
	d.resumeCalls++
	d.gotResumeTenant, d.gotResumeInc = id, inc
	return d.fence, d.resumeErr
}

// storeCalls counts every call the routes can make into the provisioner, the plain suspend pair and the drop
// included.
func (d *drainedFake) storeCalls() int {
	return d.suspendCalls + d.resumeCalls + d.dropCalls + d.anySuspendCalls + d.creatorSuspendCalls
}

func newDrainedFake() *drainedFake {
	return &drainedFake{fakeProvisioner: &fakeProvisioner{}, fence: auth.TenantFence{DrainFence: 41, Incarnation: 7}}
}

func drainedDo(f chainFixture, method, tail, key, body string, header ...string) *httptest.ResponseRecorder {
	return drainedDoOn(f, method, drainedTenantID, tail, key, body, header...)
}

// drainedDoTo is a POST to the named tenant's tail.
func drainedDoTo(f chainFixture, id uuid.UUID, tail, key, body string, header ...string) *httptest.ResponseRecorder {
	return drainedDoOn(f, http.MethodPost, id.String(), tail, key, body, header...)
}

func drainedDoOn(f chainFixture, method, tenant, tail, key, body string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/admin/tenants/"+tenant+"/"+tail, strings.NewReader(body))
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, req)
	return w
}

// dropDrainedHeaders is what a well-formed drop-drained carries beside its body.
var dropDrainedHeaders = []string{"X-Confirm", drainedTenantID, "X-Audit-Loss", "accepted"}

func drainedBody(notAfter time.Time, fence *int64, incarnation int64) string {
	m := map[string]any{"not_after": notAfter.UTC().Format(time.RFC3339), "incarnation": incarnation}
	if fence != nil {
		m["fence"] = *fence
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func drainedObject(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("the body is not a JSON object: %v\n%s", err, w.Body.String())
	}
	return out
}

func TestEveryReplyOfTheDrainedRoutesIsGuarded(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	good := drainedBody(soon, i64p(41), 7)
	type step struct {
		name   string
		tail   string
		method string
		body   string
		header []string
		key    func(chainFixture) string
		setup  func(*drainedFake)
		want   int
		detail string
		extra  func(t *testing.T, got map[string]any)
	}
	admin := func(f chainFixture) string { return f.adminKey }
	provision := func(f chainFixture) string { return f.provisionKey }
	refusals := []struct {
		name   string
		err    error
		detail string
	}{
		{"request_expired", auth.ErrRequestExpired, "request_expired"},
		{"fence_required", auth.ErrFenceRequired, "fence_required"},
		{"fence_moved", auth.ErrFenceMoved, "fence_moved"},
		{"incarnation_moved", &auth.IncarnationMovedError{Requested: 7}, "incarnation_moved"},
		{"not_suspended", &auth.DropRefusedError{Reason: auth.DropRefusedNotSuspended}, "not_suspended"},
	}
	var steps []step
	for _, r := range refusals {
		r := r
		steps = append(steps,
			step{name: "suspend-drained " + r.name, tail: "suspend-drained", method: http.MethodPost, body: good, key: admin,
				setup: func(d *drainedFake) { d.suspendErr = r.err }, want: 409, detail: r.detail},
			step{name: "drop-drained " + r.name, tail: "drop-drained", method: http.MethodPost, body: good, key: admin, header: dropDrainedHeaders,
				setup: func(d *drainedFake) { d.dropErr = r.err }, want: 409, detail: r.detail},
			step{name: "resume-drained " + r.name, tail: "resume-drained", method: http.MethodPost, body: `{"incarnation":7}`, key: admin,
				setup: func(d *drainedFake) { d.resumeErr = r.err }, want: 409, detail: r.detail},
		)
	}
	unsettled := &auth.DropRefusedError{Reason: auth.DropRefusedUnsettledRuns, Unsettled: 3}
	steps = append(steps,
		step{name: "suspend-drained unsettled_runs carries the count", tail: "suspend-drained", method: http.MethodPost, body: good, key: admin,
			setup: func(d *drainedFake) { d.suspendErr = unsettled }, want: 409, detail: "unsettled_runs",
			extra: func(t *testing.T, got map[string]any) {
				if got["unsettled"] != float64(3) {
					t.Errorf("unsettled = %v, want 3", got["unsettled"])
				}
			}},
		step{name: "drop-drained unsettled_runs carries the count", tail: "drop-drained", method: http.MethodPost, body: good, key: admin, header: dropDrainedHeaders,
			setup: func(d *drainedFake) { d.dropErr = unsettled }, want: 409, detail: "unsettled_runs",
			extra: func(t *testing.T, got map[string]any) {
				if got["unsettled"] != float64(3) {
					t.Errorf("unsettled = %v, want 3", got["unsettled"])
				}
			}},
		step{name: "suspend-drained 404 is /suspend's body", tail: "suspend-drained", method: http.MethodPost, body: good, key: admin,
			setup: func(d *drainedFake) { d.suspendErr = auth.ErrTenantNotFound }, want: 404,
			extra: func(t *testing.T, got map[string]any) {
				if _, has := got["detail"]; has || got["error"] != "not found" {
					t.Errorf("404 body = %v, want {error: not found, guarded: true}", got)
				}
			}},
		step{name: "resume-drained 404 is /suspend's body", tail: "resume-drained", method: http.MethodPost, body: `{"incarnation":7}`, key: admin,
			setup: func(d *drainedFake) { d.resumeErr = auth.ErrTenantNotFound }, want: 404},
		step{name: "drop-drained 404 is drop-checked's body", tail: "drop-drained", method: http.MethodPost, body: good, key: admin, header: dropDrainedHeaders,
			setup: func(d *drainedFake) { d.dropErr = auth.ErrTenantNotFound }, want: 404,
			extra: func(t *testing.T, got map[string]any) {
				if got["reason"] != "tenant_not_found" || got["error"] != "not found" {
					t.Errorf("404 body = %v, want drop-checked's {error, reason: tenant_not_found}", got)
				}
			}},
		step{name: "suspend-drained 500 does not leak the error", tail: "suspend-drained", method: http.MethodPost, body: good, key: admin,
			setup: func(d *drainedFake) { d.suspendErr = errors.New("pq: relation secret_table") }, want: 500,
			extra: func(t *testing.T, got map[string]any) {
				if strings.Contains(got["error"].(string), "secret_table") {
					t.Errorf("the 500 body leaks the database error: %v", got)
				}
			}},
		step{name: "suspend-drained 200", tail: "suspend-drained", method: http.MethodPost, body: good, key: admin, want: 200,
			extra: func(t *testing.T, got map[string]any) {
				if got["tenant_id"] != drainedTenantID || got["suspended"] != true || got["fence"] != float64(41) || got["incarnation"] != float64(7) {
					t.Errorf("200 body = %v", got)
				}
			}},
		step{name: "suspend-drained 200 for a provision key", tail: "suspend-drained", method: http.MethodPost, body: good, key: provision, want: 200},
		step{name: "drop-drained 200", tail: "drop-drained", method: http.MethodPost, body: good, key: admin, header: dropDrainedHeaders, want: 200,
			extra: func(t *testing.T, got map[string]any) {
				if got["dropped"] != true || got["tenant_id"] != drainedTenantID {
					t.Errorf("200 body = %v", got)
				}
			}},
		step{name: "resume-drained 200", tail: "resume-drained", method: http.MethodPost, body: `{"incarnation":7}`, key: admin, want: 200,
			extra: func(t *testing.T, got map[string]any) {
				if got["suspended"] != false || got["fence"] != float64(41) {
					t.Errorf("200 body = %v", got)
				}
			}},
	)
	for _, tail := range []string{"suspend-drained", "drop-drained", "resume-drained"} {
		steps = append(steps,
			step{name: tail + " GET is a guarded 405", tail: tail, method: http.MethodGet, key: admin, want: 405},
			step{name: tail + " DELETE is a guarded 405", tail: tail, method: http.MethodDelete, key: admin, want: 405})
	}
	for _, s := range steps {
		t.Run(s.name, func(t *testing.T) {
			f := buildChain(t, false)
			d := newDrainedFake()
			if s.setup != nil {
				s.setup(d)
			}
			f.api.provisioner = d
			w := drainedDo(f, s.method, s.tail, s.key(f), s.body, s.header...)
			if w.Code != s.want {
				t.Fatalf("status = %d, want %d: %s", w.Code, s.want, w.Body.String())
			}
			got := drainedObject(t, w)
			if got["guarded"] != true {
				t.Fatalf("the reply carries no `guarded: true`: %s", w.Body.String())
			}
			if s.detail != "" && got["detail"] != s.detail {
				t.Errorf("detail = %v, want %q: %s", got["detail"], s.detail, w.Body.String())
			}
			if s.extra != nil {
				s.extra(t, got)
			}
			if s.method != http.MethodPost && d.storeCalls() != 0 {
				t.Errorf("a %s reached the store %d time(s)", s.method, d.storeCalls())
			}
		})
	}
}

func i64p(v int64) *int64 { return &v }

// What the handlers pass to the store: the principal's limit, the parsed body, and the fence's absence.
func TestTheDrainedRoutesPassTheirBodyAndPrincipalToTheStore(t *testing.T) {
	f := buildChain(t, false)
	d := newDrainedFake()
	f.api.provisioner = d
	notAfter := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

	// A provision key is limited to its principal's tenants; an admin key is not.
	if w := drainedDo(f, http.MethodPost, "suspend-drained", f.provisionKey, drainedBody(notAfter, i64p(41), 7)); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if got := d.gotSuspend; got.OnlyCreator != "clew-service" || got.TenantID.String() != drainedTenantID || !got.NotAfter.Equal(notAfter) ||
		got.Fence == nil || *got.Fence != 41 || got.Incarnation != 7 {
		t.Fatalf("a provision key's request reached the store as %+v", got)
	}
	if w := drainedDo(f, http.MethodPost, "suspend-drained", f.adminKey, drainedBody(notAfter, nil, 7)); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if got := d.gotSuspend; got.OnlyCreator != "" || got.Fence != nil {
		t.Fatalf("an admin key's fenceless request reached the store as %+v; want no limit and a nil fence", got)
	}
	// `"fence": null` is an absent fence, not a zero one.
	if w := drainedDo(f, http.MethodPost, "suspend-drained", f.adminKey, `{"not_after":"2030-01-02T03:04:05Z","fence":null,"incarnation":7}`); w.Code != 200 || d.gotSuspend.Fence != nil {
		t.Fatalf("fence:null = %d, fence %v", w.Code, d.gotSuspend.Fence)
	}

	// drop-drained: the same limits, and the drain request's three fields on the DropRequest.
	if w := drainedDo(f, http.MethodPost, "drop-drained", f.provisionKey, drainedBody(notAfter, i64p(41), 7), dropDrainedHeaders...); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	dr := d.gotDrop
	if dr.OnlyCreator != "clew-service" || dr.NotAfter == nil || !dr.NotAfter.Equal(notAfter) || dr.Fence == nil || *dr.Fence != 41 ||
		dr.Incarnation == nil || *dr.Incarnation != 7 || dr.AuditExpectation != nil || dr.TenantID.String() != drainedTenantID {
		t.Fatalf("drop-drained reached the store as %+v", dr)
	}

	// resume-drained is admin-only, and carries the incarnation.
	if w := drainedDo(f, http.MethodPost, "resume-drained", f.adminKey, `{"incarnation":9}`); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	if d.gotResumeInc != 9 || d.gotResumeTenant.String() != drainedTenantID {
		t.Fatalf("resume-drained reached the store as %s, %d", d.gotResumeTenant, d.gotResumeInc)
	}
	// The audit row lands on the tenant for suspend-drained and resume-drained, and for NO tenant for the drop.
	for _, tc := range []struct {
		tail, body string
		header     []string
		want       bool
	}{
		{"suspend-drained", drainedBody(notAfter, i64p(41), 7), nil, true},
		{"resume-drained", `{"incarnation":7}`, nil, true},
		{"drop-drained", drainedBody(notAfter, i64p(41), 7), dropDrainedHeaders, false},
	} {
		g := buildChainAround(t, false, slotAround)
		g.api.provisioner = newDrainedFake()
		if w := drainedDo(g, http.MethodPost, tc.tail, g.adminKey, tc.body, tc.header...); w.Code != 200 {
			t.Fatalf("%s = %d %s", tc.tail, w.Code, w.Body.String())
		}
		if g.noted.set != tc.want {
			t.Errorf("%s: audit target set = %v, want %v", tc.tail, g.noted.set, tc.want)
		}
	}
}

// (n) The strict decode, on each route: a field the route does not know is a 400, nothing is written, and the
// store is not reached.
func TestTheDrainedRoutesDecodeStrictly(t *testing.T) {
	soon := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	bodies := map[string][]string{
		"suspend-drained": {
			`{"not_after":"` + soon + `","incarnation":7,"x":1}`,
			`{"not_after":"` + soon + `","incarnation":7} {"a":1}`,
			`{"not_after":"` + soon + `","incarnation":7}}`,
			`{"incarnation":7}`,                               // no not_after
			`{"not_after":"yesterday","incarnation":7}`,       // not RFC 3339
			`{"not_after":"` + soon + `"}`,                    // no incarnation
			`{"not_after":"` + soon + `","incarnation":0}`,    // not positive
			`{"not_after":"` + soon + `","incarnation":-1}`,   // not positive
			`{"not_after":"` + soon + `","incarnation":null}`, // null is absent
			`{"not_after":"` + soon + `","incarnation":"7"}`,  // a string is not a number
			`{"not_after":"` + soon + `","incarnation":7.5}`,  // nor is a fraction
			`{"not_after":"` + soon + `","incarnation":7,"fence":"x"}`,
			``, `[]`, `null`, `7`,
		},
		"drop-drained": {
			`{"not_after":"` + soon + `","incarnation":7,"x":1}`,
			`{"not_after":"` + soon + `","incarnation":7,"fence":1,"fence":2,"extra":true}`,
			`{"incarnation":7}`,
			`{"not_after":"` + soon + `"}`,
			``,
		},
		"resume-drained": {
			`{"incarnation":7,"x":1}`,
			`{"incarnation":7,"fence":3}`, // a fence is not a resume-drained field
			`{"incarnation":7,"not_after":"` + soon + `"}`,
			`{}`, `{"incarnation":0}`, `{"incarnation":null}`, ``,
		},
	}
	for tail, list := range bodies {
		for _, body := range list {
			t.Run(tail+" "+body, func(t *testing.T) {
				f := buildChain(t, false)
				d := newDrainedFake()
				f.api.provisioner = d
				var header []string
				if tail == "drop-drained" {
					header = dropDrainedHeaders
				}
				w := drainedDo(f, http.MethodPost, tail, f.adminKey, body, header...)
				if w.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400: %s", w.Code, w.Body.String())
				}
				if drainedObject(t, w)["guarded"] != true {
					t.Errorf("the 400 carries no `guarded`: %s", w.Body.String())
				}
				if d.storeCalls() != 0 {
					t.Errorf("a refused body reached the store %d time(s)", d.storeCalls())
				}
			})
		}
	}
	t.Run("a body over the limit is a guarded 413", func(t *testing.T) {
		f := buildChain(t, false)
		d := newDrainedFake()
		f.api.provisioner = d
		big := `{"incarnation":7,"x":"` + strings.Repeat("a", drainedBodyLimit) + `"}`
		w := drainedDo(f, http.MethodPost, "resume-drained", f.adminKey, big)
		if w.Code != http.StatusRequestEntityTooLarge || drainedObject(t, w)["guarded"] != true || d.storeCalls() != 0 {
			t.Fatalf("status = %d, calls %d: %s", w.Code, d.storeCalls(), w.Body.String())
		}
		if strings.Contains(w.Body.String(), "recovery") {
			t.Errorf("the 413 names the recovery-key endpoint: %s", w.Body.String())
		}
	})
}

// drop-drained's own prelude: X-Confirm, the audit disposition, and no incarnation header.
func TestDropDrainedRefusesAMalformedPreludeBeforeTheStore(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	body := drainedBody(soon, i64p(41), 7)
	for name, header := range map[string][]string{
		"no X-Confirm":                   {"X-Audit-Loss", "accepted"},
		"another tenant in X-Confirm":    {"X-Confirm", "bbbbbbbb-0000-4000-8000-000000000001", "X-Audit-Loss", "accepted"},
		"no audit disposition":           {"X-Confirm", drainedTenantID},
		"a bad X-Audit-Loss value":       {"X-Confirm", drainedTenantID, "X-Audit-Loss", "yes"},
		"both audit dispositions":        {"X-Confirm", drainedTenantID, "X-Audit-Loss", "accepted", "X-Audit-Expect", "e30"},
		"an X-Tenant-Incarnation header": {"X-Confirm", drainedTenantID, "X-Audit-Loss", "accepted", "X-Tenant-Incarnation", "7"},
		"an undecodable X-Audit-Expect":  {"X-Confirm", drainedTenantID, "X-Audit-Expect", "!!"},
	} {
		t.Run(name, func(t *testing.T) {
			f := buildChain(t, false)
			d := newDrainedFake()
			f.api.provisioner = d
			w := drainedDo(f, http.MethodPost, "drop-drained", f.adminKey, body, header...)
			if w.Code != http.StatusBadRequest || drainedObject(t, w)["guarded"] != true || d.storeCalls() != 0 {
				t.Fatalf("status = %d, store calls %d: %s", w.Code, d.storeCalls(), w.Body.String())
			}
		})
	}
	t.Run("the audit disposition is the one asked for", func(t *testing.T) {
		f := buildChain(t, false)
		d := newDrainedFake()
		f.api.provisioner = d
		if w := drainedDo(f, http.MethodPost, "drop-drained", f.adminKey, body, dropDrainedHeaders...); w.Code != 200 {
			t.Fatal(w.Body.String())
		}
		if d.gotDrop.AuditExpectation != nil {
			t.Fatalf("X-Audit-Loss: accepted reached the store as an expectation %+v", d.gotDrop.AuditExpectation)
		}
	})
}

// MySQL and a sharded worker have no provisioner (D41), and a provisioner without the two methods cannot be
// trusted with NotAfter and Fence: both answer 501, guarded, on all three routes and with the store untouched.
func TestTheDrainedRoutesAreNotImplementedWithoutAGuardedStore(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	for name, install := range map[string]func(*apiServer) *fakeProvisioner{
		"no provisioner (MySQL, sharded)": func(a *apiServer) *fakeProvisioner { a.provisioner = nil; return nil },
		"a provisioner without the guarded methods": func(a *apiServer) *fakeProvisioner {
			p := &fakeProvisioner{}
			a.provisioner = p
			return p
		},
	} {
		for _, tail := range []string{"suspend-drained", "drop-drained", "resume-drained"} {
			t.Run(name+" "+tail, func(t *testing.T) {
				f := buildChain(t, false)
				p := install(f.api)
				body := drainedBody(soon, i64p(41), 7)
				if tail == "resume-drained" {
					body = `{"incarnation":7}`
				}
				var header []string
				if tail == "drop-drained" {
					header = dropDrainedHeaders
				}
				w := drainedDo(f, http.MethodPost, tail, f.adminKey, body, header...)
				if w.Code != http.StatusNotImplemented || drainedObject(t, w)["guarded"] != true {
					t.Fatalf("status = %d: %s", w.Code, w.Body.String())
				}
				if p != nil && p.dropCalls+p.anySuspendCalls+p.creatorSuspendCalls != 0 {
					t.Errorf("a 501 still reached the store: %+v", p)
				}
			})
		}
	}
}

// resume-drained is admin-only twice: the scope gate does not admit a provision key, and the handler refuses
// one again, so a change to the gate cannot make it a provisioner's.
func TestResumeDrainedIsAdminOnly(t *testing.T) {
	f := buildChain(t, false)
	d := newDrainedFake()
	f.api.provisioner = d
	w := drainedDo(f, http.MethodPost, "resume-drained", f.provisionKey, `{"incarnation":7}`)
	if w.Code != http.StatusForbidden || d.storeCalls() != 0 {
		t.Fatalf("a provision key's resume-drained = %d (store calls %d): %s", w.Code, d.storeCalls(), w.Body.String())
	}
	if _, has := drainedObject(t, w)["guarded"]; has {
		t.Errorf("the scope gate's 403 carries `guarded`: it is written before the handler and must not: %s", w.Body.String())
	}
	// The handler's own refusal, reached directly with a provision operator and no gate in front.
	req := httptest.NewRequest(http.MethodPost, "/api/admin/tenants/"+drainedTenantID+"/resume-drained", strings.NewReader(`{"incarnation":7}`))
	req = req.WithContext(auth.WithOperator(req.Context(), auth.Operator{KeyID: "1c1b7f3e-5f43-4a8e-bf3a-0d6a1a2b3c4d", Scopes: auth.ScopeProvision, Principal: "clew-service"}))
	rec := httptest.NewRecorder()
	f.api.handleResumeDrained(rec, req, drainedTenantID)
	if rec.Code != http.StatusForbidden || drainedObject(t, rec)["guarded"] != true || d.storeCalls() != 0 {
		t.Fatalf("the handler's refusal of a provision operator = %d (store calls %d): %s", rec.Code, d.storeCalls(), rec.Body.String())
	}
}

// (g2) The scope gate through the full chain: a provision key reaches suspend-drained and drop-drained, and not
// the rest; an admin key reaches all three.
func TestTheScopeGateAdmitsTheDrainedPairToAProvisionKeyAndNotResumeDrained(t *testing.T) {
	soon := time.Now().Add(time.Hour)
	body := drainedBody(soon, i64p(41), 7)
	for _, tc := range []struct {
		tail, key, method string
		want              int
		reaches           bool
	}{
		{"suspend-drained", "provision", http.MethodPost, 200, true},
		{"drop-drained", "provision", http.MethodPost, 200, true},
		{"resume-drained", "provision", http.MethodPost, 403, false},
		{"suspend-drained", "provision", http.MethodGet, 403, false},
		{"drop-drained", "provision", http.MethodGet, 403, false},
		{"resume-drained", "provision", http.MethodGet, 403, false},
		{"suspend-drained", "admin", http.MethodPost, 200, true},
		{"drop-drained", "admin", http.MethodPost, 200, true},
		{"resume-drained", "admin", http.MethodPost, 200, true},
	} {
		t.Run(tc.key+" "+tc.method+" "+tc.tail, func(t *testing.T) {
			f := buildChain(t, false)
			d := newDrainedFake()
			f.api.provisioner = d
			key := f.adminKey
			if tc.key == "provision" {
				key = f.provisionKey
			}
			b := body
			if tc.tail == "resume-drained" {
				b = `{"incarnation":7}`
			}
			w := drainedDo(f, tc.method, tc.tail, key, b, dropDrainedHeaders...)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.want, w.Body.String())
			}
			if reached := d.storeCalls() > 0; reached != tc.reaches {
				t.Fatalf("reached the store = %v, want %v", reached, tc.reaches)
			}
		})
	}
}

// (j) A worker built from the table WITHOUT the three tails: the tenant-tail miss, which carries no `guarded`,
// reaches no store, and writes nothing. The old gate's half of this (a provision key's POST is the gate's 403
// before any handler) is measured on an origin/develop worktree, not here.
func TestAWorkerWithoutTheDrainedTailsAnswersTheTenantTailMiss(t *testing.T) {
	current := adminTenantsSubtreeRoute.ops
	old := slices.DeleteFunc(slices.Clone(current), func(op *apiOperation) bool {
		return strings.HasSuffix(op.template, "/suspend-drained") || strings.HasSuffix(op.template, "/drop-drained") || strings.HasSuffix(op.template, "/resume-drained")
	})
	if len(current)-len(old) != 3 {
		t.Fatalf("UNMEASURED: the old table is %d operations short of the current one, want exactly 3", len(current)-len(old))
	}
	adminTenantsSubtreeRoute.ops = old
	defer func() { adminTenantsSubtreeRoute.ops = current }()

	soon := time.Now().Add(time.Hour)
	for _, tail := range []string{"suspend-drained", "drop-drained", "resume-drained"} {
		t.Run(tail, func(t *testing.T) {
			f := buildChain(t, false)
			d := newDrainedFake()
			f.api.provisioner = d
			body := drainedBody(soon, i64p(41), 7)
			if tail == "resume-drained" {
				body = `{"incarnation":7}`
			}
			w := drainedDo(f, http.MethodPost, tail, f.adminKey, body, dropDrainedHeaders...)
			if w.Code != http.StatusNotFound || w.Body.String() != "{\"error\":\"not found\"}\n" {
				t.Fatalf("the old worker answered %d %q, want 404 {\"error\":\"not found\"}", w.Code, w.Body.String())
			}
			if d.storeCalls() != 0 {
				t.Fatalf("the tail miss reached the store %d time(s)", d.storeCalls())
			}
		})
	}
}

// recovery-key's incarnation (o5), at the handler: passed through, refused with its own 409, not recorded on
// the tenant's audit chain, and a non-positive one is a 400.
func TestRecoveryKeyPassesItsIncarnationAndRefusesAMovedOne(t *testing.T) {
	run := func(t *testing.T, body string, err error) (*httptest.ResponseRecorder, *recoveryProvisioner, chainFixture) {
		t.Helper()
		f := buildChainAround(t, false, slotAround)
		rp := &recoveryProvisioner{fakeProvisioner: &fakeProvisioner{}, err: err, key: auth.RecoveryKey{
			KeyID: uuid.MustParse("cccccccc-0000-4000-8000-0000000000aa"), Secret: recoverySecret, ValidFor: auth.ProvisionalKeyTTL}}
		f.api.provisioner = rp
		return drainedDo(f, http.MethodPost, "recovery-key", f.adminKey, body, "X-Confirm", drainedTenantID), rp, f
	}
	t.Run("the field is passed through", func(t *testing.T) {
		w, rp, _ := run(t, `{"reason":"operator recovered it","incarnation":7}`, nil)
		if w.Code != http.StatusCreated || rp.gotInc == nil || *rp.gotInc != 7 {
			t.Fatalf("status %d, incarnation passed %v: %s", w.Code, rp.gotInc, w.Body.String())
		}
	})
	t.Run("absent is nil: today's behaviour", func(t *testing.T) {
		w, rp, _ := run(t, `{"reason":"operator recovered it"}`, nil)
		if w.Code != http.StatusCreated || rp.gotInc != nil {
			t.Fatalf("status %d, incarnation passed %v: %s", w.Code, rp.gotInc, w.Body.String())
		}
	})
	t.Run("a moved incarnation is a 409, mints nothing, and is not audited on the tenant's chain", func(t *testing.T) {
		w, _, f := run(t, `{"reason":"operator recovered it","incarnation":7}`, &auth.IncarnationMovedError{Requested: 7})
		if w.Code != http.StatusConflict {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		got := drainedObject(t, w)
		if got["detail"] != "incarnation_moved" {
			t.Errorf("body = %v, want detail incarnation_moved", got)
		}
		if _, has := got["secret"]; has || strings.Contains(w.Body.String(), "cleat_sk_") {
			t.Errorf("the refusal carries a secret: %s", w.Body.String())
		}
		if f.noted.set {
			t.Errorf("the refusal was recorded on a tenant's audit chain (target %s): the tenant that holds this id now is not the one meant", f.noted.tenant)
		}
	})
	t.Run("a non-positive incarnation is a 400 and reaches no store", func(t *testing.T) {
		for _, body := range []string{`{"reason":"r","incarnation":0}`, `{"reason":"r","incarnation":-3}`} {
			w, rp, _ := run(t, body, nil)
			if w.Code != http.StatusBadRequest || rp.calls != 0 {
				t.Fatalf("%s = %d, store calls %d: %s", body, w.Code, rp.calls, w.Body.String())
			}
		}
	})
}

// MySQL's worker has no provisioner at all, which is what makes the three routes answer 501 there (D41): this
// is the link between "driver mysql" and the nil the 501 test above installs by hand.
func TestAMySQLWorkerHasNoProvisionerSoTheDrainedRoutesAre501(t *testing.T) {
	resolver := auth.NewTenantStore(nil)
	if p := tenantProvisionerFor(auth.DialectMySQL, nil, resolver); p != nil {
		t.Fatalf("a MySQL worker's provisioner is %T, want nil", p)
	}
	if p := tenantProvisionerFor(auth.DialectPostgres, nil, resolver); p == nil {
		t.Fatal("CONTROL: a PostgreSQL worker has no provisioner")
	}
}
