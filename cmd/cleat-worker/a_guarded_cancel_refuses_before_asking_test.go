package main

// cleat#3552 S5e-3, the half of `cancel-guarded` that needs no database. Every case here drives the real route table through
// registerRoutes with a store DOUBLE behind a counting factory, so each refusal that must happen "before any store call" is measured
// against two counters: store RESOLUTIONS (fakeStoreFactory.opened, which every read the prelude makes goes through) and GUARDED calls.
//
// WHY THE ORDER MATTERS. The handler refuses on configuration, body and context first (MySQL 501, sharded 501, decode 400,
// guardIncarnation 403/409) and only then runs the prelude whose two reads (callerOwnsTarget, refuseIfInternalRun) tell an owned run from a
// foreign, an internal and an absent one with a 404. A request refused first therefore answers ALIKE for all four, which
// TestAGuardedCancelRefusesBeforeAskingWhetherTheRunExists measures, and the 404 of the prelude stays as indistinguishable as it was.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/engine/testutil"
)

// cancelRunKinds are the four runs a request can name: one the tenant owns, one another tenant owns, one whose definition is internal,
// and one that does not exist.
var cancelRunKinds = []string{"owned", "foreign", "internal", "absent"}

// cancelDouble is one server over a run of the given kind.
type cancelDouble struct {
	g       *guardedDouble
	factory *fakeStoreFactory
	h       http.Handler
	mux     *http.ServeMux
}

func newCancelDouble(t *testing.T, kind string, colocated bool) *cancelDouble {
	t.Helper()
	var ms *mockStore
	switch kind {
	case "owned", "foreign", "absent":
		ms = storeServing(engine.ExposureAuth, true)
	case "internal":
		ms = storeServing(engine.ExposureInternal, true)
	default:
		t.Fatalf("no such run kind %q", kind)
	}
	switch kind {
	case "foreign":
		ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
			return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "running", TenantID: uuid.NewString()}, nil
		}
	case "absent":
		ms.getWorkflowByIDFn = func(context.Context, string) (*engine.WorkflowInstance, error) {
			return nil, nil
		}
	}
	g := &guardedDouble{mockStore: ms}
	f := &fakeStoreFactory{fallback: g}
	api := newTestAPIServer(ms)
	api.store, api.factory = g, f
	api.guardedLockColocated = colocated
	mux := registerRoutes(http.NewServeMux(), api)
	return &cancelDouble{g: g, factory: f, h: mux, mux: mux}
}

// do posts body. ia nil is a request whose key resolved to no incarnation; a tenant is always on the context.
func (d *cancelDouble) do(ia *int64, body string) (int, string, http.Header) {
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/RUN/cancel-guarded", strings.NewReader(body))
	ctx := auth.WithTenantID(req.Context(), exposureTestTenant)
	if ia != nil {
		ctx = auth.WithTenantIncarnation(ctx, *ia)
	}
	rec := httptest.NewRecorder()
	d.h.ServeHTTP(rec, req.WithContext(ctx))
	return rec.Code, rec.Body.String(), rec.Header()
}

func (d *cancelDouble) untouched() bool { return len(d.factory.opened) == 0 && d.g.callCount() == 0 }

// recorded puts an answer back into a recorder, which is what readGuardedReply reads.
func recorded(code int, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	rec.Code = code
	rec.Body.WriteString(body)
	return rec
}

// Strict decode: each of these is a 400 with `guarded`, and nothing was resolved or written. The control is the same server answering 200
// to a good body, with the counters showing it CAN be reached, so a zero below is a refusal and not an unreachable store.
func TestAGuardedCancelDecodesStrictly(t *testing.T) {
	bad := map[string]string{
		"incarnation absent":       `{"reason":"r","preemptive":true}`,
		"empty object":             `{}`,
		"incarnation null":         `{"incarnation":null}`,
		"incarnation zero":         `{"incarnation":0}`,
		"incarnation negative":     `{"incarnation":-3}`,
		"incarnation a string":     `{"incarnation":"7"}`,
		"incarnation a fraction":   `{"incarnation":7.5}`,
		"an unknown field":         `{"incarnation":7,"extra":1}`,
		"preemptive not a bool":    `{"incarnation":7,"preemptive":"yes"}`,
		"two objects":              `{"incarnation":7}{"incarnation":7}`,
		"data after the object":    `{"incarnation":7} x`,
		"an array":                 `[{"incarnation":7}]`,
		"a bare number":            `7`,
		"null":                     `null`,
		"no body":                  ``,
		"not JSON":                 `{not json`,
		"incarnation past int64":   `{"incarnation":99999999999999999999}`,
		"a duplicate-key spelling": `{"incarnation":7,"incarnation":8,"extra":true}`,
	}
	for name, body := range bad {
		name, body := name, body
		t.Run(name, func(t *testing.T) {
			d := newCancelDouble(t, "owned", true)
			code, out, hdr := d.do(i64p(7), body)
			if code != http.StatusBadRequest {
				t.Fatalf("status %d, want 400: %s", code, out)
			}
			if got := decodeObject(t, out); got["guarded"] != true {
				t.Errorf("the 400 does not say guarded: %v", got)
			}
			if !d.untouched() {
				t.Errorf("a store was resolved (%d) or called (%d) for a body that did not decode", len(d.factory.opened), d.g.callCount())
			}
			if hdr.Get(tenantIncarnationHeader) != "7" {
				t.Errorf("the 400 does not carry %s: %q", tenantIncarnationHeader, hdr.Get(tenantIncarnationHeader))
			}
			if strings.Contains(out, "99999999999999999999") || strings.Contains(out, "not json") {
				t.Errorf("the 400 echoes input: %s", out)
			}
		})
	}
	d := newCancelDouble(t, "owned", true)
	if code, out, _ := d.do(i64p(7), `{"incarnation":7,"preemptive":true}`); code != http.StatusOK || d.g.callCount() != 1 || len(d.factory.opened) == 0 {
		t.Fatalf("CONTROL: a good body answered %d %s with %d guarded call(s) and %d resolution(s), so the zeros above prove nothing", code, out, d.g.callCount(), len(d.factory.opened))
	}
}

// The route refuses BEFORE it asks whether the run exists. For each refusal the guard owns, the reply is the same bytes and the same
// headers whether the run is the tenant's own, another tenant's, an internal definition's or does not exist, and no store was resolved or
// called. The control is the same four runs with a GOOD request: an owned run is cancelled, and the other three answer the one 404, so
// the prelude is intact and the counter can count.
func TestAGuardedCancelRefusesBeforeAskingWhetherTheRunExists(t *testing.T) {
	cases := []struct {
		name     string
		ia       *int64
		body     string
		wantCode int
		detail   string
	}{
		{"no authenticated incarnation", nil, `{"incarnation":7}`, http.StatusForbidden, "incarnation_unauthenticated"},
		{"the body names another incarnation", i64p(7), `{"incarnation":8}`, http.StatusConflict, "incarnation_moved"},
		{"the body is malformed", i64p(7), `{"incarnation":0}`, http.StatusBadRequest, ""},
		{"no authenticated incarnation and a malformed body", nil, `{}`, http.StatusBadRequest, ""},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			type answer struct {
				code int
				body string
				inc  string
			}
			answers := map[string]answer{}
			for _, kind := range cancelRunKinds {
				d := newCancelDouble(t, kind, true)
				code, body, hdr := d.do(tc.ia, tc.body)
				answers[kind] = answer{code, body, hdr.Get(tenantIncarnationHeader)}
				if !d.untouched() {
					t.Errorf("%s run: %d store resolution(s) and %d guarded call(s) before the refusal, want none", kind, len(d.factory.opened), d.g.callCount())
				}
			}
			ref := answers["owned"]
			if ref.code != tc.wantCode {
				t.Fatalf("the refusal is %d %s, want %d", ref.code, ref.body, tc.wantCode)
			}
			got := decodeObject(t, ref.body)
			if got["guarded"] != true || (tc.detail != "" && got["detail"] != tc.detail) {
				t.Errorf("the refusal body is %v, want guarded=true and detail %q", got, tc.detail)
			}
			for _, kind := range cancelRunKinds {
				if answers[kind] != ref {
					t.Errorf("the %s run answered %+v, the owned run %+v: the refusal tells them apart", kind, answers[kind], ref)
				}
			}
		})
	}

	// CONTROL: the prelude is intact. A good request cancels the owned run and answers the one 404 for the other three, having resolved a store.
	const want404 = "{\"error\":\"not found\",\"guarded\":true}\n"
	for _, kind := range cancelRunKinds {
		d := newCancelDouble(t, kind, true)
		code, body, _ := d.do(i64p(7), `{"incarnation":7,"preemptive":true}`)
		if len(d.factory.opened) == 0 {
			t.Errorf("CONTROL: a good request for the %s run resolved no store, so the zeros above prove nothing", kind)
		}
		if kind == "owned" {
			if code != http.StatusOK || d.g.callCount() != 1 {
				t.Errorf("CONTROL: the owned run answered %d %s with %d guarded call(s), want 200 and 1", code, body, d.g.callCount())
			}
			continue
		}
		if code != http.StatusNotFound || body != want404 || d.g.callCount() != 0 {
			t.Errorf("CONTROL: the %s run answered %d %q with %d guarded call(s), want 404 %q and none", kind, code, body, d.g.callCount(), want404)
		}
	}
}

// The store is handed the incarnation the KEY authenticated as, not whatever the body says, on every path that reaches it. With the early
// compare in place the two are equal there, so this pins the value the route passes; a mutant that handed the store the body's value while
// keeping the early check cannot be told from the original, which is why that mutant is not run (see the PR).
func TestAGuardedCancelHandsTheStoreTheIncarnationTheKeyAuthenticatedAs(t *testing.T) {
	for _, preemptive := range []bool{true, false} {
		d := newCancelDouble(t, "owned", true)
		body := fmt.Sprintf(`{"incarnation":41,"preemptive":%t}`, preemptive)
		if code, out, _ := d.do(i64p(41), body); code != http.StatusOK {
			t.Fatalf("status %d: %s", code, out)
		}
		if len(d.g.incarnations) != 1 || d.g.incarnations[0] != 41 {
			t.Errorf("preemptive=%t: the store was handed %v, want [41]", preemptive, d.g.incarnations)
		}
	}
}

// A sharded worker answers 501 incarnation_lock_unavailable, `guarded`, before the prelude and before any lock call, for an owned and for
// a foreign run alike. S5c-1 served it; the run's shard can hold its own admin.tenants, so the lock cannot be proven authoritative
// (docs/design/tenant-provisioning-api.md step 1). The verdict is guardedLockVerdicts' own, from the inputs main.go passes it.
func TestAGuardedCancelAnswers501OnAShardedWorker(t *testing.T) {
	core, _ := guardedLockVerdicts(context.Background(), guardedVerdictInputs{Driver: "postgres", Sharded: true})
	if core {
		t.Fatal("UNMEASURED: the verdict for a sharded worker is true, so this is not a sharded worker")
	}
	for _, kind := range []string{"owned", "foreign"} {
		d := newCancelDouble(t, kind, core)
		code, body, hdr := d.do(i64p(7), `{"incarnation":7,"preemptive":true}`)
		readGuardedReply(recorded(code, body)).want(t, http.StatusNotImplemented, "incarnation_lock_unavailable")
		if !d.untouched() {
			t.Errorf("%s run: %d store resolution(s), %d guarded call(s) on a sharded worker, want none", kind, len(d.factory.opened), d.g.callCount())
		}
		if hdr.Get(tenantIncarnationHeader) != "7" {
			t.Errorf("%s: the 501 does not carry %s", kind, tenantIncarnationHeader)
		}
	}
	// CONTROL: the same server with the verdict true serves the owned run, so the 501 above is the verdict's.
	d := newCancelDouble(t, "owned", true)
	if code, out, _ := d.do(i64p(7), `{"incarnation":7}`); code != http.StatusOK {
		t.Fatalf("CONTROL: the co-located verdict answered %d %s", code, out)
	}
}

// What the worker makes of the two sentinels the store answers with: a tenant row that is not the incarnation named (409), and a lock
// function that is not in the run's database (501). Both guarded, both with their own `detail`, and wrapped as the store wraps them.
func TestAGuardedCancelMapsAMovedIncarnationAndAnAbsentLock(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		code   int
		detail string
	}{
		{"moved", engine.ErrIncarnationMoved, http.StatusConflict, "incarnation_moved"},
		{"moved, wrapped", fmt.Errorf("cancelled workflow: %w", engine.ErrIncarnationMoved), http.StatusConflict, "incarnation_moved"},
		{"lock unavailable", engine.ErrIncarnationLockUnavailable, http.StatusNotImplemented, "incarnation_lock_unavailable"},
		{"lock unavailable, wrapped", fmt.Errorf("request cancellation: %w", engine.ErrIncarnationLockUnavailable), http.StatusNotImplemented, "incarnation_lock_unavailable"},
	}
	for _, tc := range cases {
		for _, preemptive := range []bool{true, false} {
			tc, preemptive := tc, preemptive
			t.Run(fmt.Sprintf("%s/preemptive=%t", tc.name, preemptive), func(t *testing.T) {
				d := newCancelDouble(t, "owned", true)
				d.g.err = tc.err
				code, body, hdr := d.do(i64p(7), fmt.Sprintf(`{"incarnation":7,"preemptive":%t}`, preemptive))
				readGuardedReply(recorded(code, body)).want(t, tc.code, tc.detail)
				if hdr.Get(tenantIncarnationHeader) != "7" {
					t.Errorf("%s = %q, want 7", tenantIncarnationHeader, hdr.Get(tenantIncarnationHeader))
				}
				if _, has := decodeObject(t, body)["status"]; has {
					t.Errorf("a refusal carries a `status`: %s", body)
				}
			})
		}
	}
	// The sentinels are neither each other nor any refusal the route already tells apart.
	for _, pair := range [][2]error{
		{engine.ErrIncarnationMoved, engine.ErrIncarnationLockUnavailable},
		{engine.ErrIncarnationMoved, engine.ErrTenantSuspended},
		{engine.ErrIncarnationMoved, engine.ErrAdminStateConflict},
		{engine.ErrIncarnationLockUnavailable, engine.ErrAdminOpNotImplemented},
	} {
		if errors.Is(pair[0], pair[1]) || errors.Is(pair[1], pair[0]) {
			t.Errorf("%v and %v are read as each other", pair[0], pair[1])
		}
	}
}

// The MySQL leg: a MySQL worker has no tenant row to lock. `cancel-guarded` answers 501 with `guarded` and with NO `detail` (D41), not
// 403 although MySQL's key resolver reports no incarnation, and not 400 for a body that would not decode: the answer comes before all of
// it. Neither a store is resolved nor a guarded call made. A real MySQL database stands behind the key resolver and the store.
func TestAGuardedCancelAnswers501OnAMySQLWorker(t *testing.T) {
	requireGuardedScheduleDialect(t, testutil.DialectMySQL)
	db := testutil.TestDB(t, testutil.DialectMySQL)
	ts, err := auth.NewTenantStoreForDialect(db, auth.DialectMySQL)
	if err != nil {
		t.Fatal(err)
	}
	secret := auth.GenerateAPIKey()
	if err := ts.CreateAPIKey(context.Background(), uuid.MustParse(engine.DefaultTenantUUID), "s5e3", secret); err != nil {
		t.Fatalf("UNMEASURED: seed a key: %v", err)
	}
	t.Cleanup(func() { _, _ = db.Exec(`DELETE FROM tenant_api_keys WHERE key_hash = ?`, auth.HashAPIKey(secret)) })

	store := engine.NewMySQLStore(db)
	core, _ := guardedLockVerdicts(context.Background(), guardedVerdictInputs{Driver: "mysql", Store: store, DB: db})
	if core {
		t.Fatal("UNMEASURED: the core verdict on MySQL is true")
	}
	calls := new(settleCalls)
	factory := &fakeStoreFactory{fallback: &countingSettleStore{WorkflowStore: store, c: calls}}
	api := &apiServer{factory: factory, db: db, guardedNoTenantTable: true, guardedLockColocated: core}
	mux := registerRoutes(http.NewServeMux(), api)
	h := composeAuthChain(mux, mux, authChain{Tenants: ts, Operators: &keyTable{}, Domains: noDomains{asked: new(bool)}})
	for name, body := range map[string]string{
		"a good body":        `{"incarnation":1,"preemptive":true}`,
		"a body that is bad": `{not json`,
		"no incarnation":     `{}`,
	} {
		name, body := name, body
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, keyedRequest(http.MethodPost, "/api/workflows/RUN/cancel-guarded", secret, body))
			readGuardedReply(rec).want(t, http.StatusNotImplemented, "")
			if got, ok := rec.Header()[http.CanonicalHeaderKey(tenantIncarnationHeader)]; ok {
				t.Errorf("%s = %v on MySQL", tenantIncarnationHeader, got)
			}
			if len(factory.opened) != 0 || calls.guarded.Load() != 0 {
				t.Errorf("store resolutions %d, guarded calls %d, want none", len(factory.opened), calls.guarded.Load())
			}
		})
	}
}

// A body over the signal bound is a 413 with `guarded` and the incarnation header, and nothing was resolved or written. The bound is the one /cancel has and is not moved by
// --max-body-size (signalBodyLimit). The control is a body just inside it that decodes and is served, so the 413 is the bound's and not a route that refuses everything large.
func TestAGuardedCancelBoundsItsBody(t *testing.T) {
	limit := int(signalBodyLimit().max)
	pad := func(n int) string { return `{"incarnation":7,"reason":"` + strings.Repeat("x", n) + `"}` }
	over := pad(limit)
	if len(over) <= limit {
		t.Fatalf("UNMEASURED: the oversized body is %d bytes, not over the %d-byte bound", len(over), limit)
	}
	d := newCancelDouble(t, "owned", true)
	code, out, hdr := d.do(i64p(7), over)
	if code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413: %.200s", code, out)
	}
	if got := decodeObject(t, out); got["guarded"] != true {
		t.Errorf("the 413 does not say guarded: %v", got)
	}
	if hdr.Get(tenantIncarnationHeader) != "7" {
		t.Errorf("the 413 does not carry %s", tenantIncarnationHeader)
	}
	if !d.untouched() {
		t.Errorf("a store was resolved (%d) or called (%d) for a body over the bound", len(d.factory.opened), d.g.callCount())
	}
	// CONTROL: a body of exactly the bound's size, padded inside a valid object, is read and served.
	inside := pad(limit - len(pad(0)))
	if len(inside) != limit {
		t.Fatalf("UNMEASURED: the control body is %d bytes, want exactly %d", len(inside), limit)
	}
	d = newCancelDouble(t, "owned", true)
	if code, out, _ := d.do(i64p(7), inside); code != http.StatusOK || d.g.callCount() != 1 {
		t.Fatalf("CONTROL: a body at the bound answered %d %.200s with %d guarded call(s)", code, out, d.g.callCount())
	}
}
