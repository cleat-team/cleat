package main

// cleat#4877, child C2: the workflow family's wire components and slots.
//
// Tier 1: no database, no environment, no skip. Every handler is driven through
// the real route table with a store double.
//
// # What these tests are for
//
// The document is generated, so a component that names the wrong shape, a slot
// that inlines a copy instead of referencing one, or a handler whose key set
// drifts from its component all produce a document that looks finished. Each
// test below is one of those failure modes, and the mechanisms are chosen so
// each can actually disagree:
//
//   - the DECODE-EQUALITY test drives each extraction and compares the served
//     body to a WRITTEN-OUT literal of today's JSON. Decoding the same type the
//     handler built from would prove nothing; the literal is what makes it
//     non-vacuous.
//   - the PROBE drives the three signal branches and FOUR StatusReplyWire users,
//     asserting each served key set EXACTLY and (for SignalReplyWire) that the
//     union equals the component's property set, so a rename in either
//     direction -- handler-side or component-side -- reds.
//   - the SLOT tests derive the family's operation set from the route entries
//     and compare it to a declared expectation per operation, so a
//     resolving-but-wrong $ref (cancel documented with RetryReplyWire) reds
//     where "the ref resolves" cannot see it.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// ---------------------------------------------------------------------------
// Fixtures
// ---------------------------------------------------------------------------

// familyStore is storeServing plus the hooks the family's read handlers need: a
// definition that exists (for the name-scoped routing/tags routes) and a run
// that exists (for the run-scoped ones). Individual cases override what they
// need.
func familyStore() *mockStore {
	ms := storeServing(engine.ExposureAuth, true)
	ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "running"}, nil
	}
	ms.listWorkflowDefsFn = func(_ context.Context, _ string) ([]engine.WorkflowDef, error) {
		return []engine.WorkflowDef{{Name: "wfd", Version: 1, Exposure: engine.ExposureAuth}}, nil
	}
	ms.getWorkflowDefFn = func(_ context.Context, _ string, _ int) (*engine.WorkflowDef, error) {
		return &engine.WorkflowDef{Name: "wfd", Version: 1, Exposure: engine.ExposureAuth}, nil
	}
	return ms
}

// familyAPI builds a server whose tenant-scoped store is st, through both the
// direct store and the factory the handlers actually use.
func familyAPI(st engine.WorkflowStore) *apiServer {
	api := newTestAPIServer(&mockStore{})
	api.store = st
	api.factory = &fakeStoreFactory{fallback: st}
	return api
}

// familyCall drives one request through the real router.
func familyCall(t *testing.T, api *apiServer, method, target, body string) (int, []byte) {
	t.Helper()
	mux := registerRoutes(http.NewServeMux(), api)
	var reader *strings.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	var req *http.Request
	if reader != nil {
		req = httptest.NewRequest(method, target, reader)
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// familyBody decodes a served body into any, which is the only form that can be
// compared to a written-out literal.
func familyBody(t *testing.T, b []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("the body is not JSON: %v: %s", err, b)
	}
	return v
}

func familyKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---------------------------------------------------------------------------
// 1. Completeness, and the expected response component per operation
// ---------------------------------------------------------------------------

// familyResponseShape is the declared 2XX body shape of one family operation.
// Exactly one field is set.
type familyResponseShape struct {
	ref      string   // one component $ref
	refArray string   // a JSON array of one component
	anyOf    []string // anyOf over component refs, in order
	stream   bool     // text/event-stream carrying the SSEStream $ref
}

// familyResponses is the operation -> response component mapping, DECLARED.
//
// It is a declaration rather than a derivation on purpose: the slot guards
// would otherwise accept any $ref that resolves, so `POST .../cancel`
// documented with RetryReplyWire would ship green. Naming the component per
// operation is the only assertion that can say "wrong but resolving".
var familyResponses = map[[2]string]familyResponseShape{
	{http.MethodGet, "/api/workflows/changes"}:                             {ref: "ChangeFeedPageWire"},
	{http.MethodGet, "/api/workflows/{id}"}:                                {anyOf: []string{"WorkflowInstanceWire", "QueryStateKeyWire"}},
	{http.MethodPost, "/api/workflows/{id}/signal"}:                        {ref: "SignalReplyWire"},
	{http.MethodPost, "/api/workflows/{id}/cancel"}:                        {ref: "SettleReplyWire"},
	{http.MethodPost, "/api/workflows/{id}/cancel-guarded"}:                {ref: "GuardedSettleReplyWire"},
	{http.MethodPost, "/api/workflows/{id}/retry"}:                         {ref: "RetryReplyWire"},
	{http.MethodGet, "/api/workflows/{id}/stream"}:                         {stream: true},
	{http.MethodGet, "/api/workflows/{id}/query"}:                          {anyOf: []string{"QueryStateKeyWire", "QueryStateMapWire"}},
	{http.MethodGet, "/api/workflows/{id}/dag"}:                            {ref: "DAGWire"},
	{http.MethodGet, "/api/workflows/{id}/promises"}:                       {refArray: "PromiseInfoWire"},
	{http.MethodGet, "/api/workflows/{id}/promises/{promise_id}"}:          {ref: "PromiseInfoWire"},
	{http.MethodPost, "/api/workflows/{id}/promises/{promise_id}/resolve"}: {ref: "StatusReplyWire"},
	{http.MethodPost, "/api/workflows/{id}/promises/{promise_id}/reject"}:  {ref: "StatusReplyWire"},
	{http.MethodGet, "/api/workflows/{name}/routing"}:                      {refArray: "RoutingRuleWire"},
	{http.MethodPost, "/api/workflows/{name}/routing"}:                     {ref: "RoutingWriteReplyWire"},
	{http.MethodDelete, "/api/workflows/{name}/routing/{rule_id}"}:         {ref: "StatusReplyWire"},
	{http.MethodGet, "/api/workflows/{name}/tags"}:                         {ref: "WorkflowTagsWire"},
	{http.MethodPut, "/api/workflows/{name}/tags"}:                         {ref: "TagWriteReplyWire"},
	{http.MethodDelete, "/api/workflows/{name}/tags/{tag}"}:                {ref: "StatusReplyWire"},
	{http.MethodGet, "/api/workflows/{id}/allowed-signals"}:                {ref: "AllowedSignalsWire"},
	{http.MethodPut, "/api/workflows/{id}/allowed-signals"}:                {ref: "AllowedSignalsWire"},
	{http.MethodPost, "/api/workflows/{id}/update/{name}"}:                 {ref: "UpdateReplyWire"},
	{http.MethodPost, "/api/dead-letters/{id}/reprocess"}:                  {ref: "ReprocessReplyWire"},
	{http.MethodPost, "/api/dead-letters/{id}/terminate"}:                  {ref: "SettleReplyWire"},
}

// familyOwedOps derives this child's operation set from the four route entries:
// every static operation except the four slots child C1 documented.
//
// Derived rather than listed, so an operation added to either family later is
// covered without an edit here. The one thing it cannot know is what a NEW
// operation should answer with -- which is why the table above is required, and
// a new operation with no row fails by name.
func familyOwedOps(t *testing.T) []*apiOperation {
	t.Helper()
	c1Owned := map[[2]string]bool{
		{http.MethodGet, "/api/workflows"}:               true,
		{http.MethodGet, "/api/workflows/{id}/terminal"}: true,
		{http.MethodGet, "/api/workflows/{id}/history"}:  true,
		{http.MethodGet, "/api/dead-letters"}:            true,
	}
	routes := []*apiRoute{workflowsSubtreeRoute, workflowsListRoute, deadLettersSubtreeRoute, deadLettersListRoute}
	var out []*apiOperation
	for _, rt := range routes {
		for _, op := range rt.ops {
			if op.dynamicFamily {
				continue
			}
			if c1Owned[[2]string{op.method, op.template}] {
				continue
			}
			out = append(out, op)
		}
	}
	if len(out) == 0 {
		t.Fatal("derived no workflow-family operations: the family walk is broken, so every assertion here is vacuous")
	}
	return out
}

// familySuccessSchema returns an operation's 2XX media type and body schema.
func familySuccessSchema(t *testing.T, op *apiOperation) (string, map[string]any) {
	t.Helper()
	slot, ok := op.responses["2XX"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s has no 2XX response slot", op.method, op.template)
	}
	content, ok := slot["content"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s 2XX response has no content", op.method, op.template)
	}
	if len(content) != 1 {
		t.Fatalf("%s %s 2XX content carries %d media types, want 1", op.method, op.template, len(content))
	}
	for media, entry := range content {
		body, _ := entry.(map[string]any)
		schema, ok := body["schema"].(map[string]any)
		if !ok {
			t.Fatalf("%s %s 2XX response has no schema", op.method, op.template)
		}
		return media, schema
	}
	panic("unreachable")
}

// TestEveryWorkflowFamilyOperationDocumentsItsBody is the completeness
// predicate AND the per-operation component assertion.
//
// Two failures it exists for, and they are different: an operation with no 2XX
// body at all (a slot never filled), and an operation whose 2XX body names the
// WRONG component -- which every "the $ref resolves" check accepts.
func TestEveryWorkflowFamilyOperationDocumentsItsBody(t *testing.T) {
	owed := familyOwedOps(t)
	seen := map[[2]string]bool{}

	for _, op := range owed {
		op := op
		key := [2]string{op.method, op.template}
		want, declared := familyResponses[key]
		if !declared {
			t.Errorf("%s %s is served by the workflow family and has no declared response component. "+
				"Add a row to familyResponses naming the component it answers with.", op.method, op.template)
			continue
		}
		seen[key] = true

		t.Run(op.method+" "+op.template, func(t *testing.T) {
			media, schema := familySuccessSchema(t, op)
			switch {
			case want.ref != "":
				if media != "application/json" {
					t.Fatalf("media type is %q, want application/json", media)
				}
				assertSchemaIsRef(t, schema, want.ref)
			case want.refArray != "":
				if media != "application/json" {
					t.Fatalf("media type is %q, want application/json", media)
				}
				inner, _ := schema["items"].(map[string]any)
				if schema["type"] != "array" || inner == nil {
					t.Fatalf("schema is %v, want a JSON array", schema)
				}
				assertSchemaIsRef(t, inner, want.refArray)
			case len(want.anyOf) > 0:
				if media != "application/json" {
					t.Fatalf("media type is %q, want application/json", media)
				}
				assertSchemaIsAnyOf(t, schema, want.anyOf)
			case want.stream:
				if media != "text/event-stream" {
					t.Fatalf("media type is %q, want text/event-stream", media)
				}
				assertSchemaIsRef(t, schema, "SSEStream")
			default:
				t.Fatalf("familyResponses row for %s %s declares no shape", op.method, op.template)
			}
		})
	}

	// The inverse: an expectation for an operation that no longer exists is
	// inert, so it silently stops checking anything.
	for key := range familyResponses {
		if !seen[key] {
			t.Errorf("familyResponses declares a response for %s %s, which no workflow-family operation serves",
				key[0], key[1])
		}
	}
}

func assertSchemaIsRef(t *testing.T, schema map[string]any, name string) {
	t.Helper()
	want := map[string]any{"$ref": "#/components/schemas/" + name}
	if !reflect.DeepEqual(schema, want) {
		t.Errorf("schema is %v, want exactly a $ref to %s -- an inlined copy would drift and stay green", schema, name)
	}
}

func assertSchemaIsAnyOf(t *testing.T, schema map[string]any, names []string) {
	t.Helper()
	branches, ok := schema["anyOf"].([]any)
	if !ok || len(schema) != 1 {
		t.Fatalf("schema is %v, want exactly one anyOf", schema)
	}
	if len(branches) != len(names) {
		t.Fatalf("anyOf has %d branches, want %d (%v)", len(branches), len(names), names)
	}
	for i, name := range names {
		branch, _ := branches[i].(map[string]any)
		assertSchemaIsRef(t, branch, name)
	}
}

// ---------------------------------------------------------------------------
// 2. Request mirrors: the required lists
// ---------------------------------------------------------------------------

// TestTheRequestMirrorsRequiredLists pins each request component's required
// list, which is where rule (b)'s requiredness actually lands.
//
// The lists are what the HANDLER enforces, not what the fields' tags suggest:
// SignalRequest.payload carries no omitempty and is still optional, because the
// handler accepts an empty one. A nil entry means "no required field", which is
// what the emitter produces when no field carries cleat:"required".
func TestTheRequestMirrorsRequiredLists(t *testing.T) {
	want := map[string][]string{
		"SignalRequest":                  {"signal_name"},
		"CancelRequest":                  nil,
		"CancelGuardedRequest":           {"incarnation"},
		"PromiseResolveRequest":          nil,
		"PromiseRejectRequest":           nil,
		"RoutingRuleRequest":             {"target_version"},
		"TagSetRequest":                  {"tag", "version"},
		"AllowedSignalsRequest":          nil,
		"TerminateDeadLetterRequestWire": nil,
	}
	if len(want) == 0 {
		t.Fatal("the table is empty, so it checks nothing")
	}
	for name, expected := range want {
		got, _ := componentSchema(name)["required"].([]string)
		if !reflect.DeepEqual(got, expected) {
			t.Errorf("%s requires %v, want %v", name, got, expected)
		}
	}
}

// ---------------------------------------------------------------------------
// 3. requestBody.required, keyed to the decode helper
// ---------------------------------------------------------------------------

// TestTheRequestBodiesAreRequiredWhereAnAbsentBodyIsRefused is the guard for
// the one OpenAPI default that is wrong for most of this family: requestBody
// defaults to required:false, and publishing that on an operation whose handler
// 400s an absent body tells a client it may omit something it may not.
//
// The predicate is the DECODE HELPER, not "has a body":
// decodeJSONBody refuses an absent body (required:true);
// decodeOptionalJSONBody accepts one (required:false); the update handler reads
// raw bytes and treats empty as {} (required:false); and the four operations
// that decode nothing carry no requestBody at all.
var familyRequestBodies = map[[2]string]*bool{
	{http.MethodPost, "/api/workflows/{id}/signal"}:                        boolPtr(true),
	{http.MethodPost, "/api/workflows/{id}/cancel"}:                        boolPtr(true),
	{http.MethodPost, "/api/workflows/{id}/cancel-guarded"}:                boolPtr(true),
	{http.MethodPost, "/api/workflows/{id}/promises/{promise_id}/resolve"}: boolPtr(true),
	{http.MethodPost, "/api/workflows/{id}/promises/{promise_id}/reject"}:  boolPtr(true),
	{http.MethodPost, "/api/workflows/{name}/routing"}:                     boolPtr(true),
	{http.MethodPut, "/api/workflows/{name}/tags"}:                         boolPtr(true),
	{http.MethodPut, "/api/workflows/{id}/allowed-signals"}:                boolPtr(true),
	{http.MethodPost, "/api/dead-letters/{id}/terminate"}:                  boolPtr(false),
	{http.MethodPost, "/api/workflows/{id}/update/{name}"}:                 boolPtr(false),

	// The operations that decode no body at all.
	{http.MethodGet, "/api/workflows/changes"}:                     nil,
	{http.MethodGet, "/api/workflows/{id}"}:                        nil,
	{http.MethodPost, "/api/workflows/{id}/retry"}:                 nil,
	{http.MethodGet, "/api/workflows/{id}/stream"}:                 nil,
	{http.MethodGet, "/api/workflows/{id}/query"}:                  nil,
	{http.MethodGet, "/api/workflows/{id}/dag"}:                    nil,
	{http.MethodGet, "/api/workflows/{id}/promises"}:               nil,
	{http.MethodGet, "/api/workflows/{id}/promises/{promise_id}"}:  nil,
	{http.MethodGet, "/api/workflows/{name}/routing"}:              nil,
	{http.MethodDelete, "/api/workflows/{name}/routing/{rule_id}"}: nil,
	{http.MethodGet, "/api/workflows/{name}/tags"}:                 nil,
	{http.MethodDelete, "/api/workflows/{name}/tags/{tag}"}:        nil,
	{http.MethodGet, "/api/workflows/{id}/allowed-signals"}:        nil,
	{http.MethodPost, "/api/dead-letters/{id}/reprocess"}:          nil,
}

func boolPtr(b bool) *bool { return &b }

func TestTheRequestBodiesAreRequiredWhereAnAbsentBodyIsRefused(t *testing.T) {
	owed := familyOwedOps(t)
	if len(owed) != len(familyRequestBodies) {
		t.Errorf("the family serves %d operations and the table declares %d; a new operation must state "+
			"whether it takes a body", len(owed), len(familyRequestBodies))
	}
	seen := map[[2]string]bool{}
	for _, op := range owed {
		op := op
		key := [2]string{op.method, op.template}
		want, declared := familyRequestBodies[key]
		if !declared {
			t.Errorf("%s %s has no declared requestBody expectation", op.method, op.template)
			continue
		}
		seen[key] = true
		if want == nil {
			if op.requestBody != nil {
				t.Errorf("%s %s documents a requestBody, but its handler decodes no body: %v",
					op.method, op.template, op.requestBody)
			}
			continue
		}
		body, ok := op.requestBody.(map[string]any)
		if !ok {
			t.Errorf("%s %s has no requestBody; want one with required:%v", op.method, op.template, *want)
			continue
		}
		if body["required"] != *want {
			t.Errorf("%s %s requestBody.required is %v, want %v", op.method, op.template,
				body["required"], *want)
		}
	}
	// The inverse, as in the response table: an expectation for an operation no
	// longer served is inert and silently checks nothing.
	for key := range familyRequestBodies {
		if !seen[key] {
			t.Errorf("familyRequestBodies declares a body expectation for %s %s, which no workflow-family "+
				"operation serves", key[0], key[1])
		}
	}
}

// ---------------------------------------------------------------------------
// 4. The extracted bodies, against written-out literals
// ---------------------------------------------------------------------------

// TestTheWorkflowFamilyResponsesMatchWrittenOutBodies drives every handler whose
// reply this child extracted and compares the served body to a literal of
// TODAY's JSON.
//
// No test here compares raw BYTES, and that is a fact about the extraction, not
// a shortcut: every extraction in this family turned a map into a struct (or a
// bare map into a named map), and encoding/json sorts map keys while it
// marshals struct fields in declaration order. So the requirement is
// decode-equality, asserted below, and the PR body says so.
func TestTheWorkflowFamilyResponsesMatchWrittenOutBodies(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	stamp := t0.Format(time.RFC3339Nano)

	type bodyCase struct {
		name     string
		method   string
		target   string
		body     string
		setup    func(*mockStore) engine.WorkflowStore
		want     any
		wantCode int // 0 means 200
		check    func(*testing.T, any)
	}

	cases := []bodyCase{
		{
			name: "cancel, acted where addressed", method: http.MethodPost,
			target: "/api/workflows/wf-1/cancel", body: `{}`,
			setup: func(ms *mockStore) engine.WorkflowStore {
				return &settleReceiptMock{mockStore: ms, receipt: engine.SettleReceipt{SettledRun: "wf-1"}}
			},
			want: map[string]any{"status": "cancellation_requested"},
		},
		{
			name: "cancel, forwarded", method: http.MethodPost,
			target: "/api/workflows/wf-1/cancel", body: `{}`,
			setup: func(ms *mockStore) engine.WorkflowStore {
				return &settleReceiptMock{mockStore: ms,
					receipt: engine.SettleReceipt{SettledRun: "wf-end", Forwarded: true}}
			},
			want: map[string]any{
				"status": "cancellation_requested", "workflow_id": "wf-end", "forwarded_from": "wf-1",
			},
		},
		{
			name: "cancel, pre-emptive", method: http.MethodPost,
			target: "/api/workflows/wf-1/cancel", body: `{"preemptive":true}`,
			setup: func(ms *mockStore) engine.WorkflowStore {
				return &settleReceiptMock{mockStore: ms, receipt: engine.SettleReceipt{SettledRun: "wf-1"}}
			},
			want: map[string]any{"status": "cancelled"},
		},
		{
			name: "terminate, acted where addressed", method: http.MethodPost,
			target: "/api/dead-letters/wf-1/terminate",
			setup: func(ms *mockStore) engine.WorkflowStore {
				return &settleReceiptMock{mockStore: ms, receipt: engine.SettleReceipt{SettledRun: "wf-1"}}
			},
			want: map[string]any{"status": "terminated"},
		},
		{
			name: "terminate, forwarded", method: http.MethodPost,
			target: "/api/dead-letters/wf-1/terminate",
			setup: func(ms *mockStore) engine.WorkflowStore {
				return &settleReceiptMock{mockStore: ms,
					receipt: engine.SettleReceipt{SettledRun: "wf-end", Forwarded: true}}
			},
			want: map[string]any{
				"status": "terminated", "workflow_id": "wf-end", "forwarded_from": "wf-1",
			},
		},
		{
			name: "retry", method: http.MethodPost, target: "/api/workflows/wf-1/retry",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
					return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "dead_lettered"}, nil
				}
				return ms
			},
			want: map[string]any{"id": "wf-1", "status": "retried"},
		},
		{
			name: "routing list", method: http.MethodGet, target: "/api/workflows/wfd/routing",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.getRoutingRulesFn = func(_ context.Context, _ string) ([]engine.RoutingRule, error) {
					return []engine.RoutingRule{
						{ID: "r1", WorkflowName: "wfd", TargetVersion: 2, Weight: 0.5},
						{ID: "r2", WorkflowName: "wfd", TargetVersion: 3, Weight: 1},
					}, nil
				}
				return ms
			},
			want: []any{
				map[string]any{"id": "r1", "workflow_name": "wfd", "target_version": float64(2), "weight": 0.5},
				map[string]any{"id": "r2", "workflow_name": "wfd", "target_version": float64(3), "weight": float64(1)},
			},
		},
		{
			name: "routing write, weight omitted means 1.0", method: http.MethodPost,
			target: "/api/workflows/wfd/routing", body: `{"target_version":2}`,
			want:     map[string]any{"workflow_name": "wfd", "target_version": float64(2), "weight": float64(1)},
			wantCode: http.StatusCreated,
		},
		{
			name: "routing write, explicit weight", method: http.MethodPost,
			target: "/api/workflows/wfd/routing", body: `{"target_version":2,"weight":0.25}`,
			want:     map[string]any{"workflow_name": "wfd", "target_version": float64(2), "weight": 0.25},
			wantCode: http.StatusCreated,
		},
		{
			name: "routing remove", method: http.MethodDelete, target: "/api/workflows/wfd/routing/r1",
			want: map[string]any{"status": "removed"},
		},
		{
			name: "tags list", method: http.MethodGet, target: "/api/workflows/wfd/tags",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.getWorkflowTagsFn = func(_ context.Context, _ string) (map[string]int, error) {
					return map[string]int{"stable": 1, "canary": 2}, nil
				}
				return ms
			},
			want: map[string]any{"stable": float64(1), "canary": float64(2)},
		},
		{
			name: "tags list, none is an object not null", method: http.MethodGet,
			target: "/api/workflows/wfd/tags",
			want:   map[string]any{},
		},
		{
			name: "tag write", method: http.MethodPut, target: "/api/workflows/wfd/tags",
			body: `{"tag":"stable","version":1}`,
			want: map[string]any{"workflow_name": "wfd", "tag": "stable", "version": float64(1)},
		},
		{
			name: "tag remove", method: http.MethodDelete, target: "/api/workflows/wfd/tags/stable",
			want: map[string]any{"status": "removed"},
		},
		{
			name: "allowed signals get", method: http.MethodGet,
			target: "/api/workflows/wf-1/allowed-signals",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.getAllowedSignalCallersFn = func(_ context.Context, _ string) ([]string, error) {
					return []string{"*"}, nil
				}
				return ms
			},
			want: map[string]any{"allowed_signals": []any{"*"}},
		},
		{
			name: "allowed signals put", method: http.MethodPut,
			target: "/api/workflows/wf-1/allowed-signals",
			body:   `{"allowed_signals":["*","ci"]}`,
			want:   map[string]any{"allowed_signals": []any{"*", "ci"}},
		},
		{
			name: "dag", method: http.MethodGet, target: "/api/workflows/wf-1/dag",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.loadDAGSpecFn = func(_ context.Context, _ string, _ int) (json.RawMessage, error) {
					return json.RawMessage(`{"tasks":[]}`), nil
				}
				return ms
			},
			want: map[string]any{"workflow_id": "wf-1", "dag": map[string]any{"tasks": []any{}}},
		},
		{
			name: "query state, no key", method: http.MethodGet,
			target: "/api/workflows/wf-1/query",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.listQueryStateFn = func(_ context.Context, _ string) (map[string]string, error) {
					return map[string]string{"a": "1"}, nil
				}
				return ms
			},
			want: map[string]any{"state": map[string]any{"a": "1"}},
		},
		{
			name: "query state, one key", method: http.MethodGet,
			target: "/api/workflows/wf-1/query?key=k",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.getQueryStateFn = func(_ context.Context, _, _ string) (string, error) { return "v", nil }
				return ms
			},
			want: map[string]any{"key": "k", "value": "v"},
		},
		{
			name: "get workflow, ?key= non-empty", method: http.MethodGet,
			target: "/api/workflows/wf-1?key=k",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.getQueryStateFn = func(_ context.Context, _, _ string) (string, error) { return "v", nil }
				return ms
			},
			want: map[string]any{"key": "k", "value": "v"},
		},
		{
			name: "query state, no key, with a version", method: http.MethodGet,
			target: "/api/workflows/wf-1/query",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.listQueryStateFn = func(_ context.Context, _ string) (map[string]string, error) {
					return map[string]string{"a": "1"}, nil
				}
				ms.readQueryStateVersionFn = func(_ context.Context, _ string) (engine.QueryStateVersionInfo, bool, error) {
					return engine.QueryStateVersionInfo{Version: 7, Status: "running"}, true, nil
				}
				return ms
			},
			want: map[string]any{
				"state":         map[string]any{"a": "1"},
				"state_version": float64(7),
			},
		},
		{
			name: "promises list", method: http.MethodGet,
			target: "/api/workflows/wf-1/promises",
			setup: func(ms *mockStore) engine.WorkflowStore {
				ms.listPromisesFn = func(_ context.Context, _ string) ([]engine.PromiseInfo, error) {
					return []engine.PromiseInfo{{
						PromiseID: "p-1", PromiseName: "update:u", Status: "pending", CreatedAt: t0,
					}}, nil
				}
				return ms
			},
			want: []any{map[string]any{
				"promise_id": "p-1", "promise_name": "update:u", "status": "pending", "created_at": stamp,
			}},
		},
		{
			name: "change feed page", method: http.MethodGet,
			target: "/api/workflows/changes?def_name=wfd&after=latest",
			setup: func(ms *mockStore) engine.WorkflowStore {
				return &feedStore{mockStore: ms, readFn: func(_ context.Context, _ engine.ChangeFeedRead) (engine.ChangeFeedPage, error) {
					status := "done"
					return engine.ChangeFeedPage{
						Rows: []engine.ChangeFeedRow{{
							RunID: "wf-1", ChangeSeq: 5, Status: &status, Kind: "changed",
							ChangedAt: t0, State: map[string]string{"a": "1"},
						}},
						Next: engine.ChangeFeedCursor{Epoch: "e1"},
					}, nil
				}}
			},
			check: func(t *testing.T, got any) {
				t.Helper()
				body, ok := got.(map[string]any)
				if !ok {
					t.Fatalf("the page is %T, not an object", got)
				}
				want := []any{map[string]any{
					"run_id": "wf-1", "change_seq": float64(5), "state_version": nil,
					"status": "done", "created_at": nil, "changed_at": stamp,
					"kind": "changed", "state": map[string]any{"a": "1"},
				}}
				if !reflect.DeepEqual(body["changes"], want) {
					t.Errorf("changes is %v, want %v", body["changes"], want)
				}
				// The cursor is an opaque derived token; its VALUE is not this
				// test's subject, but its presence is -- a page with no next
				// cursor cannot be paged.
				if next, _ := body["next"].(string); next == "" {
					t.Error("the page carries no next cursor")
				}
				if len(body) != 2 {
					t.Errorf("the page carries %v, want exactly {changes, next}", familyKeys(body))
				}
			},
		},
		{
			name: "update accepted", method: http.MethodPost,
			target: "/api/workflows/wf-1/update/u", body: `{"k":"v"}`,
			wantCode: http.StatusAccepted,
			check: func(t *testing.T, got any) {
				t.Helper()
				body, ok := got.(map[string]any)
				if !ok {
					t.Fatalf("the update reply is %T, not an object", got)
				}
				// The promise id is generated per call, so it cannot appear in a
				// literal; the KEY SET and the type can, and those are what the
				// component declares.
				if keys := familyKeys(body); !reflect.DeepEqual(keys, []string{"promise_id"}) {
					t.Errorf("the update reply carries %v, want exactly [promise_id]", keys)
				}
				if id, _ := body["promise_id"].(string); id == "" {
					t.Error("promise_id is not a non-empty string")
				}
			},
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			ms := familyStore()
			st := engine.WorkflowStore(ms)
			if tc.setup != nil {
				st = tc.setup(ms)
			}
			api := familyAPI(st)
			code, raw := familyCall(t, api, tc.method, tc.target, tc.body)
			wantCode := tc.wantCode
			if wantCode == 0 {
				wantCode = http.StatusOK
			}
			if code != wantCode {
				t.Fatalf("%s %s answered %d, want %d: %s", tc.method, tc.target, code, wantCode, raw)
			}
			got := familyBody(t, raw)
			if tc.check != nil {
				tc.check(t, got)
				return
			}
			if !reflect.DeepEqual(got, tc.want) {
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(tc.want)
				t.Errorf("%s %s served\n  %s\nwant\n  %s", tc.method, tc.target, gotJSON, wantJSON)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 5. The hand-declared replies
// ---------------------------------------------------------------------------

// signalProbe drives one signal and returns the served body.
func signalProbe(t *testing.T, st engine.WorkflowStore) map[string]any {
	t.Helper()
	api := familyAPI(st)
	code, raw := familyCall(t, api, http.MethodPost, "/api/workflows/wf-1/signal",
		`{"signal_name":"approve"}`)
	if code != http.StatusOK {
		t.Fatalf("signal answered %d, want 200: %s", code, raw)
	}
	body, ok := familyBody(t, raw).(map[string]any)
	if !ok {
		t.Fatalf("the signal reply is not an object: %s", raw)
	}
	return body
}

// TestTheHandDeclaredRepliesServeOnlyComponentProperties is the probe for the
// three components no handler is compiled against: SignalReplyWire,
// ReprocessReplyWire, and the shared StatusReplyWire.
//
// SIGNALREPLYWire IS DRIVEN ON ALL THREE BRANCHES, and that is the point. One
// representative call serves only what its branch emits -- a delivered signal
// carries {status, idempotent_replay} while run_status/detail come from the
// stored branch and workflow_id/forwarded_from from the forwarded one -- so a
// single-call probe would leave four of the six properties unguarded. Each
// branch's key set is asserted EXACTLY, and the union is asserted equal to the
// component's property set:
//
//   - a handler-side rename reds, because the branch that serves the key no
//     longer matches its exact set;
//   - a component-side rename reds, because that branch's served key is no
//     longer a property (and the union falls short of it);
//   - a component property no branch emits reds, because the union falls short.
//
// What the probe does NOT cover is value semantics -- idempotent_replay's
// true/false meaning, detail's wording. That remainder is stated in the PR body
// rather than tightened into a value assertion for every branch.
func TestTheHandDeclaredRepliesServeOnlyComponentProperties(t *testing.T) {
	properties := func(name string) map[string]any {
		t.Helper()
		props, ok := componentSchema(name)["properties"].(map[string]any)
		if !ok {
			t.Fatalf("%s has no properties", name)
		}
		return props
	}
	propertyNames := func(name string) []string {
		t.Helper()
		names := make([]string, 0)
		for k := range properties(name) {
			names = append(names, k)
		}
		sort.Strings(names)
		return names
	}

	t.Run("SignalReplyWire", func(t *testing.T) {
		// Delivered: the target run is open, so the store accepted the signal.
		delivered := signalProbe(t, func() engine.WorkflowStore {
			ms := familyStore()
			ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
				return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "running"}, nil
			}
			return ms
		}())

		// Stored: the target is settled but re-drivable, so the signal is kept
		// and the reply says so.
		stored := signalProbe(t, func() engine.WorkflowStore {
			ms := familyStore()
			ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
				return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "failed"}, nil
			}
			return ms
		}())

		// Forwarded: the addressed run continued as new, so the signal went to
		// the end of its chain.
		forwarded := signalProbe(t, func() engine.WorkflowStore {
			ms := familyStore()
			ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
				return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "running"}, nil
			}
			return &receiptStore{mockStore: ms,
				receipt: engine.SignalReceipt{DeliveredTo: "wf-end", Forwarded: true}}
		}())

		cases := []struct {
			branch string
			body   map[string]any
			want   []string
		}{
			{"delivered", delivered, []string{"idempotent_replay", "status"}},
			{"stored", stored, []string{"detail", "idempotent_replay", "run_status", "status"}},
			{"forwarded", forwarded, []string{"forwarded_from", "idempotent_replay", "status", "workflow_id"}},
		}
		union := map[string]bool{}
		for _, c := range cases {
			if got := familyKeys(c.body); !reflect.DeepEqual(got, c.want) {
				t.Errorf("the %s branch serves %v, want exactly %v", c.branch, got, c.want)
			}
			// The direction the contract states: every served key is a
			// component property. The exact-set assertion above would also
			// catch a rename, but not a key that happens to match the literal
			// while the component no longer declares it.
			for k := range c.body {
				if _, ok := properties("SignalReplyWire")[k]; !ok {
					t.Errorf("the %s branch serves key %q, which is not a SignalReplyWire property",
						c.branch, k)
				}
			}
			for _, k := range c.want {
				union[k] = true
			}
		}
		unionNames := make([]string, 0, len(union))
		for k := range union {
			unionNames = append(unionNames, k)
		}
		sort.Strings(unionNames)
		if !reflect.DeepEqual(unionNames, propertyNames("SignalReplyWire")) {
			t.Errorf("the branches serve %v but SignalReplyWire declares %v: a property no branch emits, "+
				"or a branch emitting a key the component does not declare",
				unionNames, propertyNames("SignalReplyWire"))
		}
	})

	t.Run("ReprocessReplyWire", func(t *testing.T) {
		// BOTH branches, because the handler builds the reply twice -- once for
		// a fresh re-drive and once for an absorbed replay -- and a name-only
		// probe of one would leave the other unguarded. That is not
		// hypothetical: a rename in the replay branch passed a single-branch
		// version of this probe.
		branches := []struct {
			name          string
			alreadyExists bool
		}{
			{"fresh re-drive", false},
			{"absorbed replay", true},
		}
		want := []string{"id", "idempotent_replay"}
		for _, branch := range branches {
			branch := branch
			t.Run(branch.name, func(t *testing.T) {
				ms := familyStore()
				ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
					return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "dead_lettered"}, nil
				}
				ms.startNewRunFn = func(_ context.Context, _, _ string, _ int, _ json.RawMessage, _, _ string, _ int) (string, bool, error) {
					return "wf-new", branch.alreadyExists, nil
				}
				api := familyAPI(ms)
				code, raw := familyCall(t, api, http.MethodPost, "/api/dead-letters/wf-1/reprocess", "")
				if code != http.StatusCreated {
					t.Fatalf("reprocess answered %d, want 201: %s", code, raw)
				}
				body, _ := familyBody(t, raw).(map[string]any)
				if got := familyKeys(body); !reflect.DeepEqual(got, want) {
					t.Errorf("the %s branch serves %v, want exactly %v", branch.name, got, want)
				}
				if body["idempotent_replay"] != branch.alreadyExists {
					t.Errorf("the %s branch reports idempotent_replay=%v, want %v",
						branch.name, body["idempotent_replay"], branch.alreadyExists)
				}
			})
		}
		if got := propertyNames("ReprocessReplyWire"); !reflect.DeepEqual(got, want) {
			t.Errorf("ReprocessReplyWire declares %v, want exactly %v", got, want)
		}
	})

	t.Run("StatusReplyWire", func(t *testing.T) {
		// The four users in this family. Each answer is exactly {status}, and
		// the value is pinned too -- a key-set assertion alone would accept
		// {"status":""}.
		cases := []struct {
			name, method, target, wantStatus string
		}{
			{"resolve", http.MethodPost, "/api/workflows/wf-1/promises/p-1/resolve", "resolved"},
			{"reject", http.MethodPost, "/api/workflows/wf-1/promises/p-1/reject", "rejected"},
			{"routing DELETE", http.MethodDelete, "/api/workflows/wfd/routing/r1", "removed"},
			{"tags DELETE", http.MethodDelete, "/api/workflows/wfd/tags/stable", "removed"},
		}
		for _, c := range cases {
			c := c
			t.Run(c.name, func(t *testing.T) {
				api := familyAPI(familyStore())
				code, raw := familyCall(t, api, c.method, c.target, `{}`)
				if code != http.StatusOK {
					t.Fatalf("%s answered %d, want 200: %s", c.name, code, raw)
				}
				body, _ := familyBody(t, raw).(map[string]any)
				if got := familyKeys(body); !reflect.DeepEqual(got, []string{"status"}) {
					t.Errorf("%s serves %v, want exactly [status]", c.name, got)
				}
				if body["status"] != c.wantStatus {
					t.Errorf("%s serves status=%v, want %q", c.name, body["status"], c.wantStatus)
				}
			})
		}
		if got := propertyNames("StatusReplyWire"); !reflect.DeepEqual(got, []string{"status"}) {
			t.Errorf("StatusReplyWire declares %v, want exactly [status]", got)
		}
	})
}

// ---------------------------------------------------------------------------
// 6. Response headers
// ---------------------------------------------------------------------------

// familyDocumentedHeaders returns the headers a slot documents, and whether each
// one is required.
func familyDocumentedHeaders(t *testing.T, method, template string) map[string]bool {
	t.Helper()
	op := findStaticOp(t, method, template)
	slot, ok := op.responses["2XX"].(map[string]any)
	if !ok {
		t.Fatalf("%s %s has no 2XX slot", method, template)
	}
	out := map[string]bool{}
	headers, _ := slot["headers"].(map[string]any)
	for name, raw := range headers {
		header, _ := raw.(map[string]any)
		out[name] = header["required"] == true
	}
	return out
}

// TestTheWorkflowFamilyDocumentedHeadersAreServed is C2's half of the header
// predicate: every header a handler in this family sets on a 2XX response is
// documented, and every documented header is one the handler can set.
//
// The two directions are not symmetric, and that is the header's own semantics:
// a header documented required:true must be served on every 2XX; one documented
// required:false may be absent on the branch that does not produce it. So for a
// CONDITIONAL header the assertion is "served when produced, absent when not,
// and never documented required", while for an UNCONDITIONAL one it is exact
// both ways.
func TestTheWorkflowFamilyDocumentedHeadersAreServed(t *testing.T) {
	versioned := func(ms *mockStore) {
		ms.readQueryStateVersionFn = func(_ context.Context, _ string) (engine.QueryStateVersionInfo, bool, error) {
			return engine.QueryStateVersionInfo{Version: 7, Status: "running"}, true, nil
		}
	}

	t.Run("stream documents its three unconditional headers", func(t *testing.T) {
		ms := familyStore()
		// A TERMINAL run, so the handler emits `end` and returns after writing
		// the headers. mockStore implements LoadStreamChunksAfter, so a running
		// run would send the handler into the poll loop and this test would
		// hang rather than measure anything -- which is how it was found.
		ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
			return &engine.WorkflowInstance{ID: id, DefName: "wfd", DefVersion: 1, Status: "done"}, nil
		}
		api := familyAPI(ms)
		rec := newSSERecorder()
		mux := registerRoutes(http.NewServeMux(), api)
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1/stream", nil))
		if rec.status() != http.StatusOK {
			t.Fatalf("the stream answered %d, want 200", rec.status())
		}
		documented := familyDocumentedHeaders(t, http.MethodGet, "/api/workflows/{id}/stream")
		for _, name := range []string{"Cache-Control", "Connection", "X-Accel-Buffering"} {
			required, present := documented[name]
			if !present {
				t.Errorf("the stream slot does not document %q, which the handler sets", name)
				continue
			}
			if !required {
				t.Errorf("the stream slot documents %q optional, but the handler sets it unconditionally", name)
			}
			if rec.Header().Get(name) == "" {
				t.Errorf("the document promises %q on the stream, but the handler did not set it", name)
			}
		}
		// The one recorded exclusion, asserted positively so it cannot turn
		// into an accidental omission: content-type is expressed by the
		// response's content key, not by a Header Object.
		if _, documented := documented["Content-Type"]; documented {
			t.Error("the stream slot documents Content-Type as a header; OpenAPI expresses the media type through content")
		}
		if got := rec.Header().Get("Content-Type"); got != "text/event-stream" {
			t.Errorf("the stream's Content-Type is %q, want text/event-stream", got)
		}
		if len(documented) != 3 {
			t.Errorf("the stream slot documents %v, want exactly the three SSE headers", documented)
		}
		// The other direction for the stream: any OTHER header the handler sets
		// must be documented too. Content-Type is the one recorded exclusion.
		for name := range rec.Header() {
			if name == "Content-Type" {
				continue
			}
			if _, ok := documented[name]; !ok {
				t.Errorf("the stream sets header %q, which the document does not describe", name)
			}
		}
	})

	t.Run("X-Run-Status is served on a pending promise and conditional", func(t *testing.T) {
		ms := familyStore()
		versioned(ms)
		ms.listPromisesFn = func(_ context.Context, _ string) ([]engine.PromiseInfo, error) {
			return []engine.PromiseInfo{{PromiseID: "p-1", Status: "pending"}}, nil
		}
		api := familyAPI(ms)
		rec := httptest.NewRecorder()
		mux := registerRoutes(http.NewServeMux(), api)
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1/promises/p-1", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("promise read answered %d, want 200: %s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("X-Run-Status"); got != "running" {
			t.Errorf("a pending promise carried X-Run-Status=%q, want the run's status", got)
		}
		documented := familyDocumentedHeaders(t, http.MethodGet, "/api/workflows/{id}/promises/{promise_id}")
		required, present := documented["X-Run-Status"]
		if !present {
			t.Fatal("the promise slot does not document X-Run-Status, which the handler sets")
		}
		if required {
			t.Error("X-Run-Status is documented required, but the handler sends it only on a pending promise")
		}
	})

	t.Run("X-Run-Status is absent on a settled promise, as required:false allows", func(t *testing.T) {
		ms := familyStore()
		versioned(ms)
		ms.listPromisesFn = func(_ context.Context, _ string) ([]engine.PromiseInfo, error) {
			return []engine.PromiseInfo{{PromiseID: "p-1", Status: "resolved"}}, nil
		}
		api := familyAPI(ms)
		rec := httptest.NewRecorder()
		mux := registerRoutes(http.NewServeMux(), api)
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/workflows/wf-1/promises/p-1", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("promise read answered %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("X-Run-Status"); got != "" {
			t.Errorf("a settled promise carries X-Run-Status=%q; the handler sends it only while pending", got)
		}
	})

	t.Run("X-State-Version is served where the store reports one", func(t *testing.T) {
		slots := []struct{ name, method, template, target string }{
			{"query, no key", http.MethodGet, "/api/workflows/{id}/query", "/api/workflows/wf-1/query"},
			{"query, one key", http.MethodGet, "/api/workflows/{id}/query", "/api/workflows/wf-1/query?key=k"},
			{"get workflow, ?key=", http.MethodGet, "/api/workflows/{id}", "/api/workflows/wf-1?key=k"},
		}
		for _, slot := range slots {
			slot := slot
			t.Run(slot.name, func(t *testing.T) {
				ms := familyStore()
				versioned(ms)
				api := familyAPI(ms)
				rec := httptest.NewRecorder()
				mux := registerRoutes(http.NewServeMux(), api)
				mux.ServeHTTP(rec, httptest.NewRequest(slot.method, slot.target, nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("%s answered %d, want 200", slot.target, rec.Code)
				}
				documented := familyDocumentedHeaders(t, slot.method, slot.template)
				required, present := documented["X-State-Version"]
				if !present {
					t.Fatalf("%s does not document X-State-Version, which the handler sets", slot.template)
				}
				if required {
					t.Errorf("X-State-Version is documented required, but the handler sends it only "+
						"when the store keeps a version (%s)", slot.template)
				}
				if got := rec.Header().Get("X-State-Version"); got != "7" {
					t.Errorf("%s answered X-State-Version=%q, want 7", slot.target, got)
				}
			})
		}
	})

	t.Run("X-State-Version is absent without a version, and no header escapes the document", func(t *testing.T) {
		cases := []struct{ name, method, template, target string }{
			{"query, no version", http.MethodGet, "/api/workflows/{id}/query", "/api/workflows/wf-1/query"},
			{"get workflow, run branch", http.MethodGet, "/api/workflows/{id}", "/api/workflows/wf-1"},
		}
		for _, c := range cases {
			c := c
			t.Run(c.name, func(t *testing.T) {
				api := familyAPI(familyStore())
				rec := httptest.NewRecorder()
				mux := registerRoutes(http.NewServeMux(), api)
				mux.ServeHTTP(rec, httptest.NewRequest(c.method, c.target, nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("%s answered %d, want 200: %s", c.target, rec.Code, rec.Body.String())
				}
				documented := familyDocumentedHeaders(t, c.method, c.template)
				for name := range rec.Header() {
					if !strings.HasPrefix(name, "X-") {
						continue
					}
					if _, ok := documented[name]; !ok {
						t.Errorf("%s sets header %q, which the document does not describe", c.target, name)
					}
				}
			})
		}
	})
}

// ---------------------------------------------------------------------------
// 7. Every slot references components
// ---------------------------------------------------------------------------

// TestTheWorkflowFamilySlotsRefComponents is the per-slot vacuity guard for both
// sides of a slot.
//
// The 2XX walk is C1's TestTheSevenSlotsRefComponents for this child's
// operations. The REQUEST walk is the clause that makes an inlined copy of a
// request schema red instead of silently drifting from the mirror the handler
// decodes into. The ONE exemption is the update body, asserted positively so it
// cannot silently become two.
func TestTheWorkflowFamilySlotsRefComponents(t *testing.T) {
	doc := buildOpenAPIDocument(nil)
	exemptions := 0

	for _, op := range familyOwedOps(t) {
		op := op
		t.Run(op.method+" "+op.template, func(t *testing.T) {
			_, schema := familySuccessSchema(t, op)
			var refs []string
			collectRefs(t, schema, "2XX", &refs)
			assertComponentRefsResolve(t, doc, op, "2XX", refs)

			if op.requestBody == nil {
				return
			}
			body, ok := op.requestBody.(map[string]any)
			if !ok {
				t.Fatalf("requestBody is %T, not an object", op.requestBody)
			}
			content, ok := body["content"].(map[string]any)
			if !ok {
				t.Fatalf("requestBody has no content")
			}
			for media, raw := range content {
				entry, _ := raw.(map[string]any)
				requestSchema, ok := entry["schema"].(map[string]any)
				if !ok {
					t.Fatalf("requestBody %q has no schema", media)
				}
				if op.method == http.MethodPost && op.template == "/api/workflows/{id}/update/{name}" {
					exemptions++
					if media != "*/*" {
						t.Errorf("the update body is documented as %q; it is the opaque */* exemption", media)
					}
					if !reflect.DeepEqual(requestSchema, map[string]any{"type": "string"}) {
						t.Errorf("the update body schema is %v, want the opaque {\"type\":\"string\"}", requestSchema)
					}
					continue
				}
				var refs []string
				collectRefs(t, requestSchema, "requestBody/"+media, &refs)
				assertComponentRefsResolve(t, doc, op, "requestBody "+media, refs)
			}
		})
	}
	if exemptions != 1 {
		t.Errorf("found %d opaque request-body exemptions, want exactly 1 (the update body)", exemptions)
	}
}

func assertComponentRefsResolve(t *testing.T, doc map[string]any, op *apiOperation, where string, refs []string) {
	t.Helper()
	componentRefs := 0
	for _, ref := range refs {
		if !strings.HasPrefix(ref, "#/components/schemas/") {
			continue
		}
		componentRefs++
		if !resolveRef(doc, ref) {
			t.Errorf("%s %s %s references %q, which the document does not contain", op.method, op.template, where, ref)
		}
	}
	if componentRefs == 0 {
		t.Errorf("%s %s %s carries no component $ref: it inlines a copy of a mirror's fields instead of naming it",
			op.method, op.template, where)
	}
}

// ---------------------------------------------------------------------------
// 8. The two anyOf slots, exactly
// ---------------------------------------------------------------------------

// TestTheTwoAnyOfSlots asserts both two-shape replies against written-out
// literals.
//
// anyOf and not oneOf, and the literals say so: the branch is decided by a query
// parameter the schema cannot see, and oneOf demands exactly one match.
func TestTheTwoAnyOfSlots(t *testing.T) {
	instance := map[string]any{"$ref": "#/components/schemas/WorkflowInstanceWire"}
	keyWire := map[string]any{"$ref": "#/components/schemas/QueryStateKeyWire"}
	mapWire := map[string]any{"$ref": "#/components/schemas/QueryStateMapWire"}

	cases := []struct {
		method, template string
		want             map[string]any
	}{
		{
			http.MethodGet, "/api/workflows/{id}",
			map[string]any{"anyOf": []any{instance, keyWire}},
		},
		{
			http.MethodGet, "/api/workflows/{id}/query",
			map[string]any{"anyOf": []any{keyWire, mapWire}},
		},
	}
	for _, c := range cases {
		c := c
		t.Run(c.method+" "+c.template, func(t *testing.T) {
			_, schema := familySuccessSchema(t, findStaticOp(t, c.method, c.template))
			if !reflect.DeepEqual(schema, c.want) {
				gotJSON, _ := json.Marshal(schema)
				wantJSON, _ := json.Marshal(c.want)
				t.Errorf("schema is\n  %s\nwant\n  %s", gotJSON, wantJSON)
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 9. The shapes no type link pins
// ---------------------------------------------------------------------------

// TestTheThreeUnlinkedComponentSchemas pins the components nothing compiles
// against, plus the one emitter property this child depends on but may not edit.
//
// A COMPONENT-side rename of SignalReplyWire or ReprocessReplyWire reds here (the
// field is not a property any more); the handler-side direction is the probe
// above. WorkflowTagsWire has no type to compare against at all: it is a bare
// map, and the emitter makes every map nullable, so the document publishes
// {"type":["object","null"],...} although the handler coerces nil to {} and can
// never send null. That over-permissiveness is recorded in the PR body; the
// literal here is what stops it from changing silently.
func TestTheThreeUnlinkedComponentSchemas(t *testing.T) {
	want := map[string]map[string]any{
		"SignalReplyWire": {
			"type": "object",
			"properties": map[string]any{
				"status":            map[string]any{"type": "string"},
				"run_status":        map[string]any{"type": "string"},
				"detail":            map[string]any{"type": "string"},
				"workflow_id":       map[string]any{"type": "string"},
				"forwarded_from":    map[string]any{"type": "string"},
				"idempotent_replay": map[string]any{"type": "boolean"},
			},
			"required": []string{"idempotent_replay", "status"},
		},
		"ReprocessReplyWire": {
			"type": "object",
			"properties": map[string]any{
				"id":                map[string]any{"type": "string"},
				"idempotent_replay": map[string]any{"type": "boolean"},
			},
			"required": []string{"id", "idempotent_replay"},
		},
		"WorkflowTagsWire": {
			"type":                 []any{"object", "null"},
			"additionalProperties": map[string]any{"type": "integer"},
		},
	}
	for name, expected := range want {
		got := componentSchema(name)
		if !reflect.DeepEqual(got, expected) {
			gotJSON, _ := json.MarshalIndent(got, "", "  ")
			wantJSON, _ := json.MarshalIndent(expected, "", "  ")
			t.Errorf("%s is not the written-out shape\n--- got ---\n%s\n--- want ---\n%s", name, gotJSON, wantJSON)
		}
	}
}
