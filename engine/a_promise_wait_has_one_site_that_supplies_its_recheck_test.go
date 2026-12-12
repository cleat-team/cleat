package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// A held promise wait is woken only by the Recheck the call supplies (parkRequest.Recheck). A promise wait that bypassed the one step, by building its own park
// request, calling the park helper from a new place, or reaching the await spec some other way, would either never be held (no Recheck, refused) or be held with
// no read to wake it, and neither is visible to a test that drives the step: it would simply never happen. So the population of promise-wait sites is pinned by
// reading the source, as an AST and not as text (a comment about a call is not a call). This is the SWEEP the 2b-ii review asked for, made a test.
//
// THE SHAPE RULE, and why the counts are not enough on their own: three literals, two of them with a Recheck, is satisfied by a tree that wires the invented-deadline
// literal and unwires the replay-frontier one. The property that matters is positional — the literal CONSUMED BY suspendFor must carry NO Recheck, and every literal
// passed to awaitSuspendOrPark must carry one — so that is asserted directly, by resolving the identifier back to its literal. The counts below are the secondary,
// belt-and-braces assertion: they catch a site that disappears or a fourth one that appears, and they are not what pins the shape.
//
// wiring a Recheck onto the invented-deadline literal is a finding and not a fix (cleat-review3 #4249): suspendFor reads only Reason and Until, so the Recheck is
// inert today, but it removes the nil-Recheck admission gate as the structural backstop that keeps that request unholdable if it is ever routed to the hold.

// promiseParkRequestFiles are the files that may build a promise park request. They are a measurement of the tree, not a design: add a file only after reading
// the new site.
var promiseParkRequestFiles = map[string]bool{"promises.go": true}

// promiseParkLiterals returns, per literal found in src, whether it is a `parkRequest{Kind: wakePromise}` and whether it sets Recheck.
func promiseParkLiterals(t *testing.T, file, src string) []bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var out []bool
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok && isPromiseParkLiteral(lit) {
			out = append(out, literalHasRecheck(lit))
		}
		return true
	})
	return out
}

// promiseLiteralsSet says whether any promise park literal in src sets the named field.
//
// RecheckUpdate is the one that matters: it makes the hold also run the pending-UPDATE read, and residentStartUpSeries deliberately has no
// {promise, update} park series because a promise wait never sets it. A promise literal that started to would run the update read under
// kind="promise" and emit at go-live a park pair the set does not start at zero, and the start-up-zero test reads the CONSTANTS, so nothing
// would fail. This is where that future mistake is made to fail.
func promiseLiteralsSet(t *testing.T, file, src, field string) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.CompositeLit); ok && isPromiseParkLiteral(lit) && literalSets(lit, field) {
			found = true
		}
		return true
	})
	return found
}

// isParkRequestLiteral says whether lit is a `parkRequest{…}` of ANY kind. The shape rule needs this and not isPromiseParkLiteral:
// to tell "this argument is a signal request, so not my business" from "this argument is not a literal at all, so I cannot tell",
// it has to resolve the signal literals too.
func isParkRequestLiteral(lit *ast.CompositeLit) bool {
	id, ok := lit.Type.(*ast.Ident)
	return ok && id.Name == "parkRequest"
}

func isPromiseParkLiteral(lit *ast.CompositeLit) bool {
	if !isParkRequestLiteral(lit) {
		return false
	}
	for _, e := range lit.Elts {
		kv, ok := e.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := kv.Key.(*ast.Ident)
		if !ok || key.Name != "Kind" {
			continue
		}
		if v, ok := kv.Value.(*ast.Ident); ok && v.Name == "wakePromise" {
			return true
		}
	}
	return false
}

func literalHasRecheck(lit *ast.CompositeLit) bool { return literalSets(lit, "Recheck") }

// literalSets says whether lit sets the named field. It is keyed on the FIELD NAME, so `Recheck` does not match `RecheckUpdate`: a flag
// that matched by prefix would let a promise request carry the UPDATE read, which runs under kind="promise" and needs a park series
// residentStartUpSeries deliberately does not have (a promise wait never sets RecheckUpdate).
func literalSets(lit *ast.CompositeLit, field string) bool {
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if key, ok := kv.Key.(*ast.Ident); ok && key.Name == field {
				return true
			}
		}
	}
	return false
}

func callName(call *ast.CallExpr) string {
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fn.Sel.Name
	case *ast.Ident:
		return fn.Name
	}
	return ""
}

// promiseSiteShapeProblems walks each function body, maps every identifier assigned a promise park literal to that literal, and then reports the two positional
// mistakes: a literal passed to awaitSuspendOrPark with no Recheck, and a literal consumed by suspendFor WITH one.
func promiseSiteShapeProblems(t *testing.T, file, src string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}
	var problems []string
	// The park requests live in FUNCTION LITERALS inside awaitPromiseStep's composite literal (Replay, Fresh), not in a FuncDecl, so the scan has to enter
	// both kinds of function body. It is written this way because missing the literals made this guard pass on a tree with the invented-deadline request
	// wired — the exact failure it exists to catch.
	scanBody := func(body *ast.BlockStmt) {
		// Every identifier this body assigns a parkRequest literal to, of ANY kind, so an argument that is a signal request reads as
		// "not a promise wait" rather than as "unresolvable". A request held in a field, in a slice element or returned by a helper stays
		// unresolvable, and that is reported rather than skipped: `nil` used to mean both "no problem" and "could not tell", so a second
		// promise-wait site built that way would have passed the shape rule AND the counts.
		assigned := map[string]*ast.CompositeLit{}
		ast.Inspect(body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.AssignStmt:
				for i, rhs := range x.Rhs {
					lit, ok := rhs.(*ast.CompositeLit)
					if !ok || !isParkRequestLiteral(lit) || i >= len(x.Lhs) {
						continue
					}
					if id, ok := x.Lhs[i].(*ast.Ident); ok {
						assigned[id.Name] = lit
					}
				}
			case *ast.CallExpr:
				// resolve reports the literal an argument names, and whether it could be resolved at all. The two are different answers and
				// the callers below must not collapse them.
				resolve := func(arg ast.Expr) (*ast.CompositeLit, bool) {
					if id, ok := arg.(*ast.Ident); ok {
						lit, ok := assigned[id.Name]
						return lit, ok
					}
					if cl, ok := arg.(*ast.CompositeLit); ok && isParkRequestLiteral(cl) {
						return cl, true
					}
					return nil, false
				}
				switch name := callName(x); name {
				case "awaitSuspendOrPark":
					if len(x.Args) < 3 {
						break
					}
					l, ok := resolve(x.Args[2])
					if !ok {
						problems = append(problems, file+": the park request passed to awaitSuspendOrPark is not a literal this scan can resolve (a field, a slice element or a call result), so it cannot tell whether a promise wait carries its Recheck")
						break
					}
					if isPromiseParkLiteral(l) && !literalHasRecheck(l) {
						problems = append(problems, file+": the promise park request passed to awaitSuspendOrPark carries no Recheck: the wait would be refused at admission and never held, silently")
					}
				case "suspendFor":
					if len(x.Args) != 1 {
						break
					}
					if !promiseParkRequestFiles[file] {
						// park.go forwards its own parameter here, and that is the helper's body, not a wait. Only a file that may build a
						// promise request is asked to show what it suspends with.
						break
					}
					l, ok := resolve(x.Args[0])
					if !ok {
						problems = append(problems, file+": the park request consumed by suspendFor is not a literal this scan can resolve (a field, a slice element or a call result), so it cannot tell which wait suspends here")
						break
					}
					if isPromiseParkLiteral(l) && literalHasRecheck(l) {
						problems = append(problems, file+": the promise park request consumed by suspendFor carries a Recheck: the invented-deadline await must never hand a wake source a deadline of about now (cleat-review3 #4249)")
					}
				}
			}
			return true
		})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Body != nil {
				scanBody(x.Body)
				return false
			}
		case *ast.FuncLit:
			if x.Body != nil {
				scanBody(x.Body)
				return false
			}
		}
		return true
	})
	return problems
}

// promiseWaitSiteProblems reports every way the pinned population of promise-wait sites is no longer true of srcs (file name to source).
func promiseWaitSiteProblems(t *testing.T, srcs map[string]string) []string {
	t.Helper()
	var problems []string
	names := make([]string, 0, len(srcs))
	for n := range srcs {
		names = append(names, n)
	}
	sort.Strings(names)
	literals, entryCallers := 0, 0
	for _, file := range names {
		src := srcs[file]
		for _, hasRecheck := range promiseParkLiterals(t, file, src) {
			literals++
			switch {
			case !promiseParkRequestFiles[file]:
				problems = append(problems, file+": builds a promise park request, and only awaitPromiseStep (promises.go) may: a second promise-wait site has to be reviewed against the one that supplies the Recheck")
			case !hasRecheck:
				// A bare literal with no call site is still a site waiting to happen; one passed to suspendFor is legal and is checked by shape below, so this
				// message names the count of literals with no Recheck only when the shape rule did not already explain it.
				continue
			}
		}
		problems = append(problems, promiseSiteShapeProblems(t, file, src)...)
		if promiseLiteralsSet(t, file, src, "RecheckUpdate") {
			problems = append(problems, file+`: a promise park request sets RecheckUpdate: that runs the pending-update read under kind="promise", and residentStartUpSeries has no {promise, update} park series because a promise wait never sets it`)
		}
		if countCallsOf(t, file, src, "parkOrSuspend") > 0 && !parkHelperCallerFiles[file] {
			problems = append(problems, file+": calls the park helper, which only signaller.go and durablecalls.go do: a new wait has to say what wakes it")
		}
		if countCallsOf(t, file, src, "AwaitPromise") > 0 {
			entryCallers++
			if !promiseAwaitEntryFiles[file] {
				problems = append(problems, file+": calls the engine's guest-facing await, which is not one of its three known entry points: check it reaches awaitPromiseStep and nothing else")
			}
		}
		if file != "promises.go" && referencesIdent(t, file, src, "awaitPromiseStep") {
			problems = append(problems, file+": refers to awaitPromiseStep, which only promises.go may: the await spec is reached through AwaitPromise, and nothing may run it another way")
		}
	}
	if literals == 0 {
		problems = append(problems, "no promise park request was found anywhere: the scan is reading the wrong files, or the promise wait no longer parks")
	}
	if entryCallers == 0 {
		problems = append(problems, "no caller of the guest-facing await was found: the scan is reading the wrong files")
	}
	return problems
}

// promiseAwaitEntryFiles are the callers of execSession.AwaitPromise: the wazero core host function, the wasmtime core host function, and the component dispatch.
var promiseAwaitEntryFiles = map[string]bool{"imports.go": true, "wasmtime_hostfuncs_plugins.go": true, "component_callbacks.go": true}

func TestEveryPromiseWaitIsBuiltByTheOneStepThatSuppliesItsRecheck(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	srcs := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		srcs[f] = string(raw)
	}
	if len(srcs) < 20 {
		t.Fatalf("PRECONDITION FAILED: read only %d non-test files, so a clean result would measure nothing", len(srcs))
	}
	for _, p := range promiseWaitSiteProblems(t, srcs) {
		t.Error(p)
	}
	// The counts are the SECONDARY assertion: the three literals promises.go builds, the two the call parks, and the one the invented-deadline branch suspends
	// with. A drop means a path stopped waiting or the scan stopped seeing it, and the second is the failure this test exists to catch.
	if n := len(promiseParkLiterals(t, "promises.go", srcs["promises.go"])); n != 3 {
		t.Errorf("promises.go builds %d promise park request(s), the sweep found 3 (the replay frontier, the fresh wait, and the invented-deadline suspension): re-read awaitPromiseStep.Fresh", n)
	}
	if n := countCallsOf(t, "promises.go", srcs["promises.go"], "awaitSuspendOrPark"); n != 2 {
		t.Errorf("promises.go calls awaitSuspendOrPark %d time(s), want 2 (the replay frontier and the fresh wait)", n)
	}
	if n := countCallsOf(t, "promises.go", srcs["promises.go"], "suspendFor"); n != 1 {
		t.Errorf("promises.go calls suspendFor %d time(s), want 1 (the invented-deadline branch)", n)
	}
}

// KNOWN-POSITIVES: each way the pinned population can become false must be reported, and the good shape must not be. The fixtures carry the FULL three-literal
// shape of promises.go — two awaitSuspendOrPark-passed literals with a Recheck and one suspendFor-consumed literal without — because the count rules are the
// secondary assertion and a one-literal fixture would fail them for the wrong reason.
func TestThePromiseWaitSweepReportsEveryWayItCanBecomeFalse(t *testing.T) {
	const good = `package engine
func (s *S) f() {
	req := parkRequest{Kind: wakePromise, Key: "p", DeadlineMs: 1, Reason: "r"}
	s.suspendFor(req)
	awaitSuspendOrPark(c, d, parkRequest{Kind: wakePromise, Key: "p", DeadlineMs: 2, Recheck: rc}, t)
	awaitSuspendOrPark(c, d, parkRequest{Kind: wakePromise, Key: "p", DeadlineMs: 3, Recheck: rc}, t)
	// A SIGNAL request passed by name is not a promise wait, and must not be reported as one: this is the control for the unresolvable-argument
	// rule, which would otherwise turn every identifier argument into a finding.
	sig := parkRequest{Kind: wakeSignal, Key: "s", DeadlineMs: 4, Recheck: rc}
	s.suspendFor(sig)
	awaitSuspendOrPark(c, d, sig, t)
}
`
	const entry = "package engine\nfunc g() { h.AwaitPromise() }\n"
	with := func(extra map[string]string) map[string]string {
		m := map[string]string{"promises.go": good, "imports.go": entry}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	for _, tc := range []struct {
		name string
		srcs map[string]string
		want string // "" means no problem expected; otherwise a substring of a problem that must be reported
	}{
		{"the good shape", with(nil), ""},
		{"the invented-deadline literal wired with a Recheck", with(map[string]string{"promises.go": strings.Replace(good,
			`Key: "p", DeadlineMs: 1, Reason: "r"`, `Key: "p", DeadlineMs: 1, Reason: "r", Recheck: rc`, 1)}), "consumed by suspendFor carries a Recheck"},
		{"a held literal with no Recheck", with(map[string]string{"promises.go": strings.Replace(good,
			`DeadlineMs: 2, Recheck: rc`, `DeadlineMs: 2`, 1)}), "passed to awaitSuspendOrPark carries no Recheck"},
		// The shape the old rule could not see: an argument it cannot resolve used to return nil, and nil meant "no problem", so a second
		// promise-wait site that held its request in a field, a slice element or a helper's result passed the shape rule AND the counts.
		{"a held request the scan cannot resolve", with(map[string]string{"promises.go": strings.Replace(good,
			`awaitSuspendOrPark(c, d, parkRequest{Kind: wakePromise, Key: "p", DeadlineMs: 3, Recheck: rc}, t)`,
			`awaitSuspendOrPark(c, d, s.held, t)`, 1)}), "is not a literal this scan can resolve"},
		{"a suspended request the scan cannot resolve", with(map[string]string{"promises.go": strings.Replace(good,
			`s.suspendFor(req)`, `s.suspendFor(s.build())`, 1)}), "consumed by suspendFor is not a literal this scan can resolve"},
		{"a promise literal carrying the UPDATE read", with(map[string]string{"promises.go": strings.Replace(good,
			`DeadlineMs: 3, Recheck: rc`, `DeadlineMs: 3, Recheck: rc, RecheckUpdate: ur`, 1)}), "sets RecheckUpdate"},
		{"a promise park request in another file", with(map[string]string{"other.go": "package engine\nfunc f() { _ = parkRequest{Kind: wakePromise, Recheck: rc} }\n"}), "builds a promise park request"},
		{"a new caller of the park helper", with(map[string]string{"other.go": "package engine\nfunc f() { s.parkOrSuspend(nil, req) }\n"}), "calls the park helper"},
		{"a new entry to the await", with(map[string]string{"other.go": "package engine\nfunc f() { h.AwaitPromise() }\n"}), "not one of its three known entry points"},
		{"the await spec reached another way", with(map[string]string{"other.go": "package engine\nfunc f() { s.step(&awaitPromiseStep) }\n"}), "refers to awaitPromiseStep"},
		{"a comment about a call is not a call", with(map[string]string{"other.go": "package engine\n// calls s.parkOrSuspend( and AwaitPromise( and awaitPromiseStep\nfunc f() {}\n"}), ""},
		{"no promise park request anywhere", with(map[string]string{"promises.go": "package engine\nfunc f() {}\n"}), "no promise park request was found"},
		{"no entry caller anywhere: the scan reads the wrong files", map[string]string{"promises.go": good}, "no caller of the guest-facing await was found"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := promiseWaitSiteProblems(t, tc.srcs)
			if tc.want == "" {
				if len(got) != 0 {
					t.Fatalf("expected no problem, got %v", got)
				}
				return
			}
			for _, p := range got {
				if strings.Contains(p, tc.want) {
					return
				}
			}
			t.Fatalf("want a problem containing %q, got %v", tc.want, got)
		})
	}
}
