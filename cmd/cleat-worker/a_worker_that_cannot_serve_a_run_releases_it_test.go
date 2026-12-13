package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// cleat#1710: a worker that cannot serve a run used to CLAIM it and then
// destroy it.
//
// Both pre-flight checks failed on facts local to the worker -- its loaded
// plugins, and the WASM binary it had loaded -- and both answered
// recordTerminalFailure with engine.ErrPermanent. So a pool whose workers did
// not all satisfy the same plugin versions did not route work, it killed a
// claim-race-determined fraction of it, and a rolling plugin deploy was
// precisely the heterogeneous state that triggered it.
//
// The predicate these tests pin: A PRE-FLIGHT CHECK THAT FAILS ON A
// WORKER-LOCAL FACT MUST RELEASE, NOT TERMINATE. The boundary matters as much
// as the rule -- a run-intrinsic failure is wrong on every worker, and
// releasing it would circulate a run that can never run.

// releaseRecord is one observed ReleaseWorkflow call.
type releaseRecord struct {
	workflowID string
	workerID   string
	generation int64
	nextWakeAt time.Time
}

// unservableFixture is a worker whose store records releases and FAILS LOUDLY
// on any terminal write, so "it did not terminate" is asserted rather than
// inferred from the absence of a record.
func unservableFixture(t *testing.T, releaseErr error) (*Worker, *[]releaseRecord) {
	t.Helper()
	var mu sync.Mutex
	var releases []releaseRecord

	ms := &mockStore{
		releaseWorkflowFn: func(_ context.Context, id, workerID string, gen int64, next time.Time) error {
			mu.Lock()
			releases = append(releases, releaseRecord{id, workerID, gen, next})
			mu.Unlock()
			return releaseErr
		},
		failWorkflowFn: func(_ context.Context, id, _ string, _ int64, errMsg, errorCode, errorOp string, _ map[string]string) error {
			t.Errorf("FailWorkflow was called for %s (code=%q op=%q msg=%q).\n\n"+
				"This is cleat#1710: a pre-flight check that fails on a worker-local "+
				"fact must return the run to the queue for a worker that can serve it, "+
				"not destroy work a sibling could have done.", id, errorCode, errorOp, errMsg)
			return nil
		},
		moveToDeadLetterQueueFn: func(_ context.Context, id, _ string, _ int64, _, _, _ string, _ map[string]string) error {
			t.Errorf("MoveToDeadLetterQueue was called for %s -- see cleat#1710", id)
			return nil
		},
	}
	w := newTestWorker(ms)
	w.unservableBackoff = 30 * time.Second
	return w, &releases
}

func unservableRun() *engine.WorkflowInstance {
	return &engine.WorkflowInstance{
		ID: "wf-1710", DefName: "billing", DefVersion: 7, Generation: 3,
		Status: "running", AssignedTo: "test-worker",
	}
}

// THE HEADLINE. The run goes back to the queue rather than being failed.
func TestAWorkerThatCannotServeARunReleasesItInsteadOfDestroyingIt(t *testing.T) {
	w, releases := unservableFixture(t, nil)
	wf := unservableRun()

	before := time.Now()
	w.releaseForAnotherWorker(wf, `plugin "llm" version 1.0.0 does not satisfy ">=2.0.0"`, "plugin_check")

	if len(*releases) != 1 {
		t.Fatalf("ReleaseWorkflow was called %d times, want 1.\n\n"+
			"Before cleat#1710 this path called recordTerminalFailure with "+
			"engine.ErrPermanent, so a worker that could not serve a run claimed it "+
			"and killed it.", len(*releases))
	}
	got := (*releases)[0]
	if got.workflowID != wf.ID || got.workerID != w.id || got.generation != wf.Generation {
		t.Errorf("released (%s, %s, gen %d), want (%s, %s, gen %d) -- the release must "+
			"be fenced on the same claim it is giving up",
			got.workflowID, got.workerID, got.generation, wf.ID, w.id, wf.Generation)
	}
	if !got.nextWakeAt.After(before) {
		t.Errorf("next_wake_at is %v, which is not in the future.\n\n"+
			"A release with no backoff lets the releasing worker win the same run "+
			"straight back and spin on it.", got.nextWakeAt)
	}
}

// The backoff is the pool-wide bound on a run nothing can serve, so it has to
// be the CONFIGURED one rather than an arbitrary future instant.
func TestTheReleaseBackoffIsTheConfiguredOne(t *testing.T) {
	w, releases := unservableFixture(t, nil)
	w.unservableBackoff = 90 * time.Second

	before := time.Now()
	w.releaseForAnotherWorker(unservableRun(), "mismatch", "version_check")
	after := time.Now()

	if len(*releases) != 1 {
		t.Fatalf("want exactly one release, got %d", len(*releases))
	}
	wake := (*releases)[0].nextWakeAt
	if wake.Before(before.Add(90*time.Second)) || wake.After(after.Add(90*time.Second)) {
		t.Errorf("next_wake_at is %v, want ~%v (now + the configured 90s).\n\n"+
			"ReleaseWorkflow writes next_wake_at on the ROW, so this value is what "+
			"throttles the WHOLE POOL on a run nobody can serve. If it is ignored, "+
			"that run is claimed and released as fast as the dispatch loop turns.",
			wake, before.Add(90*time.Second))
	}
}

// A zero backoff must not mean "no backoff".
func TestAZeroBackoffFallsBackToTheDefaultRatherThanSpinning(t *testing.T) {
	w, releases := unservableFixture(t, nil)
	w.unservableBackoff = 0

	before := time.Now()
	w.releaseForAnotherWorker(unservableRun(), "mismatch", "plugin_check")

	if len(*releases) != 1 {
		t.Fatalf("want exactly one release, got %d", len(*releases))
	}
	if wake := (*releases)[0].nextWakeAt; !wake.After(before.Add(defaultUnservableBackoff / 2)) {
		t.Errorf("a zero backoff produced next_wake_at %v, which is ~now.\n\n"+
			"Zero must mean defaultUnservableBackoff (%v), not 'claimable "+
			"immediately' -- a worker would win the same run back and spin.",
			wake, defaultUnservableBackoff)
	}
}

// A lost fence is the outcome this function wants, not an error -- and it still
// must not terminate.
func TestALostFenceOnReleaseIsNotATerminalFailure(t *testing.T) {
	w, releases := unservableFixture(t, engine.ErrFenceLost)
	w.releaseForAnotherWorker(unservableRun(), "mismatch", "plugin_check")
	if len(*releases) != 1 {
		t.Fatalf("want the release to have been attempted once, got %d", len(*releases))
	}
	// The fixture fails the test if any terminal write happened.
}

// A release that genuinely fails must leave the run claimed until its lease
// expires -- the reaper then returns it. It must NOT fall back to terminating.
func TestAFailedReleaseDoesNotFallBackToDestroyingTheRun(t *testing.T) {
	w, releases := unservableFixture(t, errors.New("connection refused"))
	w.releaseForAnotherWorker(unservableRun(), "mismatch", "version_check")
	if len(*releases) != 1 {
		t.Fatalf("want the release to have been attempted once, got %d", len(*releases))
	}
	// The fixture fails the test if any terminal write happened. Slower than a
	// release -- the lease has to expire -- but the same destination, and the
	// run survives.
}

// The two pre-flight checks stay on the releasing path, with ONE bounded exception (cleat#4857).
//
// A UNIT TEST OF THE HELPER CANNOT SEE THIS. executeWorkflow needs a real WASM
// binary to reach either check, so the thing a regression would actually do --
// point one of them back at recordTerminalFailure -- is invisible to every test
// above. This reads the source instead and keys on the op strings, which is
// precisely what such a regression has to carry.
//
// The test's name is kept although the premise it was named for is now true of
// version_check always and of plugin_check only until the bound: the name is
// cited by IMPROVEMENT-PLAN.md (the cleat#1710 sections), which this change
// does not edit, so a reader who greps it still lands here and finds this.
//
// What it asserts, over EVERY non-test file in the package (the terminal path
// lives in plugin_check_bound.go, so a setup.go-only scan cannot see it):
//
//   - version_check is passed only to releaseForAnotherWorker;
//   - plugin_check is passed to releaseForAnotherWorker at least once in
//     setup.go, and its ONLY other use as a call argument is
//     failRunForPluginCheckExhausted's writeTerminalFailure;
//   - that function has exactly one caller, and the call sits in the body of an
//     if whose condition calls pluginCheckExhausted (what that returns is
//     pinned by TestOnlyAStoredCountAtTheLimitEndsARun).
//   - capability_check is the same shape (cleat#4946 slice 3c): released in
//     setup.go's pre-flight, terminal only through
//     failRunForCapabilityCheckExhausted, which has exactly one caller inside an
//     if whose condition calls capabilityCheckExhausted. Without this the new
//     release-and-fail path would sit outside the only guard that asserts a
//     pre-flight release does not terminate a run -- the "condition that never
//     decides anything" shape.
//
// An op passed as a CONSTANT, at package or function scope, counts the same as
// the literal: the guard keys on meaning, not spelling. It does NOT see the
// routing comparison `op == opPluginCheck` inside releaseForAnotherWorker, which
// is a BinaryExpr and not a call argument; that routing is pinned by
// TestARunNoWorkerCanServeFailsNamingItsMissingPlugins (other_reasons and
// bounded), not by this test.
func TestNeitherPreflightCheckTerminatesTheRun(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Go files found in the package directory (err=%v)", err)
	}
	fset := token.NewFileSet()
	var parsed []*ast.File
	var names []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		parsed = append(parsed, f)
		names = append(names, name)
	}

	// String consts, resolved by SCOPE: package-level ones, and the ones declared inside the enclosing function. A function-local
	// `const op = "plugin_check"` is an idiom this package already uses (releaseForLimitsUnavailable), so a package-level table alone
	// would let one pass unseen -- and a table keyed on the bare name across the package would make an unrelated `op` elsewhere resolve
	// to it.
	stringConsts := func(root ast.Node) map[string][]string {
		out := map[string][]string{}
		ast.Inspect(root, func(n ast.Node) bool {
			vs, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, id := range vs.Names {
				if i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if s, err := strconv.Unquote(lit.Value); err == nil {
						out[id.Name] = append(out[id.Name], s)
					}
				}
			}
			return true
		})
		return out
	}
	pkgConsts := map[string][]string{}
	for _, f := range parsed {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok {
				for k, v := range stringConsts(gd) {
					pkgConsts[k] = append(pkgConsts[k], v...)
				}
			}
		}
	}
	opOf := func(arg ast.Expr, enclosing *ast.FuncDecl) string {
		switch a := arg.(type) {
		case *ast.BasicLit:
			if a.Kind == token.STRING {
				s, _ := strconv.Unquote(a.Value)
				return s
			}
		case *ast.Ident:
			candidates := pkgConsts[a.Name]
			if enclosing != nil {
				candidates = append(append([]string{}, candidates...), stringConsts(enclosing)[a.Name]...)
			}
			for _, s := range candidates {
				if s == "version_check" || s == "plugin_check" || s == "capability_check" {
					return s
				}
			}
		}
		return ""
	}

	type use struct{ file, enclosing, callee string }
	usedBy := map[string][]use{}
	// Terminal-write calls per bounded check, and how many of them are gated by that check's own exhausted predicate.
	terminalCalls := map[string][]string{} // predicate name -> file:line of each call
	gatedBy := map[string]int{}            // predicate name -> calls in the body of an if whose condition calls it

	for i, f := range parsed {
		var stack []ast.Node
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, n)
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			var fd *ast.FuncDecl
			enclosing := ""
			for j := len(stack) - 1; j >= 0; j-- {
				if d, ok := stack[j].(*ast.FuncDecl); ok {
					fd, enclosing = d, d.Name.Name
					break
				}
			}
			for _, arg := range call.Args {
				if op := opOf(arg, fd); op != "" {
					usedBy[op] = append(usedBy[op], use{names[i], enclosing, sel.Sel.Name})
				}
			}
			// Each bounded check's terminal write must be gated by its OWN exhausted predicate. The predicate names differ per check
			// (pluginCheckExhausted, capabilityCheckExhausted), so a single fixed name here would let a second bounded check reuse the
			// first's gate silently.
			if predicate, ok := map[string]string{
				"failRunForPluginCheckExhausted":     "pluginCheckExhausted",
				"failRunForCapabilityCheckExhausted": "capabilityCheckExhausted",
			}[sel.Sel.Name]; ok {
				terminalCalls[predicate] = append(terminalCalls[predicate], fset.Position(call.Pos()).String())
				// The nearest enclosing IfStmt must call the predicate in its Cond, with this call in its Body (not its Else).
				for j := len(stack) - 2; j >= 0; j-- {
					ifs, ok := stack[j].(*ast.IfStmt)
					if !ok {
						continue
					}
					inBody := j+1 < len(stack) && stack[j+1] == ast.Node(ifs.Body)
					calls := false
					ast.Inspect(ifs.Cond, func(c ast.Node) bool {
						if ce, ok := c.(*ast.CallExpr); ok {
							if id, ok := ce.Fun.(*ast.Ident); ok && id.Name == predicate {
								calls = true
							}
						}
						return true
					})
					if inBody && calls {
						gatedBy[predicate]++
					}
					break
				}
			}
			return true
		})
	}

	// version_check: unchanged from cleat#1710.
	if len(usedBy["version_check"]) == 0 {
		t.Errorf("no call passes %q.\n\nThis guard keys on that string. If the check was renamed, rename it here too -- do not delete the case, or cleat#1710 becomes unguarded silently.", "version_check")
	}
	for _, u := range usedBy["version_check"] {
		if u.callee != "releaseForAnotherWorker" {
			t.Errorf("%q is passed to %s in %s (%s), want releaseForAnotherWorker.\n\n"+
				"cleat#1710: both pre-flight checks fail on WORKER-LOCAL facts -- this worker's loaded plugins, this worker's WASM binary. "+
				"Another worker may serve the run, so terminating it destroys work a sibling could have done, non-deterministically, and a "+
				"rolling deploy is exactly the state that triggers it.", "version_check", u.callee, u.enclosing, u.file)
		}
	}

	// plugin_check: the release stays in setup.go, and the one bounded terminal write is the only other use.
	released := 0
	for _, u := range usedBy["plugin_check"] {
		switch {
		case u.callee == "releaseForAnotherWorker":
			if u.file == "setup.go" {
				released++
			}
		case u.callee == "writeTerminalFailure" && u.enclosing == "failRunForPluginCheckExhausted":
			// the bounded exception (cleat#4857)
		default:
			t.Errorf("%q is passed to %s in %s (%s); the only terminal write allowed to carry it is failRunForPluginCheckExhausted's, reached at the bound (cleat#4857).\n\n"+
				"cleat#1710: the plugin check fails on a WORKER-LOCAL fact, so until the stored count reaches the bound the run is released for a worker that can serve it.",
				"plugin_check", u.callee, u.enclosing, u.file)
		}
	}
	if released == 0 {
		t.Errorf("no call in setup.go passes %q to releaseForAnotherWorker.\n\n"+
			"This guard keys on that string. If the check was renamed, rename it here too -- do not delete the case, or cleat#1710 becomes unguarded silently.", "plugin_check")
	}

	// capability_check: the release stays in setup.go, and the one bounded terminal write is the only other use.
	releasedCap, terminalUses := 0, 0
	for _, u := range usedBy["capability_check"] {
		switch {
		case u.callee == "releaseForAnotherWorker":
			if u.file == "setup.go" {
				releasedCap++
			}
		case u.callee == "writeTerminalFailure" && u.enclosing == "failRunForCapabilityCheckExhausted":
			// the bounded exception (cleat#4946)
			terminalUses++
		default:
			t.Errorf("%q is passed to %s in %s (%s); the only terminal write allowed to carry it is failRunForCapabilityCheckExhausted's, reached at the bound (cleat#4946).\n\n"+
				"cleat#1710: the capability check fails on a WORKER-LOCAL fact, so until the stored count reaches the bound the run is released for a worker that serves it.",
				"capability_check", u.callee, u.enclosing, u.file)
		}
	}
	if releasedCap == 0 {
		t.Errorf("no call in setup.go passes %q to releaseForAnotherWorker.\n\n"+
			"This guard keys on that string. If the check was renamed, rename it here too -- do not delete the case, or cleat#1710 becomes unguarded silently.", "capability_check")
	}
	// The terminal write passes the op as a CONSTANT (opCapabilityCheck), so it is recognised only if opOf's vocabulary includes it. Zero
	// here means the vocabulary gate no longer resolves it and this guard cannot see that use at all -- exactly the "condition that never
	// decides anything" shape the gate exists to prevent. The release literal above is a BasicLit and is always recognised, so it cannot
	// stand in for this check.
	if terminalUses != 1 {
		t.Errorf("failRunForCapabilityCheckExhausted's writeTerminalFailure call carries %q %d time(s), want 1; opOf's op vocabulary must resolve opCapabilityCheck, or the terminal write is outside this guard", "capability_check", terminalUses)
	}

	// Each bound gates its own terminal write.
	for _, c := range []struct{ write, predicate, why string }{
		{"failRunForPluginCheckExhausted", "pluginCheckExhausted",
			"a plugin_check failure that is not under the bound destroys work a sibling could have done (cleat#4857)"},
		{"failRunForCapabilityCheckExhausted", "capabilityCheckExhausted",
			"a capability_check failure that is not under the bound destroys work a sibling could have done (cleat#4946)"},
	} {
		calls := terminalCalls[c.predicate]
		if len(calls) != 1 {
			t.Errorf("%s is called %d times (%v), want exactly 1: the bounded exception to cleat#1710 has ONE entrance", c.write, len(calls), calls)
		} else if gatedBy[c.predicate] != 1 {
			t.Errorf("the call to %s at %s is not in the body of an if whose condition calls %s; %s", c.write, calls[0], c.predicate, c.why)
		}
	}
}
