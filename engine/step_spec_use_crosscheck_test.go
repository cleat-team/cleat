package engine

// A use-side cross-check of the step-spec registry (cleat#4287).
//
// The existing checks read DECLARATIONS: the syntax-tree scan in step_dispatcher_test.go (specDeclarationsAndRegistrations) and the regexp
// specDecl (specDeclsIn) both assume the shape `var x = stepSpec{`. A spec declared as `var x = &stepSpec{`, built by a constructor, or
// zero-valued and filled in later is invisible to both, so it could be stepped and never registered, and every declaration scan would stay green.
//
// This file reads the USE: the `&X` handed to the dispatcher at every `s.step(ctx, m, &X, args)` call site, from the syntax tree, and compares
// that set with the registry in both directions, by name.
//
// Relationship to the other readings. None of them is replaced and none is changed:
//   - declarations (syntax tree and regexp) and registrations (init() calls to registerStepSpec(&x)) stay as they are. They catch one thing this
//     check cannot: a literal spec that is declared, never registered and never stepped.
//   - the use side is also read by stepCall / stepCallSpec in goesThroughStep, by regexp, to count stop and refusal sites; a call whose spec it
//     cannot name counts as a site anyway (an over-count, the safe direction for that guard). TestTheUseScanAndStepCallSpecReadTheSameSpecs and
//     the real-tree row compare it with this scan, so a call that guard cannot name now fails here, by name.
//   - parseSessionMethods (component_pack_extract_parity_test.go) also walks the syntax tree and records the `&Ident` arguments of execSession
//     methods' s.step calls, for the layout-parity check: narrower on one axis (execSession methods, receiver `s`), broader on another (any
//     `&Ident` argument, not only the third). And every_host_call_refuses_after_a_suspension_or_is_named_test.go reads `s.step(` by substring for
//     its delegation scan. Neither is changed.
//
// The rule this imposes on production code: a dispatcher call passes its spec as `&name` of a package-level variable, in a four-argument call.
// A helper that dispatches a spec held in a variable fails here, loudly and by position.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"sort"
	"strings"
	"testing"
)

// specUses reads engine sources (file name -> text) and returns:
//
//	stepped:    spec name -> positions, for every call `<recv>.step(a, b, &Name, d)` (exactly four arguments, the third `&` of an identifier);
//	unreadable: "<pos>: <reason>" for every OTHER call whose Fun is a selector named `step`, and for every selector `s.step` that is not a call's Fun.
//
// A comment or a string that quotes a call is not a call.
//
// The CALL pass matches the method name on any receiver, so a renamed receiver is still read. A non-dispatcher `x.step(ctx, m, &xStep, args)`
// would also be read as a dispatcher call, and a registered spec whose real dispatcher call was deleted would then still read as stepped; that
// direction is not caught (the "another receiver TYPE" row asserts the behaviour). The BARE-SELECTOR pass only looks at the receiver named `s`,
// the same assumption stepCall and stepCallSpec make: a type-free scan cannot tell a method value `s.step` from a struct-field read such as
// `e.step` in events.go, and the field reads in today's tree are why it is restricted. A method value taken through a receiver not named `s`
// is not seen. A field named `step` read through a variable named `s` would be reported unreadable: loud, and zero in today's tree.
func specUses(sources map[string]string) (stepped map[string][]string, unreadable []string, err error) {
	stepped = map[string][]string{}
	names := make([]string, 0, len(sources))
	for n := range sources {
		names = append(names, n)
	}
	sort.Strings(names)
	fset := token.NewFileSet()
	for _, name := range names {
		f, perr := parser.ParseFile(fset, name, sources[name], 0)
		if perr != nil {
			return nil, nil, perr
		}
		calledSel := map[*ast.SelectorExpr]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "step" {
					return true
				}
				calledSel[sel] = true
				pos := fset.Position(n.Pos()).String()
				if len(n.Args) != 4 {
					unreadable = append(unreadable, fmt.Sprintf("%s: %s.step call with %d arguments, want 4 (ctx, m, &spec, args)", pos, types.ExprString(sel.X), len(n.Args)))
					return true
				}
				if u, ok := n.Args[2].(*ast.UnaryExpr); ok && u.Op == token.AND {
					if id, ok := u.X.(*ast.Ident); ok {
						stepped[id.Name] = append(stepped[id.Name], pos)
						return true
					}
				}
				unreadable = append(unreadable, fmt.Sprintf("%s: the spec argument %s is not &Name", pos, types.ExprString(n.Args[2])))
			case *ast.SelectorExpr:
				if n.Sel.Name != "step" || calledSel[n] {
					return true
				}
				if id, ok := n.X.(*ast.Ident); ok && id.Name == "s" {
					unreadable = append(unreadable, fmt.Sprintf("%s: s.step is used as a value, not called; the spec it steps cannot be read", fset.Position(n.Pos()).String()))
				}
			}
			return true
		})
	}
	return stepped, unreadable, nil
}

// specUseProblems is the whole decision, on text: what is stepped and never registered, what is registered and stepped by no call site (both by
// name), and every site the scan could not read (by position, quoting what it found). The real tree and the rows below go through this code.
func specUseProblems(sources map[string]string) (problems []string, stepped map[string][]string, registered map[string]bool, unreadable []string, err error) {
	_, registered, err = specDeclarationsAndRegistrations(sources)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	stepped, unreadable, err = specUses(sources)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	steppedSet := map[string]bool{}
	for k := range stepped {
		steppedSet[k] = true
	}
	if unreg := specSetDiff(steppedSet, registered); len(unreg) > 0 {
		var withSite []string
		for _, n := range unreg {
			withSite = append(withSite, fmt.Sprintf("%s (at %s)", n, stepped[n][0]))
		}
		problems = append(problems, fmt.Sprintf("stepped at a .step call site but never registered by an init() calling registerStepSpec(&x): %s", strings.Join(withSite, ", ")))
	}
	if unstepped := specSetDiff(registered, steppedSet); len(unstepped) > 0 {
		problems = append(problems, fmt.Sprintf("registered but stepped by no .step(ctx, m, &x, args) call site: %v", unstepped))
	}
	for _, u := range unreadable {
		problems = append(problems, "a .step site the use scan cannot read: "+u)
	}
	return problems, stepped, registered, unreadable, nil
}

// stepCallSpecDisagreement compares the spec names the syntax-tree use scan read with the names stepCallSpec reads from the same sources
// (comments blanked by blankComments, as goesThroughStep reads them). It reads stepCallSpec; it does not change it.
func stepCallSpecDisagreement(sources map[string]string, stepped map[string][]string) (astOnly, regexpOnly []string) {
	viaRegexp := map[string]bool{}
	for _, src := range sources {
		for _, m := range stepCallSpec.FindAllStringSubmatch(blankComments(src), -1) {
			viaRegexp[m[1]] = true
		}
	}
	viaTree := map[string]bool{}
	for k := range stepped {
		viaTree[k] = true
	}
	return specSetDiff(viaTree, viaRegexp), specSetDiff(viaRegexp, viaTree)
}

func TestEveryRegisteredSpecIsSteppedAndEverySteppedSpecIsRegistered(t *testing.T) {
	src := engineSources(t)
	problems, stepped, registered, unreadable, err := specUseProblems(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(stepped) == 0 || len(registered) == 0 {
		t.Fatalf("PRECONDITION FAILED: the scan read %d stepped specs and %d registered specs; an empty set makes the comparison vacuous", len(stepped), len(registered))
	}
	for _, p := range problems {
		t.Error(p)
	}
	sites := 0
	for _, v := range stepped {
		sites += len(v)
	}
	astOnly, regexpOnly := stepCallSpecDisagreement(src, stepped)
	t.Logf("%d .step call sites stepping %d specs; %d registered; %d unreadable; stepCallSpec reads %d", sites, len(stepped), len(registered), len(unreadable), len(stepped)-len(astOnly)+len(regexpOnly))
	if len(astOnly) > 0 {
		t.Errorf("read at a .step call by the syntax tree but not by stepCallSpec (the stop-site guards count it as an unnamed site): %v", astOnly)
	}
	if len(regexpOnly) > 0 {
		t.Errorf("read by stepCallSpec but not by the syntax tree (a quoted call in a string, or a shape the tree scan refuses): %v", regexpOnly)
	}

	// REAL-TREE KNOWN-POSITIVE, both directions: rewrite one step site's `&name,` in a copy, and the scan must name both what is now stepped
	// without being registered and what is now registered without being stepped. (A spec is registered in the file it is stepped from, so
	// deleting nothing else can make the two sets differ on the real tree.)
	var name, file string
	for _, n := range specNames(registered) {
		if len(stepped[n]) != 1 {
			continue
		}
		f := stepped[n][0][:strings.Index(stepped[n][0], ":")]
		if strings.Count(src[f], "&"+n+",") == 1 {
			name, file = n, f
			break
		}
	}
	if name == "" {
		t.Fatal("PRECONDITION FAILED: no spec is stepped exactly once with exactly one `&name,` in its file; the real-tree known-positive cannot be built")
	}
	const fake = "renamedAwayForTheUseCrossCheck"
	mut := map[string]string{}
	for k, v := range src {
		mut[k] = v
	}
	mut[file] = strings.Replace(mut[file], "&"+name+",", "&"+fake+",", 1)
	mproblems, mstepped, mregistered, _, err := specUseProblems(mut)
	if err != nil {
		t.Fatal(err)
	}
	msteppedSet := map[string]bool{}
	for k := range mstepped {
		msteppedSet[k] = true
	}
	unreg, unstepped := specSetDiff(msteppedSet, mregistered), specSetDiff(mregistered, msteppedSet)
	if strings.Join(unreg, ",") != fake || strings.Join(unstepped, ",") != name {
		t.Errorf("rewriting the step of %s: unregistered %v unstepped %v, want [%s] and [%s]", name, unreg, unstepped, fake, name)
	}
	for _, c := range []struct{ prefix, want string }{{"stepped at", fake}, {"registered but stepped by no", name}} {
		found := false
		for _, p := range mproblems {
			if strings.HasPrefix(p, c.prefix) && strings.Contains(p, c.want) {
				found = true
			}
		}
		if !found {
			t.Errorf("no problem line beginning %q names %s in %v", c.prefix, c.want, mproblems)
		}
	}
	// Not compared: len(stepped) with len(stepSpecs). A runtime spec carries .Name (an event name), not its variable name, so no by-variable
	// comparison with stepSpecs is possible without reflection; the registry's own count is checked in TestEverySpecIsRegisteredAndNoPureSpecRecords.
}

// useScanStub is what a fixture is type-checked against, so "this fixture compiles" is measured, not assumed. The third parameter of step is
// *stepSpec, as in step_dispatcher.go, which is the property the pointer-spec rows depend on.
const useScanStub = `package p

type stepSpec struct{}
type stepArgs struct{}
type execSession struct{}

var ctx, m any

func (s *execSession) step(ctx, m any, sp *stepSpec, a stepArgs) int64 { return 0 }
func registerStepSpec(*stepSpec)                                      {}
`

func useScanSources(body string) map[string]string {
	return map[string]string{"p.go": "package p\n\n" + body}
}

func useScanTypeChecks(t *testing.T, name, body string) {
	t.Helper()
	fset := token.NewFileSet()
	var files []*ast.File
	for fn, src := range map[string]string{"stub.go": useScanStub, "p.go": "package p\n\n" + body} {
		f, err := parser.ParseFile(fset, fn, src, 0)
		if err != nil {
			t.Errorf("%s: fixture does not parse: %v", name, err)
			return
		}
		files = append(files, f)
	}
	if _, err := (&types.Config{}).Check("p", fset, files, nil); err != nil {
		t.Errorf("%s: fixture does not type-check against the stub: %v", name, err)
	}
}

func TestTheUseScanSeesASpecTheDeclarationScansCannot(t *testing.T) {
	n := 0
	stepOf := func(arg string) string {
		n++
		return fmt.Sprintf("func (s *execSession) f_%d() int64 { return s.step(ctx, m, %s, stepArgs{}) }\n", n, arg)
	}
	reg := func(name string) string { return "func init() { registerStepSpec(&" + name + ") }\n" }
	const newSpec = "func newSpec() stepSpec { return stepSpec{} }\n"
	const q3 = "type q struct{}\nfunc (q) step(a, b any, c *stepSpec) {}\n"

	type row struct {
		name             string
		body             string
		wantUnregistered []string
		wantUnstepped    []string
		wantUnreadable   int
		wantText         []string
		wantNotStepped   []string
		// declScansGreen: the declaration scan, the registration scan and the regexp scan all report nothing for this body (they cannot see it).
		declScansGreen bool
	}
	rows := []row{
		{name: "clean", body: "var xStep = stepSpec{}\n" + stepOf("&xStep") + reg("xStep")},
		{name: "KNOWN-POSITIVE: value constructor", body: newSpec + "var yStep = newSpec()\n" + stepOf("&yStep"),
			wantUnregistered: []string{"yStep"}, wantText: []string{"yStep"}, declScansGreen: true},
		{name: "KNOWN-POSITIVE: zero value, filled in later", body: "var wStep stepSpec\n" + stepOf("&wStep"),
			wantUnregistered: []string{"wStep"}, wantText: []string{"wStep"}, declScansGreen: true},
		{name: "KNOWN-POSITIVE: var block, constructor", body: newSpec + "var (\n\tvStep = newSpec()\n)\n" + stepOf("&vStep"),
			wantUnregistered: []string{"vStep"}, wantText: []string{"vStep"}, declScansGreen: true},
		{name: "KNOWN-POSITIVE: pointer literal, stepped as real code would", body: "var xStep = &stepSpec{}\n" + stepOf("xStep") + "func init() { registerStepSpec(xStep) }\n",
			wantUnreadable: 1, wantText: []string{"xStep", "p.go:"}, wantNotStepped: []string{"xStep"}, declScansGreen: true},
		{name: "CONTROL: the declaration scans do see a literal spec", body: "var xStep = stepSpec{\n}\n" + stepOf("&xStep"),
			wantUnregistered: []string{"xStep"}, wantText: []string{"xStep"}},
		{name: "registered, never stepped", body: "var xStep = stepSpec{}\n" + reg("xStep"),
			wantUnstepped: []string{"xStep"}, wantText: []string{"xStep"}},
		{name: "NET ZERO: one of each, counts equal", body: "var aStep, bStep = stepSpec{}, stepSpec{}\n" + stepOf("&aStep") + reg("bStep"),
			wantUnregistered: []string{"aStep"}, wantUnstepped: []string{"bStep"}, wantText: []string{"aStep", "bStep"}},
		{name: "a step quoted in a comment is not a site", body: "var xStep = stepSpec{}\n// s.step(ctx, m, &xStep, stepArgs{})\n" + reg("xStep"),
			wantUnstepped: []string{"xStep"}, wantText: []string{"xStep"}},
		{name: "a step quoted in a string is not a site", body: "var doc = `s.step(ctx, m, &xStep, stepArgs{})`\nvar xStep = stepSpec{}\n" + reg("xStep"),
			wantUnstepped: []string{"xStep"}, wantText: []string{"xStep"}},
		{name: "a local spec variable is unreadable, and named", body: "func (s *execSession) g(sp *stepSpec) int64 { return s.step(ctx, m, sp, stepArgs{}) }\n",
			wantUnreadable: 1, wantText: []string{"sp", "p.go:"}},
		{name: "a method value hides its spec, and is reported", body: "var zStep = stepSpec{}\n" + reg("zStep") +
			"func (s *execSession) g() int64 { f := s.step; return f(ctx, m, &zStep, stepArgs{}) }\n",
			wantUnstepped: []string{"zStep"}, wantUnreadable: 1, wantText: []string{"used as a value"}, wantNotStepped: []string{"zStep"}},
		{name: "a field named step is not a method value", body: "type ev struct{ step int }\nfunc (e ev) Step() int { return e.step }\nfunc g(d ev, o ev) bool { return d.step == o.step }\n"},
		{name: "arity: 3 arguments, on another type's step", body: "var xStep = stepSpec{}\n" + reg("xStep") + q3 + "func g() { q{}.step(ctx, m, &xStep) }\n",
			wantUnreadable: 1, wantUnstepped: []string{"xStep"}, wantText: []string{"3 arguments", "p.go:"}, wantNotStepped: []string{"xStep"}},
		{name: "arity: 5 arguments", body: "var xStep = stepSpec{}\n" + reg("xStep") +
			"type q struct{}\nfunc (q) step(a, b any, c *stepSpec, d stepArgs, e int) {}\nfunc g() { q{}.step(ctx, m, &xStep, stepArgs{}, 1) }\n",
			wantUnreadable: 1, wantUnstepped: []string{"xStep"}, wantText: []string{"5 arguments"}, wantNotStepped: []string{"xStep"}},
		{name: "a renamed receiver is still read", body: "var xStep = stepSpec{}\n" + reg("xStep") +
			"func (e *execSession) g() int64 { return e.step(ctx, m, &xStep, stepArgs{}) }\n"},
		{name: "another receiver TYPE with a 4-arg step is read too (method name only)", body: "var xStep = stepSpec{}\n" + reg("xStep") +
			"type other struct{}\nfunc (*other) step(a, b any, c *stepSpec, d int) int64 { return 0 }\nfunc g() int64 { var x other; return x.step(1, 2, &xStep, 4) }\n"},
	}
	for _, c := range rows {
		useScanTypeChecks(t, c.name, c.body)
		src := useScanSources(c.body)
		problems, stepped, registered, unreadable, err := specUseProblems(src)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		steppedSet := map[string]bool{}
		for k := range stepped {
			steppedSet[k] = true
		}
		unreg, unstepped := specSetDiff(steppedSet, registered), specSetDiff(registered, steppedSet)
		if strings.Join(unreg, ",") != strings.Join(c.wantUnregistered, ",") || strings.Join(unstepped, ",") != strings.Join(c.wantUnstepped, ",") {
			t.Errorf("%s: unregistered %v unstepped %v, want %v and %v", c.name, unreg, unstepped, c.wantUnregistered, c.wantUnstepped)
		}
		if len(unreadable) != c.wantUnreadable {
			t.Errorf("%s: %d unreadable %v, want %d", c.name, len(unreadable), unreadable, c.wantUnreadable)
		}
		joined := strings.Join(problems, "\n")
		for _, w := range c.wantText {
			if !strings.Contains(joined, w) {
				t.Errorf("%s: %q is not in the report %q", c.name, w, joined)
			}
		}
		for _, w := range c.wantNotStepped {
			if steppedSet[w] {
				t.Errorf("%s: %s was recorded as stepped", c.name, w)
			}
		}
		if c.declScansGreen {
			regProblems, declared, reged, err := specRegistrationProblems(src)
			if err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if len(regProblems) != 0 || len(declared) != 0 || len(reged) != 0 {
				t.Errorf("%s: the existing declaration/registration scan was meant to be green and empty: %v declared %v registered %v", c.name, regProblems, declared, reged)
			}
			if viaRegexp := specDeclsIn(src); len(viaRegexp) != 0 {
				t.Errorf("%s: the regexp declaration scan was meant to be empty: %v", c.name, specNames(specSetOf(viaRegexp)))
			}
			if len(problems) == 0 {
				t.Errorf("%s: the use scan was green too: it must be red here", c.name)
			}
		}
		if strings.HasPrefix(c.name, "CONTROL") {
			if _, ok := specDeclsIn(src)["xStep"]; !ok {
				t.Errorf("%s: the regexp scan does not see the literal spec, so its silence on the other rows proves nothing", c.name)
			}
			regProblems, _, _, _ := specRegistrationProblems(src)
			if !strings.Contains(strings.Join(regProblems, "\n"), "declared but never registered") {
				t.Errorf("%s: the registration scan did not report the unregistered literal spec: %v", c.name, regProblems)
			}
		}
	}
}

func TestTheUseScanAndStepCallSpecReadTheSameSpecs(t *testing.T) {
	for _, c := range []struct {
		name                string
		body                string
		wantAST, wantRegexp []string
	}{
		{"agree", "func (s *execSession) g() int64 { return s.step(ctx, m, &xStep, stepArgs{}) }\n", nil, nil},
		{"a parenthesised argument: the regexp cannot read it", "func (s *execSession) g() int64 { return s.step(ctx, (m), &xStep, stepArgs{}) }\n", []string{"xStep"}, nil},
		{"a renamed receiver: the regexp is anchored on s.", "func (e *execSession) g() int64 { return e.step(ctx, m, &xStep, stepArgs{}) }\n", []string{"xStep"}, nil},
		{"a call quoted in a string: the regexp reads strings", "var doc = `s.step(ctx, m, &yStep, stepArgs{})`\n", nil, []string{"yStep"}},
	} {
		src := useScanSources(c.body)
		stepped, _, err := specUses(src)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		a, r := stepCallSpecDisagreement(src, stepped)
		if strings.Join(a, ",") != strings.Join(c.wantAST, ",") || strings.Join(r, ",") != strings.Join(c.wantRegexp, ",") {
			t.Errorf("%s: astOnly %v regexpOnly %v, want %v and %v", c.name, a, r, c.wantAST, c.wantRegexp)
		}
	}
}
