package main

// cleat#4877, child B: the document's drift guard and the shapes this child
// pins so a later one cannot re-decide them silently.
//
// Everything here is tier 1: no database, no environment, and no skip. The
// fixture is the in-repo entry-point schema openapi_test.go already uses, so the
// dynamic family renders its one literal start path and the guard's denominator
// is a real one.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/engine"
)

// dynamicStartTemplate is the inventory's dynamic-family template, pinned here
// as a literal on purpose.
//
// The guard below must be able to fail when the dynamicFamily MARKER is deleted,
// and a clause that read the marker would go quiet at exactly that moment. This
// constant is what makes the clause marker-independent: with the marker gone the
// renderer emits this path as a templated path, the set equality still holds
// (both sides gained the same member), and this literal is the only thing that
// names the duplication.
const dynamicStartTemplate = "/api/workflows/{name}/start"

// pinnedSignalOperationID is the operationId cleat#4877's child D indexes the
// document by. Asserted here so this child enforces the contract rather than
// child D discovering a mismatch.
const pinnedSignalOperationID = "post_api_workflows_by_id_signal"

// pathItemNonOperationFields are the Path Item Object keys that are not
// operations. Everything else a path item carries is treated as an operation,
// deliberately: a fixed list of methods would be blind to any method key it did
// not name, and a method this document emitted but the guard could not see is
// exactly the "missing from the guard" shape these tests exist to prevent.
var pathItemNonOperationFields = map[string]bool{
	"$ref":        true,
	"summary":     true,
	"description": true,
	"servers":     true,
	"parameters":  true,
}

// forEachDocumentedOperation walks every operation object in a parsed document,
// asserting the structure it walks rather than skipping what it does not
// recognise.
func forEachDocumentedOperation(t *testing.T, doc map[string]any, fn func(method, path string, op map[string]any)) {
	t.Helper()
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatalf("paths is %T, not an object", doc["paths"])
	}
	for path, raw := range paths {
		item, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("path item %q is %T, not an object", path, raw)
		}
		for key, value := range item {
			if pathItemNonOperationFields[key] {
				continue
			}
			op, ok := value.(map[string]any)
			if !ok {
				t.Errorf("path item %q carries key %q that is neither a Path Item Object field nor an operation object: %T",
					path, key, value)
				continue
			}
			fn(key, path, op)
		}
	}
}

// fixtureDocument renders the document for one typed definition, so the dynamic
// family contributes exactly one literal start path.
func fixtureDocument(t *testing.T) map[string]any {
	t.Helper()
	return document(t, []engine.WorkflowDef{
		typedDef("fixture", 1, map[string]engine.EntryPointSchema{"run": paramsOf(amountParamSchema)}),
	})
}

// TestEveryInventoryOperationIsInTheDocument is the two-way drift guard: every
// operation the inventory declares is in the document, and every operation in
// the document comes from the inventory.
//
// It is a SET comparison rather than a count, because a count cannot answer "is
// anything still missing" -- the same reason the repo's -run guards are told to
// diff their selection rather than compare totals.
func TestEveryInventoryOperationIsInTheDocument(t *testing.T) {
	doc := fixtureDocument(t)
	paths, ok := doc["paths"].(map[string]any)
	if !ok {
		t.Fatalf("paths is %T, not an object", doc["paths"])
	}

	// --- the denominator: which operations may carry the marker -------------
	//
	// The renderer skips dynamicFamily operations, so the guard's want-side
	// skips them too. Unbounded, that is a hole in the direction that flatters
	// the number: marking any other operation would remove it from BOTH sides,
	// the set equality would stay green, and the document would silently be
	// short one route. So the marked set is pinned to the exact arm whose
	// document form is the per-definition literal paths.
	startKey := [2]string{strings.ToLower(http.MethodPost), dynamicStartTemplate}
	marked := map[[2]string]bool{}

	want := map[[2]string]string{}
	for _, rt := range apiRouteInventory {
		for _, op := range rt.ops {
			key := [2]string{strings.ToLower(op.method), op.template}
			if op.dynamicFamily {
				marked[key] = true
				continue
			}
			want[key] = rt.pattern
		}
	}
	if !marked[startKey] {
		t.Errorf("no operation carries dynamicFamily for POST %s: the start family is the ONLY operation whose "+
			"document form is the per-definition literal paths, and the marker is what says so", dynamicStartTemplate)
	}
	for key := range marked {
		if key != startKey {
			t.Errorf("%s %s carries dynamicFamily. Only POST %s may: the marker removes an operation from the "+
				"document AND from this guard's denominator at the same time, so a stray marker is invisible here "+
				"and the document is silently short a route",
				strings.ToUpper(key[0]), key[1], dynamicStartTemplate)
		}
	}

	// --- both sides ---------------------------------------------------------
	got := map[[2]string]bool{}
	forEachDocumentedOperation(t, doc, func(method, path string, _ map[string]any) {
		got[[2]string{method, path}] = true
	})

	// Vacuity: an empty side makes every comparison below trivially true.
	if len(want) == 0 || len(got) == 0 {
		t.Fatalf("vacuous guard: %d expected operations, %d documented -- one side is empty and every "+
			"comparison below would pass over nothing", len(want), len(got))
	}

	// The dynamic family's document form: at least one generated start path, or
	// the family has silently vanished and the marker has nothing to stand for.
	generatedStart := [2]string{strings.ToLower(http.MethodPost), "/api/workflows/fixture/start"}
	if !got[generatedStart] {
		t.Fatalf("the document has no generated start path %s: the dynamic family's only document form is "+
			"missing, so the marker covers nothing", generatedStart[1])
	}

	for key, pattern := range want {
		if !got[key] {
			t.Errorf("%s %s is registered by %q but absent from the document",
				strings.ToUpper(key[0]), key[1], pattern)
		}
	}
	for key := range got {
		if _, ok := want[key]; ok {
			continue
		}
		if key == generatedStart {
			continue // the dynamic family's per-definition path; see the marker clause above
		}
		t.Errorf("%s %s is in the document but no inventory entry serves it: the document describes a route "+
			"the router does not register", strings.ToUpper(key[0]), key[1])
	}

	// Marker-independent: the dynamic family must never be a templated path.
	if _, present := paths[dynamicStartTemplate]; present {
		t.Errorf("the document carries a templated %q. That path's only document form is the per-definition "+
			"literal paths, and a templated entry beside them duplicates the family with a body schema nobody "+
			"defined (and cmd/cleat-mcp rejects a path carrying braces)", dynamicStartTemplate)
	}

	// --- the exclusions ----------------------------------------------------
	excludedRows, ok := doc["x-cleat-excluded"].([]any)
	if !ok {
		t.Fatalf("x-cleat-excluded is %T, not an array", doc["x-cleat-excluded"])
	}
	excluded := map[string]string{}
	for i, row := range excludedRows {
		m, ok := row.(map[string]any)
		if !ok {
			t.Fatalf("x-cleat-excluded[%d] is %T, not an object", i, row)
		}
		pattern, _ := m["pattern"].(string)
		why, _ := m["why"].(string)
		if pattern == "" || strings.TrimSpace(why) == "" {
			t.Errorf("x-cleat-excluded[%d] has pattern=%q why=%q; both are required", i, pattern, why)
			continue
		}
		excluded[pattern] = why
	}

	// Predicate, not a census: every inventory entry that documents nothing is
	// an exclusion, and each one must say why. "Documents nothing" is exactly
	// len(ops)==0 here, because the inventory's own well-formedness guard
	// requires a summary on every operation, so an entry with an operation
	// always carries doc metadata.
	exclusionEntries := 0
	for _, rt := range apiRouteInventory {
		if len(rt.ops) != 0 {
			continue
		}
		exclusionEntries++
		if _, present := paths[rt.pattern]; present {
			t.Errorf("the document describes %q, which the inventory declares as an exclusion with no "+
				"operations", rt.pattern)
		}
		if strings.TrimSpace(rt.why) == "" {
			t.Errorf("the inventory entry %q has no operations and no why", rt.pattern)
			continue
		}
		why, present := excluded[rt.pattern]
		if !present {
			t.Errorf("the document's exclusion list does not name %q, so a reader cannot reconcile the "+
				"document with the router", rt.pattern)
			continue
		}
		if why != rt.why {
			t.Errorf("the document's exclusion reason for %q is not the inventory's:\n  document: %q\n  inventory: %q",
				rt.pattern, why, rt.why)
		}
	}
	if exclusionEntries == 0 {
		t.Fatalf("the inventory has no exclusion entries, so the exclusion clauses above checked nothing")
	}
}

// TestTheStartOperationIsUnchanged proves "byte-identical" for the only part of
// the document the contract says must not move: the per-definition start
// operation object.
//
// The existing field digs in openapi_test.go prove presence; only an exact
// object proves ABSENCE, which is what "unchanged" means here -- the static
// section must not have added tags, security, parameters or a default response
// to it.
func TestTheStartOperationIsUnchanged(t *testing.T) {
	doc := fixtureDocument(t)
	got := dig(t, doc, "paths", "/api/workflows/fixture/start", "post")

	// The literal today's renderer emits for one typed entry point ("run",
	// required amount). Written out rather than derived from the renderer, so a
	// change to the renderer cannot move the expectation with it.
	const wantJSON = `{
	  "operationId": "start_fixture",
	  "summary": "Start a fixture run",
	  "requestBody": {
	    "required": true,
	    "content": {"application/json": {"schema": {
	      "type": "object",
	      "properties": {
	        "input": {"type":"object","properties":{"amount":{"type":"integer"}},"required":["amount"],"additionalProperties":true},
	        "entry_point": {"type": "string", "enum": ["run"]}
	      },
	      "required": ["input"],
	      "additionalProperties": true
	    }}}
	  },
	  "responses": {
	    "201": {"description": "The run was created."},
	    "400": {"description": "The input did not match the entry point's schema (cleat#1981)."}
	  }
	}`
	var want any
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatalf("the expected start operation does not parse: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantOut, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("the start operation changed; the typed start routes must stay byte-identical\n--- got ---\n%s\n--- want ---\n%s",
			gotJSON, wantOut)
	}
}

// TestOperationIDsAreUniqueAcrossTheDocument is the document-wide uniqueness
// requirement (OpenAPI 3.1: operationId must be unique), plus the one pinned id
// child D depends on.
func TestOperationIDsAreUniqueAcrossTheDocument(t *testing.T) {
	doc := fixtureDocument(t)

	seen := map[string]string{}
	forEachDocumentedOperation(t, doc, func(method, path string, op map[string]any) {
		id, _ := op["operationId"].(string)
		if id == "" {
			t.Errorf("%s %s carries no operationId", strings.ToUpper(method), path)
			return
		}
		if prev, dup := seen[id]; dup {
			t.Errorf("operationId %q is used by both %s and %s %s; OpenAPI requires it to be unique",
				id, prev, strings.ToUpper(method), path)
		}
		seen[id] = strings.ToUpper(method) + " " + path
	})
	if len(seen) == 0 {
		t.Fatal("the document carries no operations, so this test proved nothing")
	}

	signal := dig(t, doc, "paths", "/api/workflows/{id}/signal", "post", "operationId")
	if signal != pinnedSignalOperationID {
		t.Errorf("the signal operation's id is %v, want %q -- cleat#4877's child D indexes the generated "+
			"document by that exact string", signal, pinnedSignalOperationID)
	}
}

// TestSanitiseOnlyCollisionsAreDisambiguated covers the SECOND collision source:
// sanitiseOperationID rewrites a hyphen or a dot to "_", so GET /api/a-b and
// GET /api/a_b share a base id although neither goes near the by_<x> rewrite.
// It also pins that the mapping is not the identity on a real template, which a
// comment once claimed.
func TestSanitiseOnlyCollisionsAreDisambiguated(t *testing.T) {
	ops := []*apiOperation{
		{method: http.MethodGet, template: "/api/a-b"},
		{method: http.MethodGet, template: "/api/a_b"},
	}
	if operationIDBase(ops[0]) != operationIDBase(ops[1]) {
		t.Fatalf("the fixture no longer collides (%q vs %q), so this test cannot exercise the collision path",
			operationIDBase(ops[0]), operationIDBase(ops[1]))
	}
	ids := operationIDs(ops)
	if ids[ops[0]] == ids[ops[1]] {
		t.Errorf("both sanitise-colliding operations got the id %q; OpenAPI requires uniqueness", ids[ops[0]])
	}
	real := &apiOperation{method: http.MethodGet, template: "/api/openapi.json"}
	if got, want := operationIDBase(real), "get_api_openapi_json"; got != want {
		t.Errorf("operationIDBase(GET /api/openapi.json) = %q, want %q: the character rewrite is not the identity on a real template", got, want)
	}
}

// TestCollidingOperationIDsAreBothDisambiguated covers the mapping's collision
// path, which no real template reaches today.
//
// The by_<x> rewrite makes a collision reachable that a plain concatenation
// would not: GET /api/x/{a} and GET /api/x/by_a both sanitise to
// get_api_x_by_a. Neither exists, which is exactly why the path needs a test
// rather than a route.
func TestCollidingOperationIDsAreBothDisambiguated(t *testing.T) {
	ops := []*apiOperation{
		{method: http.MethodGet, template: "/api/x/{a}"},
		{method: http.MethodGet, template: "/api/x/by_a"},
	}

	// Guard the guard: if the fixture stops colliding, the assertions below are
	// satisfied by distinct base ids and prove nothing about the handler.
	if operationIDBase(ops[0]) != operationIDBase(ops[1]) {
		t.Fatalf("the fixture no longer collides (%q vs %q), so this test cannot exercise the collision path",
			operationIDBase(ops[0]), operationIDBase(ops[1]))
	}

	ids := operationIDs(ops)
	if ids[ops[0]] == ids[ops[1]] {
		t.Errorf("both colliding operations got the id %q; OpenAPI requires uniqueness", ids[ops[0]])
	}
	for i, op := range ops {
		base := operationIDBase(op)
		if !strings.HasPrefix(ids[op], base+"_") {
			t.Errorf("operation %d got id %q, which is not the base %q plus a disambiguating suffix -- "+
				"EVERY member of a colliding group must be disambiguated, or the result depends on "+
				"declaration order", i, ids[op], base)
		}
	}
}

// TestTheDocumentIsDeterministic pins the claim buildOpenAPIDocument's own
// comment makes and nothing asserted: two calls over the same definitions
// produce byte-equal documents, and so do two served requests.
//
// It fails when a slice is built from a map iteration without a sort -- the
// symptom is two documents that differ only where Go's map order happened to
// differ, which no field-by-field test would see.
func TestTheDocumentIsDeterministic(t *testing.T) {
	defs := []engine.WorkflowDef{
		typedDef("fixture", 1, map[string]engine.EntryPointSchema{"run": paramsOf(amountParamSchema)}),
		typedDef("billing", 2, map[string]engine.EntryPointSchema{
			"charge": {Params: json.RawMessage(amountParamSchema), Result: json.RawMessage(amountResultSchema)},
		}),
		typedDef("refunds", 1, map[string]engine.EntryPointSchema{"run": paramsOf(refundParamSchema)}),
	}

	first, err := json.Marshal(buildOpenAPIDocument(defs))
	if err != nil {
		t.Fatalf("the first document did not marshal: %v", err)
	}
	for i := 0; i < 5; i++ {
		again, err := json.Marshal(buildOpenAPIDocument(defs))
		if err != nil {
			t.Fatalf("call %d did not marshal: %v", i+2, err)
		}
		if !bytes.Equal(first, again) {
			t.Fatalf("two calls over the same definitions produced different documents "+
				"(first %d bytes, call %d %d bytes); something is built from an unsorted map iteration",
				len(first), i+2, len(again))
		}
	}

	// And through the handler, because that is how a client sees it.
	serve := func() string {
		st := &mockStore{listWorkflowDefsFn: func(_ context.Context, _ string) ([]engine.WorkflowDef, error) {
			return defs, nil
		}}
		resp := serveOpenAPI(t, newTestAPIServer(st), http.MethodGet)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET /api/openapi.json = %d: %s", resp.Code, resp.Body.String())
		}
		return resp.Body.String()
	}
	if a, b := serve(), serve(); a != b {
		t.Errorf("two served requests returned different documents (%d vs %d bytes)", len(a), len(b))
	}
}

// TestTheOperatorOnlyAdminOperationsDeclareA403 carries cleat#5297's auth change in the document. The
// security requirement cannot: securityFor renders every admin operation with the same three alternatives,
// because the tenant arms are still how a key reaches the handler. What tells a client an operation refuses
// a tenant key is the declared 403. GET health and GET drain still serve a tenant key and declare none.
func TestTheOperatorOnlyAdminOperationsDeclareA403(t *testing.T) {
	doc := fixtureDocument(t)
	for _, tc := range []struct {
		path, method string
		refuses      bool
	}{
		{"/api/admin/drain", "post", true},
		{"/api/admin/retention/sweep", "post", true},
		{"/api/admin/capabilities", "get", true},
		{"/api/admin/health", "get", false},
		{"/api/admin/drain", "get", false},
	} {
		responses, ok := dig(t, doc, "paths", tc.path, tc.method, "responses").(map[string]any)
		if !ok {
			t.Fatalf("%s %s responses is not an object", tc.method, tc.path)
		}
		resp, has := responses["403"]
		if has != tc.refuses {
			t.Errorf("%s %s declares a 403 = %v, want %v", tc.method, tc.path, has, tc.refuses)
			continue
		}
		if !has {
			continue
		}
		schema := dig(t, resp, "content", "application/json", "schema", "$ref")
		if schema != "#/components/schemas/Error" {
			t.Errorf("%s %s 403 schema is %v, want the shared Error component", tc.method, tc.path, schema)
		}
	}
}

// TestTheDocumentCarriesThePinnedDetails pins the shapes this child fixes so
// that the implementer of a later child cannot silently re-decide them: the
// security shape (alternatives, not a conjunction), the admin marking, the
// change-feed 410 description, the Tag Objects, and the one request body.
func TestTheDocumentCarriesThePinnedDetails(t *testing.T) {
	doc := fixtureDocument(t)

	// requirementNames returns the scheme names of each requirement object, and
	// fails if any object carries more than one: an OpenAPI requirement object
	// holding two scheme names means the caller must present BOTH.
	requirementNames := func(t *testing.T, v any) [][]string {
		t.Helper()
		reqs, ok := v.([]any)
		if !ok {
			t.Fatalf("security is %T, not an array", v)
		}
		out := make([][]string, 0, len(reqs))
		for i, r := range reqs {
			m, ok := r.(map[string]any)
			if !ok {
				t.Fatalf("security[%d] is %T, not an object", i, r)
			}
			if len(m) != 1 {
				t.Errorf("security[%d] names %d schemes (%v). An object with two scheme names means AND; "+
					"the accepted credentials here are ALTERNATIVES, so each must be its own object",
					i, len(m), m)
			}
			names := make([]string, 0, len(m))
			for name := range m {
				names = append(names, name)
			}
			out = append(out, names)
		}
		return out
	}

	// Top-level: two alternatives, the two tenant credentials.
	top := requirementNames(t, doc["security"])
	if len(top) != 2 {
		t.Errorf("top-level security carries %d requirement object(s), want 2 (a bearer key OR the header): %v",
			len(top), top)
	}
	topNames := map[string]bool{}
	for _, names := range top {
		for _, n := range names {
			topNames[n] = true
		}
	}
	for _, want := range []string{"tenantBearer", "tenantHeader"} {
		if !topNames[want] {
			t.Errorf("top-level security does not offer %q: %v", want, topNames)
		}
	}

	// Admin: three alternatives, one key each.
	adminSec := requirementNames(t, dig(t, doc, "paths", "/api/admin/health", "get", "security"))
	if len(adminSec) != 3 {
		t.Errorf("an admin operation carries %d security alternatives, want 3 (operator bearer, tenant bearer, "+
			"tenant header -- a tenant key reaches /api/admin/* while --enable-admin-api is on): %v",
			len(adminSec), adminSec)
	}
	// The COUNT alone is satisfied by three copies of one scheme, so name them.
	gotAdmin := map[string]bool{}
	for _, names := range adminSec {
		for _, n := range names {
			gotAdmin[n] = true
		}
	}
	for _, want := range []string{"operatorBearer", "tenantBearer", "tenantHeader"} {
		if !gotAdmin[want] {
			t.Errorf("an admin operation's security does not offer %q (offers %v)", want, gotAdmin)
		}
	}

	// info.description states what --require-auth=false does. The sentence is
	// pinned because it is a claim about the served behaviour and was true only
	// by reading: with auth off the worker installs no auth layer, so a presented
	// key is ignored, not resolved (docs/reference/openapi.md says the same).
	info, _ := dig(t, doc, "info", "description").(string)
	if !strings.Contains(info, "With --require-auth=false the worker authenticates no caller") {
		t.Errorf("info.description no longer says what --require-auth=false does: %q", info)
	}

	// The admin marking and its gate description.
	if v := dig(t, doc, "paths", "/api/admin/health", "get", "x-cleat-admin-api"); v != true {
		t.Errorf("an admin operation's x-cleat-admin-api is %v, want true", v)
	}
	if desc, _ := dig(t, doc, "paths", "/api/admin/health", "get", "description").(string); !strings.Contains(desc, "--enable-admin-api") {
		t.Errorf("an admin operation's description does not say it is gated on --enable-admin-api: %q", desc)
	}

	// Public: the empty array, PRESENT. An omitted key would inherit the
	// top-level requirement, which is the opposite of anonymous.
	public := requirementNames(t, dig(t, doc, "paths", "/livez", "get", "security"))
	if len(public) != 0 {
		t.Errorf("an infrastructure path carries %d security requirements, want the empty array (anonymous): %v",
			len(public), public)
	}

	// Tenant: inherits, so no key of its own.
	tenantOp := dig(t, doc, "paths", "/api/workflows", "get").(map[string]any)
	if _, present := tenantOp["security"]; present {
		t.Error("a tenant operation carries its own security key; it must inherit the top-level tenant requirement")
	}

	// The change feed's 410 variant.
	changeFeed, _ := dig(t, doc, "paths", "/api/workflows/changes", "get", "description").(string)
	if !strings.Contains(changeFeed, "change_feed_cursor_expired") {
		t.Errorf("the change-feed operation's description does not name the 410 detail value: %q", changeFeed)
	}
	// And every description row names an operation that exists: a row whose key
	// no longer matches anything is inert, so its description silently stops
	// being emitted and nothing else notices.
	for key := range operationDescriptions {
		found := false
		for _, rt := range apiRouteInventory {
			for _, op := range rt.ops {
				if op.method == key[0] && op.template == key[1] {
					found = true
				}
			}
		}
		if !found {
			t.Errorf("operationDescriptions carries a row for %s %s, which no inventory operation serves -- "+
				"the description is never emitted", key[0], key[1])
		}
	}

	// Tags are Tag Objects, sorted.
	tags, ok := doc["tags"].([]any)
	if !ok || len(tags) == 0 {
		t.Fatalf("top-level tags is %T with %d entries; want a non-empty array of Tag Objects", doc["tags"], len(tags))
	}
	prev := ""
	for i, tag := range tags {
		m, ok := tag.(map[string]any)
		if !ok {
			t.Fatalf("tags[%d] is %T, not an object: OpenAPI 3.1's root tags are Tag Objects, not strings", i, tag)
		}
		name, _ := m["name"].(string)
		if name == "" {
			t.Errorf("tags[%d] has no name", i)
			continue
		}
		if i > 0 && name < prev {
			t.Errorf("tags are not sorted: %q comes after %q", name, prev)
		}
		prev = name
	}

	// The one request body this child pins. It is now a $ref to the declared
	// SignalRequest component, so the assertions RESOLVE the reference and check
	// the resolved object. Digging .required off the inline body would read nil
	// the moment the schema became a reference, and a nil read would silently
	// weaken the one shape child D's fixtures type-check against.
	rb := dig(t, doc, "paths", "/api/workflows/{id}/signal", "post", "requestBody").(map[string]any)
	if rb["required"] != true {
		t.Errorf("the signal requestBody is required=%v; an absent body is a 400, so required is the truth",
			rb["required"])
	}
	bodySchema := dig(t, doc, "paths", "/api/workflows/{id}/signal", "post",
		"requestBody", "content", "application/json", "schema").(map[string]any)
	ref, _ := bodySchema["$ref"].(string)
	const signalRef = "#/components/schemas/SignalRequest"
	if ref != signalRef {
		t.Fatalf("the signal requestBody schema is %v, want a $ref to %s -- an inlined copy would drift from "+
			"the type the handler decodes into", bodySchema, signalRef)
	}
	resolved := dig(t, doc, "components", "schemas", "SignalRequest").(map[string]any)
	if resolved["type"] != "object" {
		t.Errorf("the resolved SignalRequest has type %v, want object", resolved["type"])
	}
	required, ok := resolved["required"].([]any)
	if !ok {
		t.Fatalf("the resolved SignalRequest carries no required list; want [\"signal_name\"]")
	}
	if len(required) != 1 || required[0] != "signal_name" {
		t.Errorf("the signal body requires %v, want [\"signal_name\"] -- payload is optional despite its tag", required)
	}
	properties, ok := resolved["properties"].(map[string]any)
	if !ok {
		t.Fatalf("the resolved SignalRequest carries no properties")
	}
	if _, present := properties["payload"]; !present {
		t.Error("the resolved SignalRequest has no payload property; the handler accepts one")
	}

	// The shared Error component, and the default response that references it.
	if ref := dig(t, doc, "components", "responses", "Error", "content", "application/json", "schema", "$ref"); ref != "#/components/schemas/Error" {
		t.Errorf("components.responses.Error does not reference the Error schema: %v", ref)
	}
	errRequired := dig(t, doc, "components", "schemas", "Error", "required").([]any)
	if len(errRequired) != 1 || errRequired[0] != "error" {
		t.Errorf("the Error schema requires %v, want [\"error\"] -- every refusal body carries it", errRequired)
	}
	for _, want := range []string{"tenantBearer", "tenantHeader", "operatorBearer"} {
		if _, present := dig(t, doc, "components", "securitySchemes").(map[string]any)[want]; !present {
			t.Errorf("components.securitySchemes does not declare %q", want)
		}
	}

	// Path parameters are derived from the template, so a templated operation
	// cannot ship with an undeclared placeholder.
	params, ok := dig(t, doc, "paths", "/api/workflows/{id}/signal", "parameters").([]any)
	if !ok || len(params) != 1 {
		t.Fatalf("the signal path item has %v parameters, want one for {id}", params)
	}
	param := params[0].(map[string]any)
	if param["name"] != "id" || param["in"] != "path" || param["required"] != true {
		t.Errorf("the derived path parameter is %v, want {name:id in:path required:true}", param)
	}
}
