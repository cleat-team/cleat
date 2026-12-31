package main

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
	"github.com/google/uuid"
)

// cleat#1986 slice 2b.
//
// The claim under test is "an `internal` definition is not reachable from the
// external HTTP surface", and the word carrying the weight is EVERY. A guard
// added to one route proves nothing about the next, so these tests assert three
// things an ordinary test cannot:
//
//  1. REFUSAL, on every arm -- an internal definition is never served.
//
//  2. INDISTINGUISHABILITY, where the route can carry it. For an arm that
//     answers not-found for a target that does not exist, the refusal must be
//     BYTE-IDENTICAL to that miss: a 404 whose body differs is the disclosure
//     the 404 exists to prevent, moved into the body. The routes that cannot
//     carry it are NAMED, with reasons, rather than skipped.
//
//  3. COVERAGE OF THE ROUTE TABLES THEMSELVES. TestTheRouteTablesCoverEveryArm
//     reads each switch's own source and fails if it can reach a handler these
//     tables do not drive, so a route added later without a guard fails here
//     rather than shipping. That is the only instrument that survives the next
//     author; a comment does not.
//
// And one control without which all of it proves nothing:
// TestTheServersCanServeAtAll.
//
// THE TABLES ARE TWO, NOT ONE, AND THAT IS THE POINT. /api/workflows/... is
// dispatched by handleWorkflows in server.go; /api/instances/... by its own
// switch in api_instances.go. An enumeration that read only the first would
// have excluded the very route -- /api/instances/{id}/state -- that resolves its
// own object instead of going through a shared gate, which is how it came to be
// unguarded in the first place. cleat-review caught that exclusion on #3002.

// externalRoute is one route of the external surface that addresses a workflow
// definition or a run of one.
type externalRoute struct {
	handler string // the method the switch calls; asserted against the source
	name    string
	method  string
	path    string
	// collection marks a route that enumerates rather than addresses, so it
	// must OMIT an internal definition rather than refuse the request.
	collection bool
	// body is a request the route ACCEPTS, so the comparison below reaches the
	// existence question rather than stopping at body validation. An empty body
	// makes several routes answer 400 before they ever ask whether the target
	// exists, and the comparison would then be about this fixture rather than
	// about the guard.
	body string
}

// externalRouteFixture carries what the route inventory does not: the human name
// a subtest displays (which routesThatAnswerAStoreError, in another test file,
// also keys on) and a request each operation ACCEPTS, so the refusal comparison
// below reaches the existence question rather than stopping at body validation.
// An empty body makes several routes answer 400 before they ever ask whether the
// target exists, and the comparison would then be about this fixture rather than
// about the guard. Keyed by "METHOD template"; "" is a supported empty body.
//
// TestTheExternalRouteFixtureCoversEveryFamilyOperation checks this map against
// the inventory in BOTH directions, so a newly inventoried operation cannot be
// driven here with an accidental empty body, and an entry here cannot outlive
// the operation it describes.
var externalRouteFixture = map[string]struct{ name, body string }{
	"GET /api/workflows/changes":       {"read the change feed", ""},
	"GET /api/workflows/{id}":          {"get a run", ""},
	"POST /api/workflows/{name}/start": {"start a definition", ""},
	"POST /api/workflows/{id}/signal":  {"signal a run", `{"signal_name":"s"}`},
	"POST /api/workflows/{id}/cancel":  {"cancel a run", ""},
	// The body names an incarnation, because the route REQUIRES one (cleat#3552 S5e-3) and this fixture's own rule is "a request the route accepts"; serve and drive put the same one on the
	// context as the key's own.
	"POST /api/workflows/{id}/cancel-guarded":                {"cancel a run, guarded", `{"incarnation":1}`},
	"POST /api/workflows/{id}/retry":                         {"retry a run", ""},
	"GET /api/workflows/{id}/terminal":                       {"terminal run", ""},
	"GET /api/workflows/{id}/history":                        {"run history", ""},
	"GET /api/workflows/{id}/stream":                         {"stream a run", ""},
	"GET /api/workflows/{id}/query":                          {"read query state", ""},
	"GET /api/workflows/{id}/dag":                            {"read the DAG", ""},
	"GET /api/workflows/{id}/promises":                       {"list promises", ""},
	"GET /api/workflows/{id}/promises/{promise_id}":          {"read a promise", ""},
	"POST /api/workflows/{id}/promises/{promise_id}/resolve": {"resolve a promise", `{"result":"r"}`},
	"POST /api/workflows/{id}/promises/{promise_id}/reject":  {"reject a promise", `{"reason":"r"}`},
	"GET /api/workflows/{name}/routing":                      {"list routing rules", ""},
	"POST /api/workflows/{name}/routing":                     {"set a routing rule", `{"target_version":1,"weight":1}`},
	"DELETE /api/workflows/{name}/routing/{rule_id}":         {"remove a routing rule", ""},
	"GET /api/workflows/{name}/tags":                         {"list tags", ""},
	"PUT /api/workflows/{name}/tags":                         {"set a tag", `{"tag":"t","version":1}`},
	"DELETE /api/workflows/{name}/tags/{tag}":                {"remove a tag", ""},
	"GET /api/workflows/{id}/allowed-signals":                {"read allowed signals", ""},
	"PUT /api/workflows/{id}/allowed-signals":                {"write allowed signals", `{"allowed_signals":["*"]}`},
	"POST /api/workflows/{id}/update/{name}":                 {"update a run", ""},
	"GET /api/instances/{id}/events":                         {"instance events", ""},
	"GET /api/instances/{id}/state":                          {"instance state", ""},
	"GET /api/instances/{id}":                                {"instance state by id", ""},
	"GET /api/workflows":                                     {"list runs", ""},
}

// buildExternalRoutes derives the two tables from the inventory. Each row is one
// family operation, in declaration order; collectionPath adds the row that drives
// the subtree's empty-remainder delegation (the list is reached through
// handleWorkflows/handleInstancesRoutes when the remainder is empty, which is what
// the mux does for the collection path too).
func buildExternalRoutes(rt *apiRoute, collectionPath, collectionHandler, collectionName string) []externalRoute {
	var out []externalRoute
	for _, op := range rt.ops {
		if op.match == nil {
			continue
		}
		fixture := externalRouteFixture[op.method+" "+op.template]
		out = append(out, externalRoute{
			handler: op.handlerName,
			name:    fixture.name,
			method:  op.method,
			path:    op.examplePath,
			body:    fixture.body,
		})
	}
	if collectionPath != "" {
		out = append(out, externalRoute{
			handler: collectionHandler, name: collectionName,
			method: http.MethodGet, path: collectionPath, collection: true,
		})
	}
	return out
}

// everyWorkflowRoute drives handleWorkflows (server.go), derived from
// workflowsSubtreeRoute plus the run-list row.
var everyWorkflowRoute = buildExternalRoutes(workflowsSubtreeRoute, "/api/workflows/", "handleWorkflowsList", "list runs")

// everyInstanceRoute drives handleInstancesRoutes (api_instances.go) -- the
// dispatcher OUTSIDE server.go, and the reason these tables are two.
var everyInstanceRoute = buildExternalRoutes(instancesSubtreeRoute, "", "", "")

// routesWithoutANotFound names the routes whose behaviour for a target that does
// not exist is NOT a not-found, and which therefore cannot be matched by this
// slice's refusal.
//
// It is a list with reasons rather than a skip, because a skip would hide the day
// a ninth route joins them: the test FAILS on an unlisted one, so an author has
// to argue with the reason before adding it.
//
// All eight share one cause, and it is pre-existing: they act on a run or a
// definition WITHOUT verifying that it exists, so they answer success, or a
// complaint about a version, for a target that is not there. That is why a 404
// refusal is observable on them. Making them indistinguishable means making them
// verify their target first -- a behaviour change for absent targets, which
// belongs in its own diff and not in this one. Filed as cleat#3003.
// IT IS EMPTY AS OF cleat#3003, AND EMPTY IS THE GOAL. The eight that were
// listed here were fixed, so the loop below now asserts indistinguishability for
// them exactly as it does for every other route -- which is the property this
// file exists for, finally holding on all of them.
//
// The map is KEPT while empty, because it is the mechanism and not the list: the
// test fails on a route whose absent answer is not a 404 unless its handler is
// argued for here, so the day a ninth joins, its author has to write the reason.
//
// The eight, for the record, since a deleted list leaves nothing to read: they
// all shared one cause. They acted on a run or a definition WITHOUT verifying it
// exists, so they answered success, or a complaint about a version, for a target
// that was never deployed -- and that difference from a genuine miss is what told
// a caller "something is here and it is refused". Each now verifies its target
// through refuseIfAbsentOrInternalDef / refuseIfAbsentOrInternalRun, which answer
// the SAME not-found for an absent target as for an internal one.
var routesWithoutANotFound = map[string]string{}

// exposureTestTenant is the caller every request here is scoped to. It matters:
// with no tenant in the context, callerOwnsTarget short-circuits to "trusted",
// and the routes behind it never reach their ownership question at all -- which
// would make the comparison below a fact about this fixture rather than about
// the guard. The stubbed run is owned by this tenant for the same reason.
var exposureTestTenant = uuid.MustParse("00000000-0000-0000-0000-0000000000aa")

// exposureTestIncarnation is the incarnation the route-wide harnesses' keys authenticate as, which a guarded route's body must name (cleat#3552 S5e-3).
const exposureTestIncarnation int64 = 1

// excluded reports whether name is in the exclusion set -- the store-side half
// of the listing contract, modelled here so the fixture cannot pass by ignoring
// the filter.
func excluded(name string, exclude []string) bool {
	for _, e := range exclude {
		if e == name {
			return true
		}
	}
	return false
}

// storeServing builds the store every request in this file is driven against.
// serve=false means it serves NOTHING: every name and every run is unknown.
//
// ONE DELIBERATE BLINDNESS, named because it is the shape that hid cleat#3003:
// getWorkflowDefFn below ignores BOTH of its arguments and answers for any name
// and any version, where a real store is `WHERE name = ? AND version = ?`. That
// is safe for every caller here -- they are name-addressed, or pass the version
// they read off the run -- and it is NOT safe for a new test that asks a
// version-scoped question, which must install its own double that honours the
// version, as TestAnInternalDefinitionIsRefusedAtAVersionItDoesNotHave does.
//
// A double that discards an argument cannot exercise it: every value passes,
// including one no store has. That is how a version-0 lookup that matched
// nothing stayed invisible for two slices.
func storeServing(class engine.ExposureClass, serve bool) *mockStore {
	ms := &mockStore{}
	if serve {
		ms.getWorkflowDefFn = func(_ context.Context, _ string, _ int) (*engine.WorkflowDef, error) {
			return &engine.WorkflowDef{
				Name: "wfd", Version: 1, ABIVersion: 1, MinVersion: 1,
				WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, Exposure: class,
			}, nil
		}
		ms.listWorkflowDefsFn = func(_ context.Context, _ string) ([]engine.WorkflowDef, error) {
			return []engine.WorkflowDef{{Name: "wfd", Version: 1, Exposure: class}}, nil
		}
		ms.getWorkflowByIDFn = func(_ context.Context, id string) (*engine.WorkflowInstance, error) {
			return &engine.WorkflowInstance{
				ID: id, DefName: "wfd", DefVersion: 1, Status: "ready",
				TenantID: exposureTestTenant.String(),
			}, nil
		}
		ms.listVersionsFn = func(_ context.Context, _ string) ([]int, error) { return []int{1}, nil }
		ms.validateVersionFn = func(_ context.Context, _ string, _ int) (bool, error) { return true, nil }
		// The listing honours ExcludeDefNames, because that is the STORE's contract
		// since cleat#3009 -- the handler no longer filters the page it fetched.
		// A double that ignored the field would model a store that leaks, so it is
		// part of the seam this fixture has to get right; the real dialects are
		// covered by engine/workflow_list_query_test.go.
		rows := []engine.WorkflowInstance{{ID: "RUN", DefName: "wfd", DefVersion: 1}}
		ms.listWorkflowsFn = func(_ context.Context, f engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
			var out []engine.WorkflowInstance
			for _, wf := range rows {
				if excluded(wf.DefName, f.ExcludeDefNames) {
					continue
				}
				out = append(out, wf)
			}
			return out, nil
		}
		ms.countWorkflowsFn = func(_ context.Context, f engine.WorkflowFilter) (int, error) {
			n := 0
			for _, wf := range rows {
				if !excluded(wf.DefName, f.ExcludeDefNames) {
					n++
				}
			}
			return n, nil
		}
	} else {
		ms.getWorkflowDefFn = func(_ context.Context, _ string, _ int) (*engine.WorkflowDef, error) { return nil, nil }
		ms.listWorkflowDefsFn = func(_ context.Context, _ string) ([]engine.WorkflowDef, error) { return nil, nil }
		ms.getWorkflowByIDFn = func(_ context.Context, _ string) (*engine.WorkflowInstance, error) { return nil, nil }
		ms.listVersionsFn = func(_ context.Context, _ string) ([]int, error) { return nil, nil }
		ms.validateVersionFn = func(_ context.Context, _ string, _ int) (bool, error) { return false, nil }
		ms.listWorkflowsFn = func(_ context.Context, _ engine.WorkflowFilter) ([]engine.WorkflowInstance, error) {
			return nil, nil
		}
		ms.countWorkflowsFn = func(_ context.Context, _ engine.WorkflowFilter) (int, error) { return 0, nil }
	}
	return ms
}

// apiEntry is a method EXPRESSION on *apiServer -- (*apiServer).handleWorkflows
// rather than api.handleWorkflows. The difference matters: the latter is a
// method VALUE bound to one receiver, and binding it to nil would compile and
// panic on call.
type apiEntry func(*apiServer, http.ResponseWriter, *http.Request)

// serve drives one request through a route entry point.
func serve(t *testing.T, entry apiEntry, api *apiServer, method, path, body string) (int, string) {
	t.Helper()
	if body == "" && (method == http.MethodPost || method == http.MethodPut) {
		body = `{}`
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(auth.WithTenantIncarnation(auth.WithTenantID(req.Context(), exposureTestTenant), exposureTestIncarnation))
	rec := httptest.NewRecorder()
	entry(api, rec, req)
	return rec.Code, rec.Body.String()
}

// TestTheServersCanServeAtAll is the POSITIVE CONTROL for everything below.
//
// "An internal definition is never served" is satisfied by a harness that serves
// nothing, so the control proves the difference: an `auth` definition -- the
// class that means "what the server already does" -- IS served, through BOTH
// entry points. Without it, every assertion in this file would pass against a
// broken fixture, which is the failure mode the whole file exists to avoid.
func TestTheServersCanServeAtAll(t *testing.T) {
	for _, c := range []struct {
		name  string
		entry apiEntry
		path  string
	}{
		{"handleWorkflows", (*apiServer).handleWorkflows, "/api/workflows/RUN"},
		{"handleInstancesRoutes", (*apiServer).handleInstancesRoutes, "/api/instances/RUN/state"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			api := newTestAPIServer(storeServing(engine.ExposureAuth, true))
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, c.path, nil)
			req = req.WithContext(auth.WithTenantID(req.Context(), exposureTestTenant))
			c.entry(api, rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("CONTROL FAILED: an `auth` definition was not served through %s (got %d %s), so \"an "+
					"internal one is not served\" below would hold for a fixture that serves nothing at all",
					c.name, rec.Code, rec.Body.String())
			}
		})
	}
}

// entryFor is the route table's entry point, so each table drives its own switch.
func entryFor(t *testing.T, rows []externalRoute) apiEntry {
	t.Helper()
	if len(rows) == 0 {
		t.Fatal("empty route table")
	}
	switch rows[0].handler {
	case "handleGetInstanceEvents", "handleGetInstanceState":
		return (*apiServer).handleInstancesRoutes
	}
	return (*apiServer).handleWorkflows
}

// TestEveryExternalRouteRefusesAnInternalDefinition is the primary property: an
// internal definition is never SERVED on any arm of either switch.
func TestEveryExternalRouteRefusesAnInternalDefinition(t *testing.T) {
	for _, table := range []struct {
		name string
		rows []externalRoute
	}{{"workflows", everyWorkflowRoute}, {"instances", everyInstanceRoute}} {
		table := table
		entry := entryFor(t, table.rows)
		for _, r := range table.rows {
			r := r
			t.Run(table.name+"/"+r.name, func(t *testing.T) {
				api := newTestAPIServer(storeServing(engine.ExposureInternal, true))
				code, body := serve(t, entry, api, r.method, r.path, r.body)
				if r.collection {
					// A collection cannot refuse; it must OMIT. Its own test asserts that.
					if strings.Contains(body, "wfd") {
						t.Errorf("%s disclosed an `internal` definition by name:\n%s", r.handler, body)
					}
					return
				}
				if code < 400 {
					t.Errorf("%s SERVED an `internal` definition (got %d):\n%s", r.handler, code, body)
				}
			})
		}
	}
}

// TestTheRefusalIsIndistinguishableWhereTheRouteHasAMiss pins the stronger
// property where the route supplies a miss to match, and NAMES the exceptions
// rather than skipping them.
func TestTheRefusalIsIndistinguishableWhereTheRouteHasAMiss(t *testing.T) {
	for _, table := range []struct {
		name string
		rows []externalRoute
	}{{"workflows", everyWorkflowRoute}, {"instances", everyInstanceRoute}} {
		table := table
		entry := entryFor(t, table.rows)
		for _, r := range table.rows {
			if r.collection {
				continue
			}
			r := r
			t.Run(table.name+"/"+r.name, func(t *testing.T) {
				driven := func(class engine.ExposureClass, present bool) (int, string) {
					api := newTestAPIServer(storeServing(class, present))
					return serve(t, entry, api, r.method, r.path, r.body)
				}
				absentCode, absentBody := driven("", false)
				gotCode, gotBody := driven(engine.ExposureInternal, true)

				if absentCode != http.StatusNotFound {
					reason, known := routesWithoutANotFound[r.handler]
					if !known {
						t.Errorf("%s answers %d (not a 404) for a target that does not exist, so its refusal for an "+
							"internal one is distinguishable. If that is the route's own pre-existing behaviour, add "+
							"it to routesWithoutANotFound with the reason; if not, this is a defect in the guard:\n"+
							"  absent: %d %s", r.handler, absentCode, absentCode, strings.TrimSpace(absentBody))
						return
					}
					t.Logf("recorded exception: %s -- %s", r.handler, reason)
					if gotCode < 400 {
						t.Errorf("%s SERVED an internal definition (%d): %s", r.handler, gotCode, gotBody)
					}
					return
				}
				// A listed route that now answers 404 is a STALE exception, and
				// this is the only place that can be seen: the map is consulted
				// above only when the absent answer is not a 404, so an entry
				// whose route has been fixed would otherwise sit there for ever,
				// granting nothing. That is the shape of cleat#1746 -- a grant
				// covering nothing is invisible -- and it is why the repair is
				// one line here rather than a sweep later.
				if reason, known := routesWithoutANotFound[r.handler]; known {
					t.Errorf("%s is listed in routesWithoutANotFound (%q) but answers 404 for an absent "+
						"target now, so the entry is stale.\n\n"+
						"Remove it: the assertion below then covers this route like every other, and "+
						"leaving it costs the next reader the one signal that says this route is no "+
						"longer an exception.", r.handler, reason)
				}
				if gotCode != absentCode || gotBody != absentBody {
					t.Errorf("%s is distinguishable from a genuine miss:\n  internal: %d %s\n  absent:   %d %s",
						r.handler, gotCode, strings.TrimSpace(gotBody), absentCode, strings.TrimSpace(absentBody))
				}
			})
		}
	}
}

// TestAnInternalDefinitionIsRefusedAtAVersionItDoesNotHave pins the refusal as a
// property of the NAME, and it is the regression test for the shape slice 2b
// shipped with.
//
// A version-scoped answer is only right for the one version it names. Slice 2b's
// guard asked the store for a concrete version -- a 0, which matches no row in
// any dialect -- so it refused nothing at all; a guard that passed the request's
// version instead would refuse only that version and carry on at the next one.
// Either way a caller can find the version at which an internal definition stops
// being refused, and on the two writers "carrying on" means WRITING a routing
// rule or a tag for a definition that is supposed to be unreachable.
//
// THE FIXTURE HAS TO HONOUR THE VERSION ARGUMENT, and that is the whole reason
// this test exists rather than being covered above. storeServing answers for any
// version, which is precisely how the defect stayed invisible: a store double
// that ignores the argument supplies the row the real store never returns. Here
// it answers only for the version it holds, as `WHERE name = ? AND version = ?`
// does on every dialect.
func TestAnInternalDefinitionIsRefusedAtAVersionItDoesNotHave(t *testing.T) {
	// 99 is the version the definition below does not have, so a version-scoped
	// check of any kind finds nothing there.
	serving := func(class engine.ExposureClass) *mockStore {
		ms := storeServing(class, true)
		ms.getWorkflowDefFn = func(_ context.Context, _ string, version int) (*engine.WorkflowDef, error) {
			if version != 1 {
				return nil, nil
			}
			return &engine.WorkflowDef{
				Name: "wfd", Version: 1, ABIVersion: 1, MinVersion: 1,
				WASMBytes: []byte{0x00, 0x61, 0x73, 0x6d}, Exposure: class,
			}, nil
		}
		return ms
	}

	for _, c := range []struct {
		handler, body string
	}{
		{"handleSetRoutingRule", `{"target_version":99,"weight":1}`},
		{"handleSetWorkflowTag", `{"tag":"t","version":99}`},
	} {
		c := c
		t.Run(c.handler, func(t *testing.T) {
			var route externalRoute
			for _, r := range everyWorkflowRoute {
				if r.handler == c.handler {
					route = r
				}
			}
			if route.handler == "" {
				t.Fatalf("%s is not in everyWorkflowRoute, so this test is driving nothing", c.handler)
			}
			entry := entryFor(t, everyWorkflowRoute)

			absentCode, absentBody := serve(t, entry, newTestAPIServer(storeServing("", false)),
				route.method, route.path, c.body)
			gotCode, gotBody := serve(t, entry, newTestAPIServer(serving(engine.ExposureInternal)),
				route.method, route.path, c.body)

			if gotCode != http.StatusNotFound || gotBody != absentBody {
				t.Errorf("%s at version 99 -- a version the definition does not have -- answered %d %s.\n"+
					"An absent target answers %d %s, so this is distinguishable from a genuine miss, and the "+
					"caller can find the version at which an internal definition stops being refused.\n"+
					"The refusal is a property of the NAME; every version of an internal definition is 404.",
					c.handler, gotCode, strings.TrimSpace(gotBody),
					absentCode, strings.TrimSpace(absentBody))
			}
		})
	}
}

// TestTheRouteTablesCoverEveryArm keeps the "every" property the tables exist
// for, against two readings that do not pass through buildExternalRoutes.
//
// The source-reading form of this test located each dispatcher's switch by name
// and failed if it could reach a handler the tables did not drive. That property
// did not disappear with the switches; it MOVED, and it now lives in
// route_inventory_test.go's G2 (TestEveryDispatchArmIsAnInventoryEntry), which
// asserts that every arm is an inventory entry and that no dispatcher body
// carries a hand-written arm.
//
// An earlier form of this test rebuilt the expected rows from c.rt.ops, the
// very inventory buildExternalRoutes derives the tables from, so it could not
// disagree with them (cleat#4980). It now reads:
//
//  1. THE DECLARING LITERAL, parsed with go/ast: the (method, examplePath,
//     handlerName) of every element of the family's `ops` literal that has a
//     `match` key, in source order, plus the collection row. The rows must equal
//     that list in order. An element built by a call instead of a literal is a
//     failure naming it, never a silent skip.
//  2. THE REAL ROUTER: registerRoutes must deliver each row's method and path to
//     the family's own registration pattern, and each row's handler must be a
//     handler the package defines.
//
// What it can catch: a derivation that drops, reorders or rewrites rows, and a
// row the router delivers elsewhere. What it cannot: an operation added
// consistently to the source and the inventory moves both sides; G2 and
// TestTheExternalRouteFixtureCoversEveryFamilyOperation own that case.
func TestTheRouteTablesCoverEveryArm(t *testing.T) {
	handlers := definedHandlers(t)
	mux := registerRoutes(http.NewServeMux(), inventoryTestServer())

	for _, c := range []struct {
		name           string
		file, variable string
		collectionPath string
		collectionH    string
		rows           []externalRoute
	}{
		{"handleWorkflows", "routes_workflows.go", "workflowsSubtreeRoute", "/api/workflows/", "handleWorkflowsList", everyWorkflowRoute},
		{"handleInstancesRoutes", "routes_core.go", "instancesSubtreeRoute", "", "", everyInstanceRoute},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			pattern, literal := parseSubtreeRouteLiteral(t, c.file, c.variable)
			if len(literal) == 0 {
				t.Fatalf("%s in %s declares no matched operation, so this test would compare nothing", c.variable, c.file)
			}
			want := append([]externalRoute(nil), literal...)
			if c.collectionPath != "" {
				want = append(want, externalRoute{
					handler: c.collectionH, method: http.MethodGet, path: c.collectionPath, collection: true,
				})
			}
			if len(c.rows) != len(want) {
				t.Fatalf("%s drives %d rows but %s declares %d family operations (+collection): the table "+
					"has drifted from the code it claims to cover", c.name, len(c.rows), c.variable, len(want))
			}
			for i := range want {
				if c.rows[i].method != want[i].method || c.rows[i].path != want[i].path || c.rows[i].handler != want[i].handler {
					t.Errorf("row %d is {%s %s %s}, want {%s %s %s} from the %s literal in %s",
						i, c.rows[i].method, c.rows[i].path, c.rows[i].handler,
						want[i].method, want[i].path, want[i].handler, c.variable, c.file)
				}
			}
			for i, row := range c.rows {
				req := httptest.NewRequest(row.method, row.path, nil)
				if _, got := mux.Handler(req); got != pattern {
					t.Errorf("row %d (%s %s) is delivered by the router to pattern %q, want the family's %q",
						i, row.method, row.path, got, pattern)
				}
				if !handlers[row.handler] {
					t.Errorf("row %d names handler %q, which no production file defines", i, row.handler)
				}
			}
		})
	}
}

// httpMethodConstants resolves the http.MethodX selectors an operation literal
// uses. A selector outside the table is a parse failure, not a guess.
var httpMethodConstants = map[string]string{
	"MethodGet": http.MethodGet, "MethodPost": http.MethodPost, "MethodPut": http.MethodPut,
	"MethodDelete": http.MethodDelete, "MethodPatch": http.MethodPatch, "MethodHead": http.MethodHead,
	"MethodOptions": http.MethodOptions,
}

// parseSubtreeRouteLiteral reads `var <variable> = &apiRoute{ pattern: ..., ops: []*apiOperation{...} }`
// from file with go/ast and returns the route's pattern and, for every element of
// ops that has a `match` key, its (method, examplePath, handlerName) in source
// order. Anything it cannot read as a literal fails the test naming the element.
func parseSubtreeRouteLiteral(t *testing.T, file, variable string) (string, []externalRoute) {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var lit *ast.CompositeLit
	for _, decl := range parsed.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != variable || len(vs.Values) != 1 {
				continue
			}
			expr := vs.Values[0]
			if u, ok := expr.(*ast.UnaryExpr); ok && u.Op == token.AND {
				expr = u.X
			}
			lit, _ = expr.(*ast.CompositeLit)
		}
	}
	if lit == nil {
		t.Fatalf("%s: no `var %s = &apiRoute{...}` literal found", file, variable)
	}
	str := func(e ast.Expr, what string) string {
		bl, ok := e.(*ast.BasicLit)
		if !ok || bl.Kind != token.STRING {
			t.Fatalf("%s %s: %s is not a string literal (%T), so this test cannot read it", file, variable, what, e)
		}
		v, err := strconv.Unquote(bl.Value)
		if err != nil {
			t.Fatalf("%s %s: %s: %v", file, variable, what, err)
		}
		return v
	}
	var pattern string
	var ops *ast.CompositeLit
	for _, el := range lit.Elts {
		kv, ok := el.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		switch keyName(kv.Key) {
		case "pattern":
			pattern = str(kv.Value, "pattern")
		case "ops":
			ops, _ = kv.Value.(*ast.CompositeLit)
		}
	}
	if pattern == "" || ops == nil {
		t.Fatalf("%s %s: the literal has no readable pattern and ops", file, variable)
	}
	var rows []externalRoute
	for i, el := range ops.Elts {
		opLit, ok := el.(*ast.CompositeLit)
		if !ok {
			if u, isU := el.(*ast.UnaryExpr); isU {
				opLit, ok = u.X.(*ast.CompositeLit)
			}
		}
		if !ok {
			t.Fatalf("%s %s: ops element %d is built by %T, not a literal; this test cannot read it", file, variable, i, el)
		}
		var row externalRoute
		matched := false
		for _, f := range opLit.Elts {
			kv, ok := f.(*ast.KeyValueExpr)
			if !ok {
				t.Fatalf("%s %s: ops element %d has a positional field", file, variable, i)
			}
			switch keyName(kv.Key) {
			case "method":
				sel, ok := kv.Value.(*ast.SelectorExpr)
				if !ok {
					t.Fatalf("%s %s: ops element %d method is %T, want http.MethodX", file, variable, i, kv.Value)
				}
				m, known := httpMethodConstants[sel.Sel.Name]
				if !known {
					t.Fatalf("%s %s: ops element %d method http.%s is not in httpMethodConstants", file, variable, i, sel.Sel.Name)
				}
				row.method = m
			case "examplePath":
				row.path = str(kv.Value, "examplePath")
			case "handlerName":
				row.handler = str(kv.Value, "handlerName")
			case "match":
				matched = true
			}
		}
		if !matched {
			continue
		}
		if row.method == "" || row.path == "" || row.handler == "" {
			t.Fatalf("%s %s: ops element %d has a match but no method, examplePath or handlerName: %+v", file, variable, i, row)
		}
		rows = append(rows, row)
	}
	return pattern, rows
}

func keyName(e ast.Expr) string {
	if id, ok := e.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// TestTheExternalRouteFixtureCoversEveryFamilyOperation checks the body fixture
// against the inventory in BOTH directions: an operation the fixture does not
// carry would be driven with an accidental empty body, and an entry whose
// operation is gone is a stale grant that covers nothing.
func TestTheExternalRouteFixtureCoversEveryFamilyOperation(t *testing.T) {
	want := map[string]bool{}
	for _, rt := range []*apiRoute{workflowsSubtreeRoute, instancesSubtreeRoute, workflowsListRoute} {
		for _, op := range rt.ops {
			want[op.method+" "+op.template] = true
		}
	}
	for key := range want {
		if _, ok := externalRouteFixture[key]; !ok {
			t.Errorf("the fixture carries no body for %q: the route tables above would drive it with an "+
				"accidental empty body", key)
		}
	}
	for key := range externalRouteFixture {
		if !want[key] {
			t.Errorf("the fixture carries a body for %q, which is no operation of these routes: a grant "+
				"covering nothing", key)
		}
	}
}

// TestTheListingRoutesOmitAnInternalDefinition covers the routes that PUBLISH
// definitions or runs in bulk. They cannot answer 404 -- a collection is not
// addressing one member -- so they must omit it, or the 404 on the routes that
// address it individually is undone by a list that still shows it.
func TestTheListingRoutesOmitAnInternalDefinition(t *testing.T) {
	api := newTestAPIServer(storeServing(engine.ExposureInternal, true))
	for _, c := range []struct {
		name   string
		call   func(http.ResponseWriter, *http.Request)
		method string
		path   string
	}{
		{"GET /api/definitions", api.handleDefinitions, http.MethodGet, "/api/definitions"},
		{"GET /api/openapi.json", api.handleOpenAPIDocument, http.MethodGet, "/api/openapi.json"},
		{"GET /api/workflows", api.handleWorkflowsList, http.MethodGet, "/api/workflows"},
	} {
		c := c
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, nil)
			req = req.WithContext(auth.WithTenantID(req.Context(), exposureTestTenant))
			rec := httptest.NewRecorder()
			c.call(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s answered %d, expected 200: %s", c.name, rec.Code, rec.Body.String())
			}
			if strings.Contains(rec.Body.String(), "wfd") {
				t.Errorf("%s named an `internal` definition, which discloses it on a route the 404 cannot cover:\n%s",
					c.name, rec.Body.String())
			}
		})
	}
}

// TestTheAdminAndDeadLetterRoutesStillSeeAnInternalRun pins the decision this
// slice makes on purpose: exposure governs INGRESS, not administration. An
// operator must still read an internal run's history and reach its DLQ entry --
// a guard there would strand exactly the runs it exists to rescue.
//
// Asserted rather than left implied, so a later change that "helpfully" closes
// these fails here and has to argue with the reason.
func TestTheAdminAndDeadLetterRoutesStillSeeAnInternalRun(t *testing.T) {
	api := newTestAPIServer(storeServing(engine.ExposureInternal, true))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/admin/instances/RUN", nil)
	req = req.WithContext(auth.WithTenantID(req.Context(), exposureTestTenant))

	// callerOwnsTarget is the admin API's enforcement point; it must keep
	// answering true for an internal run.
	st, ok := api.callerOwnsTarget(rec, req, "RUN")
	if !ok || st == nil {
		t.Fatal("callerOwnsTarget refused an `internal` run, so the admin API can no longer manage it. Exposure " +
			"governs ingress, not administration -- see the note beside the /api/workflows mounts.")
	}
}
