package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/google/uuid"
)

// cleat#3552 S5c-1: POST /api/workflows/{id}/cancel-guarded. The store half is
// engine/a_guarded_cancel_refuses_a_run_in_its_defer_phase_test.go and
// engine/a_guarded_cancel_refuses_a_suspended_tenant_under_its_row_lock_test.go; these pin what the
// worker does with what the store says, and that EVERY reply of the route carries `guarded: true`
// (a reply without it came from a worker that has no such route).

// guardedDouble is a store that can run a guarded cancel and counts what it was asked, which the
// plain mockStore deliberately cannot (it keeps the "store cannot guard" arm covered). mockStore
// itself is not edited, so /cancel's tests see no change.
type guardedDouble struct {
	*mockStore
	mu       sync.Mutex
	receipt  engine.SettleReceipt
	err      error
	calls    []string
	reasons  []string
	addressd []string
	// incarnations is the value each call was handed (cleat#3552 S5e-3): the incarnation the key authenticated as.
	incarnations []int64
}

func (g *guardedDouble) record(verb, id, reason string, incarnation int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, verb)
	g.addressd = append(g.addressd, id)
	g.reasons = append(g.reasons, reason)
	g.incarnations = append(g.incarnations, incarnation)
}

func (g *guardedDouble) CancelWorkflowGuardedReceipt(_ context.Context, id, reason string, incarnation int64) (engine.SettleReceipt, error) {
	g.record("cancel", id, reason, incarnation)
	return g.receipt, g.err
}

func (g *guardedDouble) RequestCancellationGuardedReceipt(_ context.Context, id, reason string, incarnation int64) (engine.SettleReceipt, error) {
	g.record("request", id, reason, incarnation)
	return g.receipt, g.err
}

// guardedTestIncarnation is the incarnation these tests' keys authenticate as and their bodies name. It is not 1, so a handler that handed the store a constant, or a default, is seen.
const guardedTestIncarnation int64 = 7

func (g *guardedDouble) callCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

// serveGuarded posts to the real route table through registerRoutes, so the family walk, the route
// entry and the handler are all the ones a worker runs. A tenant is put in the context only when
// tenant is not the zero UUID, because callerOwnsTarget compares a run's tenant with it, and so is the incarnation the key authenticated as (guardedTestIncarnation), which is what the
// auth middleware does for a tenant key (cleat#3552 S5e-3).
func serveGuarded(t *testing.T, st engine.WorkflowStore, ms *mockStore, tenant uuid.UUID, body string) (int, string, http.Header) {
	t.Helper()
	api := newTestAPIServer(ms)
	api.store = st
	api.factory = &fakeStoreFactory{fallback: st}
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/RUN/cancel-guarded", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if tenant != uuid.Nil {
		req = req.WithContext(auth.WithTenantIncarnation(auth.WithTenantID(req.Context(), tenant), guardedTestIncarnation))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String(), rec.Header()
}

func decodeObject(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("the body is not a JSON object: %v: %q", err, body)
	}
	return m
}

// W1 (case b): the 200 of both forms, forwarded or not, compared with written-out literals.
func TestACancelGuardedReplyNamesTheOutcomeAndSaysItWasGuarded(t *testing.T) {
	cases := []struct {
		name, body, wantCall string
		receipt              engine.SettleReceipt
		want                 map[string]any
	}{
		{"pre-emptive", `{"reason":"r","preemptive":true,"incarnation":7}`, "cancel", engine.SettleReceipt{SettledRun: "RUN"},
			map[string]any{"status": "cancelled", "guarded": true}},
		{"cooperative", `{"reason":"r","incarnation":7}`, "request", engine.SettleReceipt{SettledRun: "RUN"},
			map[string]any{"status": "cancellation_requested", "guarded": true}},
		{"pre-emptive, forwarded to the end of a continued run", `{"reason":"r","preemptive":true,"incarnation":7}`, "cancel",
			engine.SettleReceipt{SettledRun: "END", Forwarded: true},
			map[string]any{"status": "cancelled", "workflow_id": "END", "forwarded_from": "RUN", "guarded": true}},
		{"cooperative, forwarded", `{"reason":"r","incarnation":7}`, "request", engine.SettleReceipt{SettledRun: "END", Forwarded: true},
			map[string]any{"status": "cancellation_requested", "workflow_id": "END", "forwarded_from": "RUN", "guarded": true}},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ms := storeServing(engine.ExposureAuth, true)
			g := &guardedDouble{mockStore: ms, receipt: tc.receipt}
			code, body, hdr := serveGuarded(t, g, ms, exposureTestTenant, tc.body)
			if code != http.StatusOK {
				t.Fatalf("status %d, want 200: %s", code, body)
			}
			if got := decodeObject(t, body); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("body %v, want %v", got, tc.want)
			}
			if ct := hdr.Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type %q, want application/json", ct)
			}
			if hdr.Get(tenantIncarnationHeader) != "7" {
				t.Errorf("%s = %q, want the incarnation the key authenticated as, 7", tenantIncarnationHeader, hdr.Get(tenantIncarnationHeader))
			}
			if len(g.incarnations) != 1 || g.incarnations[0] != guardedTestIncarnation {
				t.Errorf("the store was handed incarnations %v, want [%d], the one the key authenticated as", g.incarnations, guardedTestIncarnation)
			}
			if len(g.calls) != 1 || g.calls[0] != tc.wantCall || g.addressd[0] != "RUN" || g.reasons[0] != "r" {
				t.Errorf("the guarded store was asked %v for %v with %v, want one %s of RUN with reason r", g.calls, g.addressd, g.reasons, tc.wantCall)
			}
		})
	}
}

// W2 to W4 (cases a, b, f): each refusal is a 409 with its own `detail` and `guarded`, and a
// refusal is never read as another: ErrDeferPhaseInProgress and ErrTenantSuspended wrap nothing.
func TestACancelGuardedRefusalsAreTold409sApartAndSayGuarded(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		detail string
	}{
		{"a settled run", fmt.Errorf("workflow RUN: already settled (status=done); refusing to write cancelled over it: %w", engine.ErrAdminStateConflict), "state_conflict"},
		{"a run in its defer phase", engine.ErrDeferPhaseInProgress, "defer_phase_in_progress"},
		{"a suspended tenant", engine.ErrTenantSuspended, "tenant_suspended"},
		{"a wrapped refusal", fmt.Errorf("cancel workflow: %w", engine.ErrDeferPhaseInProgress), "defer_phase_in_progress"},
	}
	for _, tc := range cases {
		for _, preemptive := range []bool{true, false} {
			tc, preemptive := tc, preemptive
			t.Run(fmt.Sprintf("%s/preemptive=%t", tc.name, preemptive), func(t *testing.T) {
				ms := storeServing(engine.ExposureAuth, true)
				g := &guardedDouble{mockStore: ms, err: tc.err}
				code, body, _ := serveGuarded(t, g, ms, exposureTestTenant, fmt.Sprintf(`{"reason":"r","preemptive":%t,"incarnation":7}`, preemptive))
				if code != http.StatusConflict {
					t.Fatalf("status %d, want 409: %s", code, body)
				}
				got := decodeObject(t, body)
				if got["detail"] != tc.detail || got["guarded"] != true {
					t.Errorf("body %v, want detail=%s and guarded=true", got, tc.detail)
				}
				if msg, _ := got["error"].(string); msg == "" {
					t.Errorf("body %v has no `error`", got)
				}
				if _, has := got["status"]; has {
					t.Errorf("a refusal carries a `status`: %v", got)
				}
			})
		}
	}
	// The sentinels are not each other and not a state conflict, which is what keeps the three details apart.
	for _, pair := range [][2]error{
		{engine.ErrDeferPhaseInProgress, engine.ErrAdminStateConflict},
		{engine.ErrTenantSuspended, engine.ErrAdminStateConflict},
		{engine.ErrTenantSuspended, engine.ErrDeferPhaseInProgress},
		{engine.ErrDeferPhaseInProgress, engine.ErrTenantSuspended},
	} {
		if errors.Is(pair[0], pair[1]) {
			t.Errorf("%v is %v", pair[0], pair[1])
		}
	}
}

// Other store answers are what /cancel makes of them: the run went away between the ownership check
// and the write (404 "not found"), a verb the store does not implement (501), anything else (500).
// All three say guarded.
func TestACancelGuardedMapsOtherStoreErrorsAsCancelDoesAndSaysGuarded(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"the run went away", engine.ErrWorkflowNotFound, http.StatusNotFound},
		{"not implemented", fmt.Errorf("cancel: %w", engine.ErrAdminOpNotImplemented), http.StatusNotImplemented},
		{"a store failure", errors.New("connection refused"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ms := storeServing(engine.ExposureAuth, true)
			g := &guardedDouble{mockStore: ms, err: tc.err}
			code, body, _ := serveGuarded(t, g, ms, exposureTestTenant, `{"preemptive":true,"incarnation":7}`)
			if code != tc.want {
				t.Fatalf("status %d, want %d: %s", code, tc.want, body)
			}
			got := decodeObject(t, body)
			if got["guarded"] != true {
				t.Errorf("body %v does not say guarded", got)
			}
			if tc.want == http.StatusNotFound && body != "{\"error\":\"not found\",\"guarded\":true}\n" {
				t.Errorf("the 404 is %q", body)
			}
			if tc.want == http.StatusInternalServerError && strings.Contains(body, "connection refused") {
				t.Errorf("the driver's text reached the client: %s", body)
			}
		})
	}
}

// W5 (case c): an internal run and a foreign run answer the same bytes, `guarded` included, and the
// store is not reached for either. Control first: the same double serves an owned, public run.
func TestACancelGuardedAnswersAForeignAndAnInternalRunWithTheSame404(t *testing.T) {
	const want = "{\"error\":\"not found\",\"guarded\":true}\n"

	ownedMS := storeServing(engine.ExposureAuth, true)
	owned := &guardedDouble{mockStore: ownedMS}
	if code, body, _ := serveGuarded(t, owned, ownedMS, exposureTestTenant, `{"preemptive":true,"incarnation":7}`); code != http.StatusOK || owned.callCount() != 1 {
		t.Fatalf("CONTROL: an owned, public run answered %d %s with %d store calls, so the two refusals below prove nothing", code, body, owned.callCount())
	}

	internalMS := storeServing(engine.ExposureInternal, true)
	internal := &guardedDouble{mockStore: internalMS}
	icode, ibody, _ := serveGuarded(t, internal, internalMS, exposureTestTenant, `{"preemptive":true,"incarnation":7}`)

	foreignMS := storeServing(engine.ExposureAuth, true)
	foreignMS.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "running", TenantID: uuid.NewString()}, nil
	}
	foreign := &guardedDouble{mockStore: foreignMS}
	fcode, fbody, _ := serveGuarded(t, foreign, foreignMS, exposureTestTenant, `{"preemptive":true,"incarnation":7}`)

	for name, got := range map[string]struct {
		code  int
		body  string
		calls int
	}{
		"internal": {icode, ibody, internal.callCount()},
		"foreign":  {fcode, fbody, foreign.callCount()},
	} {
		if got.code != http.StatusNotFound || got.body != want {
			t.Errorf("%s run: %d %q, want 404 %q", name, got.code, got.body, want)
		}
		if got.calls != 0 {
			t.Errorf("%s run: the store was asked %d time(s)", name, got.calls)
		}
	}
}

// W6: a store with no guarded form is refused (501, guarded), and the unguarded verbs are not the
// fallback: neither is called.
func TestACancelGuardedNeverFallsBackToTheUnguardedVerb(t *testing.T) {
	for _, body := range []string{`{"preemptive":true,"incarnation":7}`, `{"incarnation":7}`} {
		ms := storeServing(engine.ExposureAuth, true)
		var mu sync.Mutex
		var called []string
		ms.cancelWorkflowFn = func(context.Context, string, string) error {
			mu.Lock()
			defer mu.Unlock()
			called = append(called, "CancelWorkflow")
			return nil
		}
		ms.requestCancellationFn = func(context.Context, string, string) error {
			mu.Lock()
			defer mu.Unlock()
			called = append(called, "RequestCancellation")
			return nil
		}
		// A store that has the receipt forms but not the guarded ones.
		st := &settleReceiptMock{mockStore: ms}
		code, out, _ := serveGuarded(t, st, ms, exposureTestTenant, body)
		if code != http.StatusNotImplemented {
			t.Errorf("%s: status %d, want 501: %s", body, code, out)
		}
		if got := decodeObject(t, out); got["guarded"] != true {
			t.Errorf("%s: the 501 does not say guarded: %v", body, got)
		}
		if len(called) != 0 || len(st.calls) != 0 {
			t.Errorf("%s: the unguarded verbs ran: %v %v", body, called, st.calls)
		}
	}
}

// Every other reply the handler writes carries the field too, the 400 of a malformed body among
// them. That is wider than the 200/404/409 the route promises, on purpose, and it cannot change a
// decision: a caller treats any other 4xx or 5xx as "no change" whatever else the body says.
func TestACancelGuardedMarksAMalformedBodyToo(t *testing.T) {
	ms := storeServing(engine.ExposureAuth, true)
	g := &guardedDouble{mockStore: ms}
	code, body, _ := serveGuarded(t, g, ms, exposureTestTenant, `{not json`)
	if code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400: %s", code, body)
	}
	if got := decodeObject(t, body); got["guarded"] != true {
		t.Errorf("the 400 does not say guarded: %v", got)
	}
	if g.callCount() != 0 {
		t.Errorf("the store was asked for a body that did not decode")
	}
}

// ---------------------------------------------------------------------------
// (d) Mixed workers
// ---------------------------------------------------------------------------

// serveWithoutGuardedRoute runs the family walk over a copy of the workflows route with the
// cancel-guarded operation removed: what a worker built before this route does with the same request.
func serveWithoutGuardedRoute(t *testing.T, st engine.WorkflowStore, ms *mockStore) (int, string) {
	t.Helper()
	older := *workflowsSubtreeRoute
	older.ops = nil
	removed := 0
	for _, op := range workflowsSubtreeRoute.ops {
		if op.handlerName == "handleCancelGuarded" {
			removed++
			continue
		}
		older.ops = append(older.ops, op)
	}
	if removed != 1 {
		t.Fatalf("the route table carries %d handleCancelGuarded operations, want exactly 1, so the older worker below is not the older worker", removed)
	}
	api := newTestAPIServer(ms)
	api.store = st
	api.factory = &fakeStoreFactory{fallback: st}
	req := httptest.NewRequest(http.MethodPost, "/api/workflows/RUN/cancel-guarded", strings.NewReader(`{"preemptive":true,"incarnation":7}`))
	req = req.WithContext(auth.WithTenantID(req.Context(), exposureTestTenant))
	rec := httptest.NewRecorder()
	parts, ok := routeSegments(req, workflowsSubtreeRoute.pattern)
	if !ok {
		t.Fatal("routeSegments did not match the workflows pattern")
	}
	api.walkFamily(&older, rec, req, parts, nil)
	return rec.Code, rec.Body.String()
}

// D1: a router built from the table without the new operation answers the path with the family's
// plain miss, no `guarded`, and asks the store nothing. The control is the same request through the
// real table, which reaches the store.
func TestAnOlderWorkerAnswersCancelGuardedWithAPlainNotFoundAndTouchesNothing(t *testing.T) {
	ms := storeServing(engine.ExposureAuth, true)
	var mu sync.Mutex
	touched := 0
	count := func() {
		mu.Lock()
		defer mu.Unlock()
		touched++
	}
	ms.cancelWorkflowFn = func(context.Context, string, string) error { count(); return nil }
	ms.requestCancellationFn = func(context.Context, string, string) error { count(); return nil }
	g := &guardedDouble{mockStore: ms}

	// CONTROL: the real table reaches the store.
	if code, body, _ := serveGuarded(t, g, ms, exposureTestTenant, `{"preemptive":true,"incarnation":7}`); code != http.StatusOK || g.callCount() != 1 {
		t.Fatalf("CONTROL: the real route answered %d %s with %d store calls", code, body, g.callCount())
	}

	code, body := serveWithoutGuardedRoute(t, g, ms)
	if code != http.StatusNotFound || body != "{\"error\":\"not found\"}\n" {
		t.Errorf("an older worker answered %d %q, want 404 {\"error\":\"not found\"} and nothing else", code, body)
	}
	if strings.Contains(body, "guarded") {
		t.Errorf("an older worker's reply says guarded: %q", body)
	}
	if g.callCount() != 1 || touched != 0 {
		t.Errorf("an older worker asked the store: guarded calls %d (1 is the control's), unguarded %d", g.callCount(), touched)
	}
}

// wildcardSecondSegmentOffenders names every POST operation in ops that would answer
// POST /api/workflows/RUN/cancel-guarded on a worker whose table does not carry the guarded
// operation itself: one whose template has a `{...}` second segment, or whose matcher accepts the
// path. Either one would put an older worker's own handler behind the new path.
func wildcardSecondSegmentOffenders(ops []*apiOperation) []string {
	var out []string
	for _, op := range ops {
		if op.method != http.MethodPost || op.handlerName == "handleCancelGuarded" {
			continue
		}
		// "/api/workflows/{id}/x": the segment after the first parameter.
		segs := strings.Split(strings.TrimPrefix(op.template, "/"), "/")
		wildcard := len(segs) > 3 && strings.HasPrefix(segs[3], "{")
		accepts := false
		if op.match != nil {
			_, accepts = op.match(http.MethodPost, []string{"RUN", "cancel-guarded"})
		}
		if wildcard || accepts {
			out = append(out, op.method+" "+op.template)
		}
	}
	return out
}

// D2: no POST operation under /api/workflows/{id}/ has a wildcard second segment, so the path stays
// unmatched on an older worker. The known-positive is an operation that does.
func TestNoPostOperationUnderAWorkflowHasAWildcardSecondSegment(t *testing.T) {
	ops := workflowsSubtreeRoute.ops
	posts := 0
	for _, op := range ops {
		if op.method == http.MethodPost {
			posts++
		}
	}
	if posts < 3 {
		t.Fatalf("the table has %d POST operations, so the scan below read almost nothing", posts)
	}
	if got := wildcardSecondSegmentOffenders(ops); len(got) != 0 {
		t.Errorf("these POST operations would answer /api/workflows/RUN/cancel-guarded on a worker without the route: %v", got)
	}

	// KNOWN-POSITIVE: one such operation is reported, by template and by matcher.
	positive := append([]*apiOperation{{
		method: http.MethodPost, template: "/api/workflows/{id}/{action}", handlerName: "handleAnyAction",
		match: matchRoute(http.MethodPost, "", ""),
	}}, ops...)
	got := wildcardSecondSegmentOffenders(positive)
	if len(got) != 1 || got[0] != "POST /api/workflows/{id}/{action}" {
		t.Errorf("the scan reported %v for a wildcard second segment, want exactly POST /api/workflows/{id}/{action}", got)
	}
	byMatcherOnly := append([]*apiOperation{{
		method: http.MethodPost, template: "/api/workflows/{id}/anything", handlerName: "handleAnyAction",
		match: matchRoute(http.MethodPost, "", ""),
	}}, ops...)
	if got := wildcardSecondSegmentOffenders(byMatcherOnly); len(got) != 1 {
		t.Errorf("the scan reported %v for a matcher that accepts the path, want one", got)
	}
}
