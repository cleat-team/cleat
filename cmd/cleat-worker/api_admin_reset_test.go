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
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/google/uuid"
)

// cleat#1985: POST .../reset. The ownership check, the X-Confirm guard and the error classes are the dispatcher's and the other instance verbs'; what is
// new here is the body, the reply, and the audit document. The cross-tenant and own-tenant rows for reset are in adminActions (api_admin_test.go).

func resetServer(t *testing.T, ms *mockStore) (*http.ServeMux, *apiServer) {
	t.Helper()
	enableAdminRoutes(t)
	api := newTestAPIServer(ms)
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	return mux, api
}

func resetPost(mux *http.ServeMux, path, confirm, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if confirm != "" {
		req.Header.Set("X-Confirm", confirm)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

func TestAdminResetRefusesWhatItCannotReadAsARequest(t *testing.T) {
	ms := &mockStore{}
	asked := false
	ms.resetRunFn = func(context.Context, engine.ResetRunRequest) (engine.ResetRunResult, error) {
		asked = true
		return engine.ResetRunResult{}, nil
	}
	mux, _ := resetServer(t, ms)
	for _, tc := range []struct{ name, confirm, body string }{
		{"no X-Confirm", "", `{"generation":1,"step":2}`},
		{"the wrong X-Confirm", "re-replay", `{"generation":1,"step":2}`},
		{"a missing step", "reset", `{"generation":1}`},
		{"a null step", "reset", `{"generation":1,"step":null}`},
		{"not JSON", "reset", `nope`},
	} {
		w := resetPost(mux, "/api/admin/instances/wf-1/reset", tc.confirm, tc.body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400: %s", tc.name, w.Code, w.Body.String())
		}
	}
	// A negative step reaches the engine's own validation, which is a 400 too, and the store is not asked.
	if w := resetPost(mux, "/api/admin/instances/wf-1/reset", "reset", `{"generation":1,"step":-1}`); w.Code != http.StatusBadRequest {
		t.Errorf("a negative step: status %d, want 400: %s", w.Code, w.Body.String())
	}
	if asked {
		t.Errorf("the store was asked to reset a request the route refused")
	}
	// CONTROL: the same route accepts a well-formed request, so the refusals above are the request and not the route.
	if w := resetPost(mux, "/api/admin/instances/wf-1/reset", "reset", `{"generation":1,"step":2}`); w.Code != http.StatusOK || !asked {
		t.Errorf("CONTROL: a well-formed reset = %d (store asked: %v), want 200: %s", w.Code, asked, w.Body.String())
	}
}

func TestAdminResetReplyCarriesEveryCountAndTheAuditDocumentNamesTheRuns(t *testing.T) {
	ms := &mockStore{}
	var got engine.ResetRunRequest
	ms.resetRunFn = func(_ context.Context, req engine.ResetRunRequest) (engine.ResetRunResult, error) {
		got = req
		return engine.ResetRunResult{
			NewRunID: "wf-new", OldStatus: "running", OldClosed: true, Step: req.Step, CancelRequestDropped: true,
			ReexecutesFrom: &engine.ResetStepRef{Step: req.Step, EventType: "call", Service: "billing", Op: "charge"},
			DroppedSignals: 2, PendingSignalsLeft: 3, DroppedPromises: 4, DroppedChildren: 5,
		}, nil
	}
	_, api := resetServer(t, ms)
	ctx, target := auth.WithAuditTarget(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/api/admin/instances/wf-old/reset", strings.NewReader(`{"generation":7,"step":3}`)).WithContext(ctx)
	req.Header.Set("X-Confirm", "reset")
	w := httptest.NewRecorder()
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	mux.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if got.WorkflowID != "wf-old" || got.Generation != 7 || got.Step != 3 || got.Operator == "" {
		t.Errorf("the store was asked %+v", got)
	}
	var reply ResetRunReplyWire
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := ResetRunReplyWire{
		Status: "reset", NewRunID: "wf-new", OldRunID: "wf-old", OldStatus: "running", OldClosed: true, Step: 3, CancelRequestDropped: true,
		ReexecutesFrom: &ResetStepRefWire{Step: 3, EventType: "call", Service: "billing", Op: "charge"},
		Dropped:        ResetDroppedWire{Signals: 2, PendingSignalsLeft: 3, Promises: 4, Children: 5},
	}
	if !reflect.DeepEqual(reply, want) {
		t.Errorf("reply = %+v, want %+v", reply, want)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(target.Metadata()), &doc); err != nil {
		t.Fatalf("the audit document %q: %v", target.Metadata(), err)
	}
	if doc["old_run_id"] != "wf-old" || doc["new_run_id"] != "wf-new" || doc["step"] != float64(3) {
		t.Errorf("the audit document = %v, want old, new and the step", doc)
	}
}

func TestAdminResetMapsItsRefusalsToTheirClasses(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
		det  string
	}{
		{"a state conflict", fmt.Errorf("reset: %w", engine.ErrAdminStateConflict), 409, "state_conflict"},
		{"a generation mismatch", fmt.Errorf("reset: %w", engine.ErrAdminGenerationMismatch), 409, "generation_mismatch"},
		{"a bad request", fmt.Errorf("reset: %w", engine.ErrAdminBadRequest), 400, ""},
		{"not found", fmt.Errorf("reset: %w", engine.ErrAdminNotFound), 404, ""},
		{"not implemented", fmt.Errorf("reset: %w", engine.ErrAdminOpNotImplemented), 501, ""},
		{"an unclassified failure", errors.New("the database is down"), 500, ""},
	} {
		ms := &mockStore{}
		ms.resetRunFn = func(context.Context, engine.ResetRunRequest) (engine.ResetRunResult, error) {
			return engine.ResetRunResult{}, tc.err
		}
		mux, _ := resetServer(t, ms)
		w := resetPost(mux, "/api/admin/instances/wf-1/reset", "reset", `{"generation":1,"step":2}`)
		if w.Code != tc.code {
			t.Errorf("%s: status %d, want %d: %s", tc.name, w.Code, tc.code, w.Body.String())
		}
		if tc.det != "" && !strings.Contains(w.Body.String(), tc.det) {
			t.Errorf("%s: body %q does not carry detail %q", tc.name, w.Body.String(), tc.det)
		}
	}
}

// A store that does not implement engine.RunResetter answers 501, not a panic and not a 500.
func TestAdminResetOnAStoreWithoutItIs501(t *testing.T) {
	type plainStore struct{ engine.WorkflowStore }
	plain := plainStore{&mockStore{}}
	if _, ok := any(plain).(engine.RunResetter); ok {
		t.Fatalf("the fixture implements RunResetter, so it cannot test the refusal")
	}
	mux, api := resetServer(t, &mockStore{})
	api.store = plain
	api.factory = &fakeStoreFactory{fallback: plain}
	w := resetPost(mux, "/api/admin/instances/wf-1/reset", "reset", `{"generation":1,"step":2}`)
	if w.Code != http.StatusNotImplemented {
		t.Errorf("status %d, want 501: %s", w.Code, w.Body.String())
	}
}

// Both route families serve it, the tenant-named one for an operator naming the tenant, and neither exists until the admin API is enabled.
func TestAdminResetIsServedByBothFamiliesAndAbsentUntilEnabled(t *testing.T) {
	ms := &mockStore{}
	api := newTestAPIServer(ms)
	mux := http.NewServeMux()
	registerRoutes(mux, api)
	for _, p := range []string{"/api/admin/instances/wf-1/reset", "/api/admin/tenants/" + uuid.NewString() + "/instances/wf-1/reset"} {
		if w := resetPost(mux, p, "reset", `{"generation":1,"step":2}`); w.Code != http.StatusNotFound {
			t.Errorf("%s with the admin API off: status %d, want 404", p, w.Code)
		}
	}
	enableAdminRoutes(t)
	if w := resetPost(mux, "/api/admin/instances/wf-1/reset", "reset", `{"generation":1,"step":2}`); w.Code != http.StatusOK {
		t.Errorf("the id-only family: status %d, want 200: %s", w.Code, w.Body.String())
	}
	found := 0
	for _, rt := range apiRouteInventory {
		for _, op := range rt.ops {
			if strings.HasSuffix(op.template, "/reset") && op.handlerName == "handleAdminReset" {
				found++
			}
		}
	}
	if found != 2 {
		t.Errorf("the route inventory has %d reset operations, want 2 (id-only and tenant-named)", found)
	}
}
