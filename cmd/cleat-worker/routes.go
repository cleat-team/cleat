package main

// THE ROUTE INVENTORY (cleat#4877, child A).
//
// One production enumeration that registerRoutes and every family dispatcher
// iterate. Before this file the router registered 29 mux patterns in app.go and
// eleven hand-written switches re-parsed the path underneath them, so the
// externally visible API existed in two places that had to agree by hand: the
// registration table and each switch's arms. Here the router IS the list -- a
// route owns the operations served behind its registration, and a dispatcher
// walks its route's operations instead of naming its arms.
//
// The change that introduced this file (cleat#4977, child A) moved no route,
// status or body: every 404-vs-405 answer was the one the handlers gave before,
// and the order-sensitive matches (changes before {id}; promises/{p} before its
// resolve/reject) were preserved by declaration order. The document
// /api/openapi.json is generated from this inventory since cleat#4983, and
// only the start operation is pinned byte-for-byte against its earlier form
// (TestTheStartOperationIsUnchanged).
//
// WHY A ROUTE OWNS ITS OPERATIONS, AND NOT A FLAT OPERATION LIST. Twenty-four of
// the twenty-nine registrations carry no method prefix, and four paths have two
// or more operations behind ONE registration (/api/keys, /api/schedules,
// /api/tenant/policy, /api/admin/drain). A per-operation registration would
// register the same pattern twice and panic http.ServeMux; a flat table would
// also lose the route's gate. The registration pattern is therefore a property
// of the route, and the documented method a property of the operation -- the two
// are deliberately different values (see apiRoute.pattern).

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/cleat-team/cleat/engine"
)

// gating is how a route is gated. It mirrors today's adminAPIOnly wrapper, which
// is applied to the handler VALUE at registration and checks its flag per
// request, so a test can flip --enable-admin-api mid-run.
type gating int

const (
	gateNone gating = iota
	gateAdminAPIOnly
)

// authKind is the credential a documented operation takes. Doc metadata:
// securityFor (openapi_components.go) renders it as the OpenAPI security
// requirement, so the inventory is the document's single source. Two kinds
// render to the same `security` value, so the inventory test
// TestTheAdminOperationsCarryTheirAuthClass pins which operation carries which.
type authKind string

const (
	authPublic           authKind = "public"
	authTenant           authKind = "tenant"
	authOperator         authKind = "operator"
	authTenantOrOperator authKind = "tenantOrOperator"
)

// routeStage distinguishes the two ordered stages of the tenant-named admin
// route. That route has many operations behind one registration, and they are
// matched in two places: the tenant-level operations (the lifecycle tails
// and the bare-tenant DELETE) are matched on the raw tail BEFORE the tenant UUID
// is parsed, and the instance operations (force-complete, force-fail, re-replay,
// reset, resolve) are matched on the remainder after "instances/". Without the marker the tenant-level walk could match an instance
// operation (a tail of "x/force-complete" is two parts, which an instance
// matcher would accept) and route it with no store -- a behaviour change.
type routeStage int

const (
	stageDefault routeStage = iota
	stageTenantTail
)

// apiRoute is exactly ONE mux registration -- the literal pattern today's call
// passes, method prefix included where it has one -- or, for the version
// management routes, one external installer.
//
// pattern is what preserves 404-vs-405: a method-prefixed pattern makes
// ServeMux answer 405 itself, while a method-less one lets the handler answer
// with its own status, body and Allow header. It is NOT derived from the
// operations' methods, because those are not in one-to-one correspondence with
// registrations (see the file comment).
type apiRoute struct {
	pattern  string
	patterns []string // external entries only: every pattern the installer adds

	// handlerName is the handler the route's serve calls, as a checked name
	// (well-formedness resolves it against the package's defined-handler set).
	// Empty on exclusion entries, which serve a non-handler (the SPA, a plugin
	// router). It exists because serve is a closure and has no recoverable name.
	handlerName string

	serve func(*apiServer, *apiRoute, http.ResponseWriter, *http.Request)
	gate  gating
	when  func(*apiServer) bool // nil = always; /api/plugins and "/" are conditional
	ops   []*apiOperation
	why   string // required non-empty whenever len(ops) == 0

	// allow is the Allow header a method miss writes, "" for none. It is checked
	// against the operations' methods by well-formedness, so it cannot drift.
	allow string

	external bool // installed by engine.RegisterVersionHandler, not a mux pattern here
}

// apiOperation is one documented operation served behind a route's registration.
type apiOperation struct {
	method   string // the DOCUMENTED method
	template string // OpenAPI path template, e.g. /api/workflows/{id}/signal
	// handlerName is the handler this operation's serve calls, as a checked
	// name. Empty on external (version) operations, whose handlers live in
	// package engine and are pinned by G3's (method, anchor) set instead.
	handlerName string

	// examplePath is a concrete request path for this operation -- the worked
	// example the matcher test drives and the admin probes use. It may carry a
	// query string; splitting it raw would make a query parameter a path part,
	// so consumers parse it as a URL first.
	examplePath string

	// match reports whether this operation serves (method, parts) and returns
	// the path arguments it needs. Family members only; nil on a method walk,
	// where the route's operations are told apart by method alone.
	match func(method string, parts []string) (args []string, ok bool)
	// parse runs after matching and before the store is resolved. It may write
	// a 400 and return false. Nil when the operation needs no pre-store parse.
	parse func(*apiServer, *routeCall) bool
	// serve runs the operation. Nil on external operations.
	serve func(*apiServer, *routeCall)

	stage routeStage // tenant-named admin route only; see routeStage

	auth          authKind
	admin         bool
	dynamicFamily bool // POST /api/workflows/{name}/start: rendered per definition

	// Doc metadata. Parameter fields feed the OpenAPI operation object.
	tags        []string
	summary     string
	parameters  []apiParameter
	security    []string
	requestBody any
	responses   map[string]any
}

// apiParameter is one OpenAPI path, query or header parameter.
type apiParameter struct {
	name, in, typ string // in: "path" | "query" | "header"; typ: the OpenAPI scalar type
	required      bool
}

// routeCall carries one request through a walk.
type routeCall struct {
	w    http.ResponseWriter
	r    *http.Request
	args []string

	// store is set by dispatchers that resolve it BEFORE matching (the schedule
	// routes) or between matching and serving (the admin routes).
	store engine.WorkflowStore

	// step is the parsed step number of the admin steps/{n}/resolve operation,
	// bound by its parse before the ownership check (400 before 404).
	step int
}

// apiRouteInventory is every registration the binary makes, in one list.
//
// The exclusion entries -- /api/plugins and the "/" SPA catch-all -- are entries
// too, because registerRoutes conditionally registers them and a list that
// omitted them could not account for the registrations a drift guard sees. They
// carry no operations and a non-empty why.
//
// THREE REGISTRATIONS ARE NOT ENTRIES, and must not be made into them: the
// internal listener's GET /internal/holds/{run_id}, which lives on its own mux
// behind --internal-addr; the plugin body-limit router's contributed patterns,
// whose paths are runtime variables; and pprof, registered on DefaultServeMux by
// a blank import behind --pprof-addr. The first two are the drift guard's named
// exemptions, and pprof is excluded by absence -- there is no call site in this
// package for the scan to see.
var apiRouteInventory = []*apiRoute{
	livezRoute,
	readyzRoute,
	healthzRoute,
	metricsRoute,

	adminHealthRoute,
	adminCapabilitiesRoute,
	drainRoute,
	adminTenantsRoute,
	adminRetentionSweepRoute,

	keysRoute,
	keyByIDRoute,
	tenantPolicyRoute,
	schedulesSubtreeRoute,
	schedulesListRoute,
	workflowsSubtreeRoute,
	workflowsListRoute,
	deadLettersSubtreeRoute,
	deadLettersListRoute,

	definitionsGetRoute,
	definitionsPostRoute,
	installLibraryRoute,
	libraryInstallsRoute,
	librariesRoute,
	openAPIDocumentRoute,

	versionsRoute,
	instancesSubtreeRoute,
	adminInstancesRoute,
	adminTenantsSubtreeRoute,

	pluginsRoute,
	spaRoute,
}

// matchOperation returns the first operation on ops whose matcher accepts
// (method, parts), with the arguments it extracted. First wins, so declaration
// order is the matching order -- which is how the order-sensitive arms
// (changes before {id}; promises/{p} before promises/{p}/resolve|reject) are
// preserved without a second rule.
func matchOperation(ops []*apiOperation, method string, parts []string) (*apiOperation, []string, bool) {
	for _, op := range ops {
		if op.match == nil {
			continue
		}
		if args, ok := op.match(method, parts); ok {
			return op, args, true
		}
	}
	return nil, nil, false
}

// matchMethod returns the operation documented for method, or nil. A method walk
// distinguishes its operations by method alone.
func matchMethod(ops []*apiOperation, method string) *apiOperation {
	for _, op := range ops {
		if op.method == method {
			return op
		}
	}
	return nil
}

// matchRoute builds a matcher for a family operation. method "" matches any
// method -- the six tenant-named lifecycle operations are method-agnostic
// because their handlers answer their own 405 with no Allow header, and a
// method-testing matcher here would turn GET .../confirm from 405 into 404. lits
// is the required path shape: an empty entry is a wildcard whose value is
// returned as an argument.
func matchRoute(method string, lits ...string) func(string, []string) ([]string, bool) {
	return func(m string, p []string) ([]string, bool) {
		if method != "" && m != method {
			return nil, false
		}
		if len(p) != len(lits) {
			return nil, false
		}
		var args []string
		for i, lit := range lits {
			if lit == "" {
				args = append(args, p[i])
				continue
			}
			if p[i] != lit {
				return nil, false
			}
		}
		return args, true
	}
}

// opsWithStage returns the operations of a route in one stage, preserving
// declaration order.
func opsWithStage(ops []*apiOperation, stage routeStage) []*apiOperation {
	out := make([]*apiOperation, 0, len(ops))
	for _, op := range ops {
		if op.stage == stage {
			out = append(out, op)
		}
	}
	return out
}

// walkFamily dispatches a route whose members are told apart by the path. parts
// are the decoded path segments after the route's registration pattern, from
// routeSegments (cleat#5032: a name containing "/" arrives as ONE segment).
// st is passed on to each operation's routeCall: the schedule subtree resolves
// it before matching, the rest leave it nil.
//
// A path that matches no operation is the same 404 the switch's default arm
// wrote. That includes a route that is reached with a method its own operation
// does not take (GET /api/schedules/s-1/enable): the family's miss is 404, never
// the dispatcher-level 405 a method walk writes.
func (s *apiServer) walkFamily(rt *apiRoute, w http.ResponseWriter, r *http.Request, parts []string, st engine.WorkflowStore) {
	op, args, ok := matchOperation(opsWithStage(rt.ops, stageDefault), r.Method, parts)
	if !ok {
		s.writeError(w, 404, "not found")
		return
	}
	c := &routeCall{w: w, r: r, args: args, store: st}
	if op.parse != nil && !op.parse(s, c) {
		return
	}
	op.serve(s, c)
}

// walkMethod dispatches a route whose members are told apart by method alone,
// writing the route's Allow header (if it declares one) on a miss.
func (s *apiServer) walkMethod(rt *apiRoute, w http.ResponseWriter, r *http.Request) {
	op := matchMethod(rt.ops, r.Method)
	if op == nil {
		if rt.allow != "" {
			w.Header().Set("Allow", rt.allow)
		}
		s.writeError(w, 405, "method not allowed")
		return
	}
	op.serve(s, &routeCall{w: w, r: r})
}

// dispatcherServe adapts a converted family dispatcher to apiRoute.serve.
//
// THE DISPATCHER-BACKED ROUTES ARE BOUND IN init(), NOT IN THEIR LITERALS, and
// that is not style. A package-level var whose initializer mentions a dispatcher
// depends on that dispatcher, and a dispatcher's body mentions the route var it
// walks, so the two form an initialization cycle the compiler rejects. init()
// is outside the initialization-dependency graph, so binding the edge there
// breaks the cycle while keeping ONE binding: the route var still names its
// dispatcher exactly once (in init), and the dispatcher still names its route
// exactly once (its walk call) -- no pattern-string lookup and no second key.
func dispatcherServe(d func(*apiServer, http.ResponseWriter, *http.Request)) func(*apiServer, *apiRoute, http.ResponseWriter, *http.Request) {
	return func(s *apiServer, _ *apiRoute, w http.ResponseWriter, r *http.Request) {
		d(s, w, r)
	}
}

func init() {
	drainRoute.serve = dispatcherServe((*apiServer).handleDrain)
	keysRoute.serve = dispatcherServe((*apiServer).handleKeys)
	tenantPolicyRoute.serve = dispatcherServe((*apiServer).handleTenantPolicy)
	schedulesSubtreeRoute.serve = dispatcherServe((*apiServer).handleSchedules)
	schedulesListRoute.serve = dispatcherServe((*apiServer).handleSchedulesList)
	workflowsSubtreeRoute.serve = dispatcherServe((*apiServer).handleWorkflows)
	deadLettersSubtreeRoute.serve = dispatcherServe((*apiServer).handleDeadLetters)
	instancesSubtreeRoute.serve = dispatcherServe((*apiServer).handleInstancesRoutes)
	adminInstancesRoute.serve = dispatcherServe((*apiServer).handleAdminRoutes)
	adminTenantsSubtreeRoute.serve = dispatcherServe((*apiServer).handleAdminRoutesForTenant)
}

// routeSegments returns the decoded path segments of r that follow pattern, one
// per "/" in the ENCODED path, so a %2F stays inside its segment (cleat#5032).
//
// Splitting the decoded r.URL.Path cannot do this: it turns the %2F of a schedule
// or definition named "team/x" into a separator, and no request then names the
// stored row. Every segment is unescaped before the comparison against pattern's
// own, so an encoded static prefix (/api/%73chedules/x, which the mux matches
// decoded and has always been served) still routes. One trailing empty segment, a
// literal trailing "/", is dropped, as TrimSuffix(path, "/") dropped it; an empty
// result is the collection, which the caller answers itself. ok is false for a
// prefix that does not match or an escape that does not decode.
func routeSegments(r *http.Request, pattern string) (parts []string, ok bool) {
	want := strings.Split(strings.TrimSuffix(pattern, "/"), "/")
	got := strings.Split(r.URL.EscapedPath(), "/")
	if len(got) < len(want) {
		return nil, false
	}
	dec := make([]string, len(got))
	for i, seg := range got {
		d, err := url.PathUnescape(seg)
		if err != nil {
			return nil, false
		}
		dec[i] = d
	}
	for i, seg := range want {
		if dec[i] != seg {
			return nil, false
		}
	}
	parts = dec[len(want):]
	if n := len(parts); n > 0 && parts[n-1] == "" {
		parts = parts[:n-1]
	}
	return parts, true
}
