package main

// cleat#4877, child A: the route inventory's own guards.
//
// Everything here is tier 1: no database, no environment, no skips. Each guard
// states its recognition rule rather than inferring it, and each states its hole
// in the comment beside it -- a guard that cannot say what it does not look at is
// the shape this repository keeps finding.

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cleat-team/cleat/auth"
	"github.com/cleat-team/cleat/engine"
)

// ---- inventory test fixture ----

func inventoryTestServer() *apiServer {
	ms := &mockStore{}
	w := newTestWorker(ms)
	w.drainCh = make(chan struct{})
	return &apiServer{
		store:       ms,
		worker:      w,
		maxBodySize: 1 << 20,
		factory:     &fakeStoreFactory{fallback: ms},
		spa: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(spaMarker))
		}),
	}
}

// ---- 1. well-formedness ----

// TestTheRouteInventoryIsWellFormed is the inventory's structural guard. It also
// LOGS the counts the PR body derives its figures from (routes/operations/
// exclusion entries) -- never a hand census.
func TestTheRouteInventoryIsWellFormed(t *testing.T) {
	D := definedHandlers(t)

	patterns := map[string]string{}
	docOps := map[string]string{}
	var routes, ops, exclusion int

	for _, rt := range apiRouteInventory {
		routes++
		label := rt.pattern
		if rt.external {
			label = strings.Join(rt.patterns, ",")
		}
		if label == "" {
			t.Errorf("route with no registration pattern: external=%v ops=%d", rt.external, len(rt.ops))
			continue
		}
		if prev, dup := patterns[label]; dup {
			t.Errorf("pattern %q is registered twice (%s and %s); http.ServeMux panics on a duplicate",
				label, prev, label)
		}
		patterns[label] = label

		if rt.external {
			if rt.pattern != "" {
				t.Errorf("external route %s carries a local pattern %q; its registrations are rt.patterns", label, rt.pattern)
			}
			if len(rt.patterns) == 0 {
				t.Errorf("external route %s has no patterns", label)
			}
			if rt.serve != nil {
				t.Errorf("external route %s has a serve; the installer owns its handler", label)
			}
		} else {
			if rt.pattern == "" {
				t.Errorf("non-external route %s has no pattern", label)
			}
			if rt.serve == nil {
				t.Errorf("route %q has no serve", rt.pattern)
			}
			if len(rt.ops) > 0 && rt.handlerName == "" {
				t.Errorf("route %q has operations but no handlerName; well-formedness cannot check it", rt.pattern)
			}
		}
		if rt.handlerName != "" && !D[rt.handlerName] {
			t.Errorf("route %q names handler %q, which is not defined in this package's production files",
				label, rt.handlerName)
		}

		if len(rt.ops) == 0 {
			exclusion++
			if strings.TrimSpace(rt.why) == "" {
				t.Errorf("route %q carries no operations and no why; an exclusion must say why it is excluded", label)
			}
		}

		if rt.allow != "" {
			want := map[string]bool{}
			for _, op := range rt.ops {
				want[op.method] = true
			}
			got := map[string]bool{}
			for _, m := range strings.Split(rt.allow, ",") {
				got[strings.TrimSpace(m)] = true
			}
			if len(want) != len(got) {
				t.Errorf("route %q declares Allow %q but its operations are %v", label, rt.allow, sortedBoolKeys(want))
			}
			for m := range want {
				if !got[m] {
					t.Errorf("route %q declares Allow %q, which omits its %s operation", label, rt.allow, m)
				}
			}
		}

		for _, op := range rt.ops {
			ops++
			if op.method == "" || op.template == "" {
				t.Errorf("route %q has an operation with an empty method or template", label)
				continue
			}
			key := op.method + " " + op.template
			if prev, dup := docOps[key]; dup {
				t.Errorf("operation %q is documented twice (route %s and %s)", key, prev, label)
			}
			docOps[key] = label

			if op.examplePath == "" {
				t.Errorf("operation %q has no examplePath; the matcher test and the admin probes need one", key)
			}
			if strings.TrimSpace(op.summary) == "" {
				t.Errorf("operation %q has no summary", key)
			}

			if rt.external {
				if op.match != nil || op.serve != nil {
					t.Errorf("external operation %q carries a matcher or a serve; its identity is G3's (method, anchor) set", key)
				}
				if op.handlerName != "" {
					t.Errorf("external operation %q names handler %q, which is in another package; G3 pins its identity instead",
						key, op.handlerName)
				}
				continue
			}

			if op.handlerName == "" || !D[op.handlerName] {
				t.Errorf("operation %q names handler %q, which is not defined in this package's production files",
					key, op.handlerName)
			}

			switch {
			case op.match != nil:
				// A family operation: it must be able to serve what it matched.
				if op.serve == nil {
					t.Errorf("family operation %q has a matcher but no serve", key)
				}
			case len(rt.ops) > 1:
				// A method walk: two operations behind one registration, told
				// apart by method, each with its own serve.
				if op.serve == nil {
					t.Errorf("method-walk operation %q has no serve", key)
				}
			default:
				// A single-handler route: the route's serve is the operation, so
				// the operation carries the route's identity and nothing calls a
				// second, dead serve.
				if rt.handlerName != op.handlerName {
					t.Errorf("single-handler route %q names %q but its one operation names %q; they must agree",
						rt.pattern, rt.handlerName, op.handlerName)
				}
			}
		}
	}

	if routes == 0 || ops == 0 {
		t.Fatalf("the inventory is empty (routes=%d operations=%d): every guard below would pass vacuously", routes, ops)
	}
	// The PR body's derivation. Read these numbers from this log, never from a
	// hand count.
	t.Logf("routes=%d operations=%d exclusion=%d", routes, ops, exclusion)
}

// ---- 2. matcher test ----

// TestEveryInventoryOperationMatchesItsOwnExample drives every family operation's
// worked example through its route's ordered match and asserts the WINNER is the
// operation itself. The assertion is on the winner, not on a boolean: the {id}
// catch-all legitimately accepts "changes", so asking whether it matches proves
// nothing -- asking whether it wins is the property declaration order protects.
func TestEveryInventoryOperationMatchesItsOwnExample(t *testing.T) {
	for _, rt := range apiRouteInventory {
		if rt.external {
			continue
		}
		for _, op := range rt.ops {
			if op.match == nil {
				continue
			}
			op := op
			t.Run(rt.pattern+" "+op.method+" "+op.template, func(t *testing.T) {
				parts, err := exampleParts(rt, op)
				if err != nil {
					t.Fatalf("example path %q: %v", op.examplePath, err)
				}
				candidates := opsWithStage(rt.ops, op.stage)
				got, _, ok := matchOperation(candidates, op.method, parts)
				if !ok {
					t.Fatalf("%s %s matches no operation; parts=%q", op.method, op.examplePath, parts)
				}
				if got != op {
					t.Fatalf("%s %s dispatched to %q, not to itself (%q): declaration order or a matcher is wrong",
						op.method, op.examplePath, got.template, op.template)
				}
			})
		}
	}
}

// TestNeighbouringOperationsRejectEachOther pins the pairs the plan names, as
// rejections rather than as winners: a matcher that is too wide must be visible
// here even when declaration order happens to save the winner assertion above.
func TestNeighbouringOperationsRejectEachOther(t *testing.T) {
	workflows := opByTemplate(t, workflowsSubtreeRoute, "/api/workflows/changes")
	runID := opByTemplate(t, workflowsSubtreeRoute, "/api/workflows/{id}")
	if _, ok := workflows.match(http.MethodGet, []string{"RUN"}); ok {
		t.Error("the change-feed matcher accepts a run id")
	}
	if _, ok := runID.match(http.MethodGet, []string{"changes"}); !ok {
		// Expected: the {id} matcher is deliberately wide; what makes "changes"
		// safe is the ORDER, which the winner test pins. Stated here so a reader
		// does not "fix" the wide matcher.
		t.Log("{id} accepts \"changes\", as designed: order is what protects the change feed")
	}

	promise := opByTemplate(t, workflowsSubtreeRoute, "/api/workflows/{id}/promises/{promise_id}")
	resolve := opByTemplate(t, workflowsSubtreeRoute, "/api/workflows/{id}/promises/{promise_id}/resolve")
	if _, ok := promise.match(http.MethodGet, []string{"RUN", "promises", "P", "resolve"}); ok {
		t.Error("the promises/{p} matcher accepts a four-part resolve path")
	}
	if _, ok := resolve.match(http.MethodPost, []string{"RUN", "promises", "P"}); ok {
		t.Error("the resolve matcher accepts a three-part promise path")
	}

	tagsList := opByTemplate(t, workflowsSubtreeRoute, "/api/workflows/{name}/tags")
	if _, ok := tagsList.match(http.MethodGet, []string{"DEF", "tags", "T"}); ok {
		t.Error("the tags-list matcher accepts a three-part tag path")
	}

	bareTenant := opByTemplate(t, adminTenantsSubtreeRoute, "/api/admin/tenants/{tenant}")
	if _, ok := bareTenant.match(http.MethodDelete, []string{"confirm"}); ok {
		t.Error("the bare-tenant matcher accepts a lifecycle tail")
	}
	if _, ok := bareTenant.match(http.MethodDelete, nil); !ok {
		t.Error("the bare-tenant matcher rejects a bare tenant DELETE")
	}

	forceComplete := opByTemplate(t, adminInstancesRoute, "/api/admin/instances/{id}/force-complete")
	resolveStep := opByTemplate(t, adminInstancesRoute, "/api/admin/instances/{id}/steps/{step}/resolve")
	if _, ok := forceComplete.match(http.MethodPost, []string{"RUN", "steps", "0", "resolve"}); ok {
		t.Error("the force-complete matcher accepts a steps/resolve path")
	}
	if _, ok := resolveStep.match(http.MethodPost, []string{"RUN", "force-complete"}); ok {
		t.Error("the steps/resolve matcher accepts a force-complete path")
	}
}

func opByTemplate(t *testing.T, rt *apiRoute, template string) *apiOperation {
	t.Helper()
	for _, op := range rt.ops {
		if op.template == template {
			return op
		}
	}
	t.Fatalf("route %q has no operation %q", rt.pattern, template)
	return nil
}

// exampleParts turns an operation's worked example into the path parts its walk
// sees. The query string is parsed away FIRST: some examples carry one
// (/api/workflows/RUN/query?key=k), and splitting the raw string would make a
// query parameter a path part.
func exampleParts(rt *apiRoute, op *apiOperation) ([]string, error) {
	u, err := url.Parse(op.examplePath)
	if err != nil {
		return nil, err
	}
	if rt.pattern == "/api/admin/tenants/" {
		// This route has two ordered stages. The tenant-level operations match on
		// the RAW tail (split, never trimmed; nil means "no tail at all", which is
		// what the bare-tenant operation matches). The instance operations are
		// matched by dispatchAdmin on the remainder after "instances/".
		_, tail, hasTail := strings.Cut(strings.TrimPrefix(u.Path, rt.pattern), "/")
		if !hasTail {
			return nil, nil
		}
		if op.stage == stageTenantTail {
			return strings.Split(tail, "/"), nil
		}
		if !strings.HasPrefix(tail, "instances/") {
			return nil, &guardError{"instance example is not under instances/: " + op.examplePath}
		}
		return strings.Split(strings.TrimSuffix(strings.TrimPrefix(tail, "instances/"), "/"), "/"), nil
	}
	rest := strings.TrimPrefix(u.Path, rt.pattern)
	return strings.Split(strings.TrimSuffix(rest, "/"), "/"), nil
}

// ---- 3. registration drift guard (G1) ----

// registrationScan finds every textual route-registration site in a Go source
// file, after comments are stripped. It is the idiom route_table_test.go:151
// already uses. Its hole is stated in TestEveryRegistrationIsTheInventoryLoop.
var registrationScan = regexp.MustCompile(`\bmux\.(Handle|HandleFunc)\(|\bRegisterVersionHandler\(`)

type registrationSite struct {
	file string
	line int
	text string
}

func scanRegistrations(file, src string) []registrationSite {
	stripped := stripGoComments(src)
	var out []registrationSite
	for _, loc := range registrationScan.FindAllStringIndex(stripped, -1) {
		line := 1 + strings.Count(stripped[:loc[0]], "\n")
		end := loc[1] + 40
		if end > len(stripped) {
			end = len(stripped)
		}
		out = append(out, registrationSite{file: file, line: line, text: strings.TrimSpace(stripped[loc[0]:end])})
	}
	return out
}

// registrationExemptions are the registrations that are deliberately not the
// inventory loop. Each names a file and a needle that must resolve to at least
// one real call site there: an exemption that resolves to nothing is a grant
// covering nothing, which is invisible and is the shape cleat#1746 records.
var registrationExemptions = []struct {
	file, needle, why string
}{
	{
		file: "internal_holds.go", needle: "/internal/holds/{run_id}",
		why: "the internal listener's own ServeMux, behind --internal-addr; it is not the public API mux and registerRoutes never sees it",
	},
	{
		file: "plugin_body_limit.go", needle: "r.mux.Handle(pattern",
		why: "the plugin body-limit router's contributed routes; their patterns are runtime variables, so no fixed list can enumerate them",
	},
}

// TestEveryRegistrationIsTheInventoryLoop is G1. Its rule, stated rather than
// invented: after stripping comments, this package's PRODUCTION files must
// contain exactly ONE mux.Handle*/HandleFunc registration that is not a named
// exemption, it must be app.go's inventory loop, it must be inside the loop, and
// its pattern must not be a string literal; and engine.RegisterVersionHandler(
// must appear exactly once, in that same loop.
//
// SCOPE: production files only (*.go minus *_test.go). A fixture registering a
// route on a throwaway mux (auth_test.go:132, the OAuth and wrong-plugin
// fixtures) is not a route the binary serves. The repo's precedent was
// adminRegistrations, which skipped _test.go for the same reason; it was
// re-derived onto the inventory (a_worker_level_admin_route_is_off_by_default_test.go)
// and no longer scans sources, so this is now the only place that states the
// file scope.
//
// HOLE, stated: the scan is textual, so a registration on a differently-named
// mux is invisible to it (r.Handle at plugin_body_limit.go:107 and muxA/muxB in
// plugin_exempt_routes.go are seen only because they are named exemptions or
// do not match \bmux\.). The compensation is that the only mux serving traffic
// is the one passed to registerRoutes, and TestOnlyRegisterRoutesRegistersRoutes
// keeps main.go from registering anything.
func TestEveryRegistrationIsTheInventoryLoop(t *testing.T) {
	files := productionGoFiles(t)
	var all []registrationSite
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		all = append(all, scanRegistrations(f, string(src))...)
	}
	if len(all) == 0 {
		t.Fatal("the registration scan found nothing at all: it read no source, so every assertion below is vacuous")
	}

	exempt := map[string]bool{}
	for _, ex := range registrationExemptions {
		src, err := os.ReadFile(ex.file)
		if err != nil {
			t.Fatalf("exemption %s: %v", ex.file, err)
		}
		if !strings.Contains(stripGoComments(string(src)), ex.needle) {
			t.Errorf("exemption %s (%q) resolves to no call site: the grant covers nothing (%s)", ex.file, ex.needle, ex.why)
		}
		exempt[ex.file] = true
	}

	var loopMux, loopVersions []registrationSite
	for _, site := range all {
		switch {
		case exempt[site.file]:
			continue
		case strings.Contains(site.text, "RegisterVersionHandler("):
			loopVersions = append(loopVersions, site)
		default:
			loopMux = append(loopMux, site)
		}
	}

	if len(loopMux) != 1 {
		t.Fatalf("found %d non-exempt mux registrations, want exactly 1 (the inventory loop): %v", len(loopMux), loopMux)
	}
	if loopMux[0].file != "app.go" {
		t.Errorf("the one registration is in %s, not app.go's registerRoutes", loopMux[0].file)
	}
	if len(loopVersions) != 1 || loopVersions[0].file != "app.go" {
		t.Errorf("engine.RegisterVersionHandler must appear exactly once, in app.go's loop; found %v", loopVersions)
	}

	// Structural half: the one registration sits inside registerRoutes' range
	// loop, and its pattern is a variable. A text scan can count sites and see
	// literals; it cannot see nesting, which is why this half is go/ast.
	checkRegistrationIsInTheLoop(t, "app.go")
}

func checkRegistrationIsInTheLoop(t *testing.T, file string) {
	t.Helper()
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var fn *ast.FuncDecl
	for _, decl := range parsed.Decls {
		if d, ok := decl.(*ast.FuncDecl); ok && d.Name.Name == "registerRoutes" {
			fn = d
		}
	}
	if fn == nil {
		t.Fatalf("%s has no registerRoutes", file)
	}

	isRegistration := func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && id.Name == "mux"
	}

	total := 0
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if isRegistration(n) {
			total++
		}
		return true
	})
	if total != 1 {
		t.Fatalf("registerRoutes contains %d mux.Handle* calls, want exactly 1", total)
	}

	// Inside a range loop?
	inLoop := 0
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		rs, ok := n.(*ast.RangeStmt)
		if !ok {
			return true
		}
		ast.Inspect(rs.Body, func(m ast.Node) bool {
			if isRegistration(m) {
				inLoop++
			}
			return true
		})
		return true
	})
	if inLoop != 1 {
		t.Fatalf("the one registration is not inside a for-range loop in registerRoutes (found %d inside loops); "+
			"do not extract it into a helper -- the rule is that the loop body is the one registration site", inLoop)
	}

	// Its pattern must be a variable, not a literal: a literal registers a route
	// the inventory does not carry.
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if !isRegistration(n) {
			return true
		}
		call := n.(*ast.CallExpr)
		if len(call.Args) == 0 {
			t.Error("registration with no arguments")
			return true
		}
		if _, literal := call.Args[0].(*ast.BasicLit); literal {
			t.Error("the loop registers a string literal; every pattern must come from the inventory (rt.pattern)")
		}
		return true
	})
}

// TestTheRegistrationScannerIgnoresCommentsAndStrings is G1's known-positive:
// the scanner must see a real registration, a literal argument and the version
// installer, and must not see a comment or a prose mention.
func TestTheRegistrationScannerIgnoresCommentsAndStrings(t *testing.T) {
	for _, tc := range []struct {
		name string
		src  string
		want int
	}{
		{"real registration", "func f() {\n\tmux.HandleFunc(rt.pattern, h)\n}\n", 1},
		{"commented out", "func f() {\n\t// mux.HandleFunc(\"/x\", h)\n}\n", 0},
		{"discussed in prose", "// main() no longer calls mux.HandleFunc itself.\nfunc f() {}\n", 0},
		{"inside a block comment", "/*\nmux.Handle(\"/x\", h)\n*/\nfunc f() {}\n", 0},
		{"version installer", "func f() {\n\tengine.RegisterVersionHandler(mux, s)\n}\n", 1},
		// r.mux.Handle IS seen (the \bmux\. boundary matches after a dot), which is
		// why plugin_body_limit.go is a named exemption. muxA is not.
		{"r.mux is seen, muxA is not", "func f() {\n\tmuxA.Handle(\"/x\", h)\n\tr.mux.Handle(p, h)\n}\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := len(scanRegistrations("x.go", tc.src)); got != tc.want {
				t.Errorf("scanned %d registrations, want %d, for:\n%s", got, tc.want, tc.src)
			}
		})
	}
}

// ---- 4. dispatch-arm guard (G2) ----

// dispatcherBodies is the recognition rule for "dispatcher body": these eleven
// functions are the hand-written switches this change replaces, named here so
// the guard does not infer the set. Call sites outside them are not the arm
// scan's subject; they are covered by the D/S/E accounting below.
var dispatcherBodies = []struct{ file, fn string }{
	{"server.go", "handleWorkflows"},
	{"api_instances.go", "handleInstancesRoutes"},
	{"app.go", "handleDeadLetters"},
	{"server.go", "handleSchedules"},
	{"server.go", "handleSchedulesList"},
	{"server.go", "handleDrain"},
	{"api_keys.go", "handleKeys"},
	{"api_tenant_policy.go", "handleTenantPolicy"},
	{"api_admin.go", "handleAdminRoutes"},
	{"api_admin.go", "handleAdminRoutesForTenant"},
	{"api_admin.go", "dispatchAdmin"},
}

// emptyRemainderDelegates are the handler references a dispatcher body may still
// carry: the mux routes /x and /x/ to two registrations, and each subtree
// delegates its empty remainder to the collection handler.
var emptyRemainderDelegates = map[string]string{
	"handleWorkflowsList":   "the empty remainder of /api/workflows/ is the /api/workflows collection",
	"handleSchedulesList":   "the empty remainder of /api/schedules/ is the /api/schedules collection",
	"handleDeadLettersList": "the empty remainder of /api/dead-letters/ is /api/dead-letters",
}

// unreachableHandlers is E: the mechanical remainder D \ (S ∪ G), each entry with
// the reason it is not a route target. The guard computes the remainder and
// requires this map to EQUAL it in both directions, so an entry that covers
// nothing fails and an unaccounted-for handler fails.
var unreachableHandlers = map[string]string{
	"handleAdminOpError": "the shared admin error mapper: called from handler bodies (api_admin.go), not reached by any route of its own",
}

// TestEveryDispatchArmIsAnInventoryEntry is G2.
//
// D = every func (s *apiServer) handle… and func handle… defined in production files.
// S = every handler name used as an identifier in the inventory files, computed on
//
//	comment-AND-STRING-stripped source. Strings are stripped because handlerName,
//	summary and why are strings in those very files: a handler named only in a
//	handlerName field would otherwise keep its handler in S after its entry was
//	deleted, and the deleted-entry mutation would stay green -- the "a grep a
//	retraction satisfies" trap inside the guard that carries it.
//
// G = emptyRemainderDelegates.
// E = the remainder, declared above with a why, and required to equal the computed one.
//
// Clause (b): each of the eleven bodies is parsed with go/ast and must contain no
// switch statement and no s.handle… reference in call or value form outside G.
// The value form matters: today's dispatchAdmin binds actions in ASSIGNMENT form
// (action = s.handleAdminForceComplete), which a call-site diff cannot see.
//
// HOLE, stated: a fully-inline arm written as a bare `if` that writes its own
// response carries no handler symbol and no switch, so both scans stay green
// over it. The compensation is that the conversions remove every switch and
// handler reference from these bodies, the matcher test pins each operation
// dispatching to itself, and well-formedness pins that every walked operation
// has a serve.
func TestEveryDispatchArmIsAnInventoryEntry(t *testing.T) {
	D := definedHandlers(t)
	S := handlerIdentsInInventoryFiles(t)

	if len(D) == 0 || len(S) == 0 {
		t.Fatalf("empty set (D=%d S=%d): every assertion below would pass vacuously", len(D), len(S))
	}

	var unresolved []string
	for name := range S {
		if !D[name] {
			unresolved = append(unresolved, name)
		}
	}
	if len(unresolved) > 0 {
		sort.Strings(unresolved)
		t.Errorf("the inventory names %d handler(s) this package does not define: %v", len(unresolved), unresolved)
	}

	computed := map[string]bool{}
	for name := range D {
		if S[name] || emptyRemainderDelegates[name] != "" {
			continue
		}
		computed[name] = true
	}
	for name := range computed {
		if _, ok := unreachableHandlers[name]; !ok {
			t.Errorf("%s is defined but reached by no inventory entry, delegate or recorded why: either it is dead "+
				"(delete it, or wire it up), or add it to unreachableHandlers with the reason", name)
		}
	}
	for name := range unreachableHandlers {
		if !computed[name] {
			t.Errorf("unreachableHandlers records %s, but the introduced remainder does not contain it: the grant "+
				"covers nothing (stale entry)", name)
		}
	}

	checkDispatcherBodies(t)
}

// checkDispatcherBodies is G2's clause (b).
func checkDispatcherBodies(t *testing.T) {
	t.Helper()
	byFile := map[string]*ast.File{}
	fset := token.NewFileSet()
	for _, d := range dispatcherBodies {
		parsed, ok := byFile[d.file]
		if !ok {
			var err error
			parsed, err = parser.ParseFile(fset, d.file, nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", d.file, err)
			}
			byFile[d.file] = parsed
		}
		var fn *ast.FuncDecl
		for _, decl := range parsed.Decls {
			if f, ok := decl.(*ast.FuncDecl); ok && f.Name.Name == d.fn {
				fn = f
			}
		}
		if fn == nil || fn.Body == nil {
			t.Fatalf("%s not found in %s: the dispatcher set in this guard has drifted from the code", d.fn, d.file)
		}

		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.SwitchStmt:
				t.Errorf("%s still contains a switch statement: the conversion replaces every switch with the walk, "+
					"and a hand-added arm's natural shape is a case", d.fn)
			case *ast.SelectorExpr:
				id, ok := node.X.(*ast.Ident)
				if !ok || id.Name != "s" || !isHandlerName(node.Sel.Name) {
					return true
				}
				if emptyRemainderDelegates[node.Sel.Name] != "" {
					return true
				}
				t.Errorf("%s references %s outside the empty-remainder delegates: a dispatch arm with no inventory "+
					"entry (or a second enumeration)", d.fn, node.Sel.Name)
			}
			return true
		})
	}
}

// ---- 5. the version operations (G3) ----

// TestVersionOperationsMatchTheEngineDispatch is G3. It parses
// engine/version_handler.go -- another package's dispatch source, the
// cross-package textual idiom the repo already uses -- and requires the inventory's
// external (method, anchor) set to equal what that source derives.
//
// The derivation: an anchor is "" (the /api/versions exact match), "stale", "gc",
// "by-name/{name}" and "by-name/tags" (two and three segments), "{name}"
// (len(parts)==1), or one of the switch action literals; each anchor's
// handler is the h.<name>( it dispatches to, and the method is that handler's own
// `r.Method != http.MethodX` check.
//
// HOLE, stated: a textual read of another package's dispatch. It cannot see a
// handler added by a mechanism the source does not spell out -- but it does fail
// on any difference between the two sets, in either direction.
func TestVersionOperationsMatchTheEngineDispatch(t *testing.T) {
	src, err := os.ReadFile("../../engine/version_handler.go")
	if err != nil {
		t.Fatalf("read ../../engine/version_handler.go: %v", err)
	}
	derived, err := deriveVersionOperations(string(src))
	if err != nil {
		t.Fatalf("derive version dispatch: %v", err)
	}

	inventory := map[string]bool{}
	for _, op := range versionsRoute.ops {
		inventory[op.method+" "+versionAnchor(op.template)] = true
	}

	if len(derived) == 0 || len(inventory) == 0 {
		t.Fatalf("empty set (derived=%d inventory=%d): the comparison would pass vacuously", len(derived), len(inventory))
	}
	t.Logf("derived from engine/version_handler.go: %v", sortedBoolKeys(derived))
	t.Logf("carried by the inventory:              %v", sortedBoolKeys(inventory))

	for k := range derived {
		if !inventory[k] {
			t.Errorf("engine/version_handler.go dispatches %q, which the inventory does not carry", k)
		}
	}
	for k := range inventory {
		if !derived[k] {
			t.Errorf("the inventory carries %q, which engine/version_handler.go does not dispatch", k)
		}
	}

	// The REGISTRATION half (cleat#4986): versionsRoute.patterns is what the
	// router installs the versions handler at, and it was typed by hand. A
	// pattern the engine registers that the inventory omits is a prefix the
	// router serves undocumented; one the inventory carries that the engine does
	// not register documents a prefix nobody serves.
	registered, err := deriveVersionRegistrations(string(src))
	if err != nil {
		t.Fatalf("derive version registrations: %v", err)
	}
	patterns := map[string]bool{}
	for _, p := range versionsRoute.patterns {
		patterns[p] = true
	}
	for p := range registered {
		if !patterns[p] {
			t.Errorf("engine.RegisterVersionHandler registers %q, which versionsRoute.patterns does not carry", p)
		}
	}
	for p := range patterns {
		if !registered[p] {
			t.Errorf("versionsRoute.patterns carries %q, which engine.RegisterVersionHandler does not register", p)
		}
	}
}

var versionRegistrationRe = regexp.MustCompile(`mux\.HandleFunc\("([^"]+)"`)

// deriveVersionRegistrations returns the mux patterns RegisterVersionHandler's
// BODY registers, read from comment-stripped source. It is scoped to that one
// function: a HandleFunc elsewhere in the file (or in a comment, or in a string
// the stripper keeps) is not a registration of the versions handler. An empty
// result is an error, not a pass.
func deriveVersionRegistrations(src string) (map[string]bool, error) {
	stripped := stripGoComments(src)
	start := strings.Index(stripped, "func RegisterVersionHandler(")
	if start < 0 {
		return nil, &guardError{"func RegisterVersionHandler not found"}
	}
	body := stripped[start:]
	if end := strings.Index(body, "\n}\n"); end >= 0 {
		body = body[:end]
	}
	out := map[string]bool{}
	for _, m := range versionRegistrationRe.FindAllStringSubmatch(body, -1) {
		out[m[1]] = true
	}
	if len(out) == 0 {
		return nil, &guardError{"RegisterVersionHandler registers no mux pattern"}
	}
	return out, nil
}

// TestTheVersionRegistrationParseSeesOnlyTheRegistrations gives
// deriveVersionRegistrations a known-positive and its negative cases: a
// registration in a comment, one outside RegisterVersionHandler, and an empty
// body. Without them a parse that over- or under-matched would still pass the
// real-tree comparison above.
func TestTheVersionRegistrationParseSeesOnlyTheRegistrations(t *testing.T) {
	src := "package engine\n\n" +
		"func RegisterVersionHandler(mux *http.ServeMux, r R) {\n" +
		"\t// mux.HandleFunc(\"/api/commented\", h.x)\n" +
		"\tmux.HandleFunc(\"/api/versions\", h.a)\n" +
		"\tmux.HandleFunc(\"/api/versions/\", h.a)\n" +
		"}\n\n" +
		"func other(mux *http.ServeMux) {\n" +
		"\tmux.HandleFunc(\"/api/elsewhere\", h.b)\n" +
		"}\n"
	got, err := deriveVersionRegistrations(src)
	if err != nil {
		t.Fatalf("derive: %v", err)
	}
	if want := []string{"/api/versions", "/api/versions/"}; !reflect.DeepEqual(sortedBoolKeys(got), want) {
		t.Errorf("registrations = %v, want exactly %v (a comment and another function must not count)", sortedBoolKeys(got), want)
	}
	if _, err := deriveVersionRegistrations("package engine\n\nfunc RegisterVersionHandler(mux *http.ServeMux) {\n}\n"); err == nil {
		t.Error("an empty RegisterVersionHandler body derived no error, so a parse that finds nothing would pass")
	}
	if _, err := deriveVersionRegistrations("package engine\n"); err == nil {
		t.Error("a source with no RegisterVersionHandler derived no error")
	}
}

func versionAnchor(template string) string {
	if template == "/api/versions" {
		return ""
	}
	// by-name/{name} and by-name/{name}/tags are told apart from the legacy
	// {name} listing by their arity, which the anchor names (cleat#5031).
	if rest, ok := strings.CutPrefix(template, "/api/versions/by-name/"); ok {
		if rest == "{name}" {
			return "by-name/{name}"
		}
		if rest == "{name}/tags" {
			return "by-name/tags"
		}
	}
	if i := strings.LastIndex(template, "/"); i >= 0 {
		return template[i+1:]
	}
	return template
}

var (
	versionFuncRe   = regexp.MustCompile(`(?m)^func \(h \*versionHandler\) ([A-Za-z0-9_]+)\(`)
	versionMethodRe = regexp.MustCompile(`r\.Method != http\.Method([A-Za-z]+)`)
	versionAnchorRe = []struct {
		anchor string
		re     *regexp.Regexp
	}{
		{"", regexp.MustCompile(`len\(parts\) == 0 \|\| \(len\(parts\) == 1 && parts\[0\] == ""\) \{[\s\S]*?h\.([A-Za-z0-9_]+)\(`)},
		{"stale", regexp.MustCompile(`parts\[0\] == "stale" \{[\s\S]*?h\.([A-Za-z0-9_]+)\(`)},
		{"gc", regexp.MustCompile(`parts\[0\] == "gc"[\s\S]*?h\.([A-Za-z0-9_]+)\(`)},
		{"by-name/{name}", regexp.MustCompile(`len\(parts\) == 2 && parts\[0\] == "by-name" \{[\s\S]*?h\.([A-Za-z0-9_]+)\(`)},
		{"by-name/tags", regexp.MustCompile(`len\(parts\) == 3 && parts\[0\] == "by-name" && parts\[2\] == "tags" \{[\s\S]*?h\.([A-Za-z0-9_]+)\(`)},
		{"{name}", regexp.MustCompile(`len\(parts\) == 1 \{[\s\S]*?h\.([A-Za-z0-9_]+)\(`)},
	}
	versionActionRe = regexp.MustCompile(`case "(deprecate|restore|purge)":[\s\S]*?h\.([A-Za-z0-9_]+)\(`)
)

func deriveVersionOperations(src string) (map[string]bool, error) {
	stripped := stripGoComments(src)

	// Handler bodies, so each handler's own method check is what supplies the
	// method -- the same value the guard compares against.
	bodies := map[string]string{}
	locs := versionFuncRe.FindAllStringSubmatchIndex(stripped, -1)
	for i, loc := range locs {
		name := stripped[loc[2]:loc[3]]
		end := len(stripped)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		bodies[name] = stripped[loc[1]:end]
	}
	methodOf := func(name string) string {
		body, ok := bodies[name]
		if !ok {
			return ""
		}
		m := versionMethodRe.FindStringSubmatch(body)
		if m == nil {
			return ""
		}
		return strings.ToUpper(m[1])
	}

	out := map[string]bool{}
	for _, a := range versionAnchorRe {
		m := a.re.FindStringSubmatch(stripped)
		if m == nil {
			return nil, &guardError{"no dispatch site found for anchor " + a.anchor}
		}
		method := methodOf(m[1])
		if method == "" {
			return nil, &guardError{"handler " + m[1] + " has no r.Method check"}
		}
		out[method+" "+a.anchor] = true
	}
	for _, m := range versionActionRe.FindAllStringSubmatch(stripped, -1) {
		method := methodOf(m[2])
		if method == "" {
			return nil, &guardError{"handler " + m[2] + " has no r.Method check"}
		}
		out[method+" "+m[1]] = true
	}
	return out, nil
}

type guardError struct{ msg string }

func (e *guardError) Error() string { return e.msg }

// ---- source helpers ----

// productionGoFiles returns the package's non-test Go files.
func productionGoFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	if len(out) == 0 {
		t.Fatal("no production .go files found")
	}
	return out
}

// inventoryGoFiles returns the files that carry inventory entries.
func inventoryGoFiles(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !strings.HasPrefix(n, "routes") || !strings.HasSuffix(n, ".go") || strings.HasSuffix(n, "_test.go") {
			continue
		}
		out = append(out, n)
	}
	sort.Strings(out)
	if len(out) == 0 {
		t.Fatal("no inventory .go files found")
	}
	return out
}

// definedHandlers computes D with go/ast: every `func (s *apiServer) handle…`
// and every `func handle…` defined in a production file. A handler on another
// receiver (handleInternalHolds is func (w *Worker) …) is NOT in D.
func definedHandlers(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, file := range productionGoFiles(t) {
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !isHandlerName(fn.Name.Name) {
				continue
			}
			if fn.Recv == nil {
				out[fn.Name.Name] = true
				continue
			}
			if len(fn.Recv.List) != 1 {
				continue
			}
			if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
				if id, ok := star.X.(*ast.Ident); ok && id.Name == "apiServer" {
					out[fn.Name.Name] = true
				}
			}
		}
	}
	return out
}

func isHandlerName(name string) bool {
	return len(name) > len("handle") && strings.HasPrefix(name, "handle") &&
		name[len("handle")] >= 'A' && name[len("handle")] <= 'Z'
}

var handlerIdentRe = regexp.MustCompile(`^handle[A-Z][A-Za-z0-9_]*$`)

// handlerIdentsInInventoryFiles computes S, rooted at MEMBERSHIP IN THE
// INVENTORY rather than at everything the routes files happen to mention.
//
// That rooting is load-bearing, and it is what makes the deleted-entry mutation
// go red. A scan of every identifier in the routes files would see the handler
// named by a route VAR that is no longer in apiRouteInventory -- the var and its
// init()-bound serve survive a deleted list entry -- so the handler would stay
// in S and the guard would stay green over a route the router no longer
// registers. Here a handler counts only if it is referenced from the value of a
// route listed in apiRouteInventory, or from an init() assignment to one:
//
//   - the listed route names come from apiRouteInventory's own composite literal;
//   - per listed name, its value spec (the &apiRoute{...} literal) and every
//     `NAME.serve = ...` assignment are walked for handler identifiers.
//
// Strings need no stripping under this reading: a handlerName/summary/why string
// is not an *ast.Ident at all, so it cannot enter S. (The previous reading
// stripped string literals to get the same effect.)
func handlerIdentsInInventoryFiles(t *testing.T) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()

	// route name -> the expressions that define or complete it
	reachable := map[string][]ast.Node{}
	listed := map[string]bool{}

	for _, file := range inventoryGoFiles(t) {
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			switch d := decl.(type) {
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					vs, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, name := range vs.Names {
						if name.Name == "apiRouteInventory" {
							collectListedRoutes(vs, listed)
							continue
						}
						if i < len(vs.Values) {
							reachable[name.Name] = append(reachable[name.Name], vs.Values[i])
						}
					}
				}
			case *ast.FuncDecl:
				if d.Name.Name != "init" || d.Body == nil {
					continue
				}
				ast.Inspect(d.Body, func(n ast.Node) bool {
					as, ok := n.(*ast.AssignStmt)
					if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
						return true
					}
					sel, ok := as.Lhs[0].(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "serve" {
						return true
					}
					id, ok := sel.X.(*ast.Ident)
					if !ok {
						return true
					}
					reachable[id.Name] = append(reachable[id.Name], as.Rhs[0])
					return true
				})
			}
		}
	}

	if len(listed) == 0 {
		t.Fatal("apiRouteInventory lists no routes: S would be empty and every assertion would pass vacuously")
	}

	// A listed route's value may CALL a constructor (adminInstanceOperations,
	// tenantTailOperation) whose body carries the handler identifiers. Follow
	// calls made from a reachable expression into functions defined in these
	// files, transitively, so membership stays rooted at the inventory.
	funcs := map[string]*ast.FuncDecl{}
	for _, file := range inventoryGoFiles(t) {
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				funcs[fn.Name.Name] = fn
			}
		}
	}

	out := map[string]bool{}
	visitedFn := map[string]bool{}
	var visit func(ast.Node)
	visit = func(root ast.Node) {
		ast.Inspect(root, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && handlerIdentRe.MatchString(id.Name) {
				out[id.Name] = true
			}
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok {
					if fn := funcs[id.Name]; fn != nil && !visitedFn[id.Name] {
						visitedFn[id.Name] = true
						visit(fn.Body)
					}
				}
			}
			return true
		})
	}
	for name := range listed {
		for _, expr := range reachable[name] {
			visit(expr)
		}
	}
	return out
}

// collectListedRoutes reads the route names from apiRouteInventory's composite
// literal: `var apiRouteInventory = []*apiRoute{ livezRoute, ... }`.
func collectListedRoutes(vs *ast.ValueSpec, into map[string]bool) {
	for _, v := range vs.Values {
		lit, ok := v.(*ast.CompositeLit)
		if !ok {
			continue
		}
		for _, elt := range lit.Elts {
			if id, ok := elt.(*ast.Ident); ok {
				into[id.Name] = true
			}
		}
	}
}

func sortedBoolKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- 6. exact-route registration, the 405/Allow/400 matrix, and the re-emit ----

// TestEveryExactRouteIsRegisteredAtItsDocumentedPattern probes every documented
// operation through a mux built by registerRoutes and asserts the pattern
// ServeMux matched is the operation's route pattern. The request's method comes
// from the operation: for the five method-prefixed patterns, mux.Handler without
// the documented method returns ServeMux's own 405 handler, which carries no
// route pattern.
func TestEveryExactRouteIsRegisteredAtItsDocumentedPattern(t *testing.T) {
	mux := registerRoutes(http.NewServeMux(), inventoryTestServer())

	for _, rt := range apiRouteInventory {
		if rt.external {
			continue
		}
		for _, op := range rt.ops {
			op := op
			t.Run(rt.pattern+" "+op.method+" "+op.template, func(t *testing.T) {
				req := httptest.NewRequest(op.method, op.examplePath, nil)
				_, pattern := mux.Handler(req)
				if pattern != rt.pattern {
					t.Fatalf("%s %s is served by pattern %q, want %q", op.method, op.examplePath, pattern, rt.pattern)
				}
			})
		}
	}
}

// TestMethodMissesKeepTheirStatusAndAllowHeader pins the answers that a naive
// walk would change: the status, whether an Allow header is present, and its
// value. Rows marked authenticated are probed with a tenant key because their
// route resolves the store BEFORE matching -- an unauthenticated probe would
// answer 401 and the row would pass for the wrong reason.
func TestMethodMissesKeepTheirStatusAndAllowHeader(t *testing.T) {
	withAdminAPI(t, true)
	mux := registerRoutes(http.NewServeMux(), inventoryTestServer())
	tenant := uuid.New()

	do := func(method, target string, authenticated bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(`{}`))
		if authenticated {
			req = req.WithContext(auth.WithTenantID(req.Context(), tenant))
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct {
		name, method, target string
		authenticated        bool
		wantStatus           int
		wantAllow            string
	}{
		{"keys", http.MethodPatch, "/api/keys", false, http.StatusMethodNotAllowed, "GET, POST"},
		{"tenant policy", http.MethodPatch, "/api/tenant/policy", false, http.StatusMethodNotAllowed, "GET, PUT"},
		{"drain", http.MethodPatch, "/api/admin/drain", false, http.StatusMethodNotAllowed, ""},
		{"schedules list", http.MethodPatch, "/api/schedules", true, http.StatusMethodNotAllowed, ""},
		{"schedules subtree: wrong method is 404, not 405", http.MethodGet, "/api/schedules/s-1/enable", true, http.StatusNotFound, ""},
		{"schedules subtree: unknown tail", http.MethodGet, "/api/schedules/s-1/bogus", true, http.StatusNotFound, ""},
		{"schedules subtree: the guarded route takes POST only, and a miss is 404", http.MethodGet, "/api/schedules/s-1/set-enabled-guarded", true, http.StatusNotFound, ""},
		{"admin id-only empty remainder", http.MethodGet, "/api/admin/instances/", false, http.StatusBadRequest, ""},
		{"admin tenant-named empty remainder", http.MethodGet, "/api/admin/tenants/" + uuid.NewString() + "/instances/", false, http.StatusBadRequest, ""},
		{"lifecycle handler's own 405", http.MethodGet, "/api/admin/tenants/" + uuid.NewString() + "/confirm", false, http.StatusMethodNotAllowed, ""},
		{"drop-plan handler's own 405", http.MethodPost, "/api/admin/tenants/" + uuid.NewString() + "/drop-plan", false, http.StatusMethodNotAllowed, ""},
		{"admin lifecycle: trailing slash is 404", http.MethodPost, "/api/admin/tenants/" + uuid.NewString() + "/confirm/", false, http.StatusNotFound, ""},
		{"openapi document's own 405", http.MethodPost, "/api/openapi.json", false, http.StatusMethodNotAllowed, ""},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			rec := do(tc.method, tc.target, tc.authenticated)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s %s = %d %q, want %d", tc.method, tc.target, rec.Code, strings.TrimSpace(rec.Body.String()), tc.wantStatus)
			}
			if got := rec.Header().Get("Allow"); got != tc.wantAllow {
				t.Fatalf("%s %s Allow = %q, want %q", tc.method, tc.target, got, tc.wantAllow)
			}
		})
	}
}

// TestTheTenantNamedAdminWalkHandsTheStoreTheCanonicalTenant pins the
// normalisation at the boundary: the walk parses the tenant and hands the store
// tid.String(), never the raw path spelling. uuid.Parse admits several spellings
// and the raw string reaches a CREATE DATABASE statement on MySQL, so a walk
// that preserved every status while forwarding the raw tenant would pass every
// other test in this file.
func TestTheTenantNamedAdminWalkHandsTheStoreTheCanonicalTenant(t *testing.T) {
	withAdminAPI(t, true)

	const canonical = "00000000-0000-4000-8000-0000000000aa"
	mixedCase := strings.ToUpper(canonical)
	if mixedCase == canonical {
		t.Fatal("the example tenant is not distinguishable by case")
	}

	reached := false
	ms := &mockStore{}
	ms.adminForceCompleteFn = func(context.Context, string, int64, string, string) error {
		reached = true
		return nil
	}
	ms.getWorkflowByIDFn = func(context.Context, string) (*engine.WorkflowInstance, error) {
		return &engine.WorkflowInstance{ID: "wf-1", TenantID: canonical}, nil
	}
	factory := &fakeStoreFactory{fallback: ms}
	api := &apiServer{store: ms, worker: newTestWorker(ms), maxBodySize: 1 << 20, factory: factory}
	mux := registerRoutes(http.NewServeMux(), api)

	req := httptest.NewRequest(http.MethodPost,
		"/api/admin/tenants/"+mixedCase+"/instances/wf-1/force-complete",
		strings.NewReader(`{"generation":1,"result":"{}"}`))
	req.Header.Set("X-Confirm", "force-complete")
	req = req.WithContext(auth.WithOperator(req.Context(), auth.Operator{KeyID: uuid.NewString()}))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("force-complete through the tenant-named route = %d %q", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
	if !reached {
		t.Fatal("the operation did not reach the store, so the tenant assertion below is vacuous")
	}
	if len(factory.opened) == 0 {
		t.Fatal("no store was opened for the named tenant")
	}
	if factory.opened[0] != canonical {
		t.Fatalf("the walk opened a store for %q, want the canonical %q: the raw path tenant reached the store",
			factory.opened[0], canonical)
	}
}

// ---- 7. the auth class each admin operation carries (cleat#4980) ----

// TestTheAdminOperationsCarryTheirAuthClass pins the inventory's `auth` for the
// admin operations whose class is a claim about a handler's gate. The served
// document cannot: securityFor renders authOperator and authTenantOrOperator as
// the SAME three alternatives, so relabelling an operation changes nothing a
// document test can see.
//
// The classes are read from the handlers:
//   - authOperator: the handler refuses a tenant key (requireWorkerOperator, or
//     provisionActor for tenant creation, the tenant tails and quota).
//   - authTenantOrOperator: a tenant key reaches it (health answers any key;
//     GET drain has no gate; the tenant-named instance actions let a tenant key
//     name itself), or, for the id-only instance actions, an operator credential
//     reaches it only under --tenant-resolver=header:<name>.
func TestTheAdminOperationsCarryTheirAuthClass(t *testing.T) {
	want := map[string]authKind{
		"GET /api/admin/health":                                                authTenantOrOperator,
		"GET /api/admin/drain":                                                 authTenantOrOperator,
		"GET /api/admin/capabilities":                                          authOperator,
		"POST /api/admin/drain":                                                authOperator,
		"POST /api/admin/retention/sweep":                                      authOperator,
		"POST /api/admin/tenants":                                              authOperator,
		"POST /api/admin/tenants/{tenant}/confirm":                             authOperator,
		"DELETE /api/admin/tenants/{tenant}":                                   authOperator,
		"GET /api/admin/tenants/{tenant}/quotas/{resource}":                    authOperator,
		"PUT /api/admin/tenants/{tenant}/quotas/{resource}":                    authOperator,
		"POST /api/admin/instances/{id}/force-complete":                        authTenantOrOperator,
		"POST /api/admin/instances/{id}/force-fail":                            authTenantOrOperator,
		"POST /api/admin/instances/{id}/re-replay":                             authTenantOrOperator,
		"POST /api/admin/instances/{id}/reset":                                 authTenantOrOperator,
		"POST /api/admin/instances/{id}/steps/{step}/resolve":                  authTenantOrOperator,
		"POST /api/admin/tenants/{tenant}/instances/{id}/force-complete":       authTenantOrOperator,
		"POST /api/admin/tenants/{tenant}/instances/{id}/force-fail":           authTenantOrOperator,
		"POST /api/admin/tenants/{tenant}/instances/{id}/re-replay":            authTenantOrOperator,
		"POST /api/admin/tenants/{tenant}/instances/{id}/reset":                authTenantOrOperator,
		"POST /api/admin/tenants/{tenant}/instances/{id}/steps/{step}/resolve": authTenantOrOperator,
	}
	got := map[string]authKind{}
	for _, rt := range apiRouteInventory {
		for _, op := range rt.ops {
			got[op.method+" "+op.template] = op.auth
		}
	}
	for key, kind := range want {
		have, ok := got[key]
		if !ok {
			t.Errorf("the inventory has no operation %q, so its auth class is unpinned (rename the row if the template moved)", key)
			continue
		}
		if have != kind {
			t.Errorf("%s carries auth %q, want %q", key, have, kind)
		}
	}
}

// TestOperatorCredentialedOperationsAreAdminOperations asserts the predicate the
// operatorBearer scheme's description relies on, which a comment used to state
// as a census: every operation that takes an operator credential (authOperator
// or authTenantOrOperator) is an admin operation under /api/admin/.
func TestOperatorCredentialedOperationsAreAdminOperations(t *testing.T) {
	seen := 0
	for _, rt := range apiRouteInventory {
		for _, op := range rt.ops {
			if op.auth != authOperator && op.auth != authTenantOrOperator {
				continue
			}
			seen++
			if !op.admin || !strings.HasPrefix(op.template, "/api/admin/") {
				t.Errorf("%s %s carries auth %q but is admin=%v under %q: an operator credential is only meaningful behind the admin gate",
					op.method, op.template, op.auth, op.admin, op.template)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no operation carries an operator credential, so this predicate checked nothing")
	}
}
