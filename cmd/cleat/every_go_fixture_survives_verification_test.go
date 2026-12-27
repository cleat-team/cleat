package main

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/cleat-team/cleat/internal/closure"
)

// goFixtureExpectations is every directory under testdata/ holding top-level Go
// files, with what analysis must say about it.
//
// A TABLE WITH PER-FIXTURE OUTCOMES, not "they must all build". testdata/errors
// exists to be REJECTED -- its package comment says it "contains deliberately
// invalid workflow code to test the transformer's validation rules" -- so a
// blanket must-build rule could only accommodate it by skipping it, which is
// how a fixture stops being checked.
//
// Kept as an exception it becomes the guard's known-positive instead: the one
// entry that proves this test can report a failure at all. A version of this
// that only ever asserts success passes equally against a checker that has
// stopped checking, which is precisely the defect cleat#1313 is about.
var goFixtureExpectations = map[string]string{
	// "" means analysis must report no threading errors.
	"allhostcalls": "",
	// cleat#4426: the held-core-module residency fixture. Must verify cleanly.
	"residentheld": "",
	"autothread":   "",
	// cleat#3383: CreatePromise -> AwaitPromise -> DurableCall on timeout, one
	// entry point taking one struct. Must verify cleanly.
	"awaitpromisebranch": "",
	// cleat#4169: the fault-injection harness's script guest -- one entry point that interprets a list of operations. Must verify cleanly.
	"chaosscript": "",
	// cleat#3378: AwaitSignals -> PluginCall on timeout -> AwaitSignals, one
	// entry point taking one struct. Must verify cleanly.
	"awaittimeoutbranch": "",
	"basic":              "",
	// cleat#1065: the Go reader for tests/conformance/entry_point_binding_cases.json.
	"bindingconformance": "",
	"cancelpoll":         "",
	// cleat#3500: starts children by literal, const, constant expression, raw
	// string, variable and call. Must verify cleanly -- the unresolvable names are
	// reported by the usage scan, not refused by analysis.
	"childnames":     "",
	"clew-lifecycle": "",
	// cleat#4544: the guest of the Python client's real-worker test -- update handlers, query state, a signal wait and a promise wait. Must verify cleanly.
	"clientroundtrip": "",
	"crashcall":       "",
	"crosslang":       "",
	// cleat#3408: one entry point, one string input, one DurableFetch. Must verify cleanly.
	"fetchprobe": "",
	// cleat#4167: the guest of the event-write bound test -- one SideEffect and one durable sleep per segment, with a cleanup defer. Must verify cleanly.
	"eventwritebound": "",
	// cleat#4526: one entry returns JSON text once, one passes it through json.Marshal again. Must verify cleanly.
	"returnsobject": "",
	// cleat#1617: its only host-call route is cleat/dagrun, whose needs are
	// declared by a //cleat:require directive in that package rather than in
	// this fixture. It must verify cleanly -- if it does not, the directive is
	// not being read from imported packages again.
	"dagguest": "",
	// cleat#4538: the guest of the real-worker test of dagrun.Run -- hooks that call PollCancellation and PollSignal inside closures, children started with
	// ParentClosePolicyTerminate. Must verify cleanly.
	"dagrunreal": "",
	// cleat#4691: the guest of the real-worker determinism test for a cancel poll after a resume. Must verify cleanly.
	"cancelpollreplay": "",
	// cleat#3782: the guest of the real-worker test of a parent that awaits a child which finished first. Must verify cleanly.
	"awaitchildwake": "",
	// cleat#1983: the same shape one level over -- its only route to the five
	// host calls the agent loop makes is cleat/agentworkflow's //cleat:require
	// directive. It must verify cleanly, and the import check in
	// wasm/a_workflow_agent_wires_its_imports_from_an_imported_package_test.go
	// is what proves the five are actually wired.
	"agentguest": "",
	// cleat#1983: the Go half of the acceptance test's CLIENT. Its only route
	// to ChildWorkflow/AwaitChild is agentworkflow.RunAsChild, so like
	// agentguest it depends on the directive being read from an imported
	// package rather than on anything in this file.
	"agentclient": "",
	// cleat#1983: the workflow tool's child in the same test -- the fixture the
	// crash scenario starts through ChildWorkflow and counts the runs of. One
	// DurableCall and nothing exotic; listed because a fixture holding Go files
	// that is not listed is a fixture nothing checks.
	"summarise": "",
	"deferfunc": "",
	// cleat#4285: a guest that recovers the suspension the SDK panics for a pending child await and then makes a DurableCall. It makes the call directly, so it
	// verifies cleanly.
	"ignoredsuspend": "",
	"residentsleep":  "",
	"hotfixmarker":   "",
	// cleat#4079: a workflow that makes a call, registers a defer and then spins or fails, so the engine's failure path has a guest
	// to be killed in. Must verify cleanly.
	"killafterwork": "",
	"durablesend":   "",
	"fencereentry":  "",
	"generics":      "",
	// cleat#1967: the workflow README.md's first command runs. No DurableCall,
	// so it must verify cleanly with nothing else running.
	"hello": "",
	// cleat#1131. Its saga steps are StepCall data, so the DurableCall lives in the SDK and nothing in this
	// package writes a HostCalls method. It verifies cleanly because analyzer.DepHostCalls reads Saga.AddStepCall's
	// body (cleat#3803; a hand list of names before that). Without it the module built, imported no cleat_call,
	// and failed at run time; the import check is in cmd/cleat's an_sdk_function_that_makes_host_calls_wires_them_test.go.
	"sagaparameterised": "",
	"minimal-wf":        "",
	"noargs":            "",
	// cleat#1065: a pointer entry-point parameter means optional. It must
	// verify cleanly -- the mechanism is additive and breaks no existing rule.
	"optionalparam": "",
	"nowms":         "",
	// cleat#2020: the AwaitPromise timeout survey fixture (see
	// testdata/promisetimeout and engine's
	// an_outer_context_does_not_affect_a_promise_timeout_test.go). Nothing
	// unusual about its shape -- one entry point, one string parameter -- so
	// it must verify cleanly like every other single-call fixture here.
	"promisetimeout": "",
	"rejectpromise":  "",
	"resolvepromise": "",
	"scheduleinvoke": "",
	"signalworkflow": "",
	"spin":           "",
	"updatedispatch": "",
	// cleat#4511: one long AwaitSignals in a loop, with an update handler. One entry point, one host call each, so it must verify cleanly.
	"updatelongwait": "",
	// cleat#4539: an update handler and one WaitForEvent against a claim-shaped plugin (and, with {"mode":"own"}, the same two rows written by hand). Must verify cleanly.
	"updatewaitforevent": "",
	// cleat#4611: update handlers returning JSON, plain text and an error, with a run counter. Must verify cleanly.
	"updateresults": "",
	// cleat#4611: the same handlers, waiting for a signal so an update can arrive through the API. Must verify cleanly.
	"updateresultswait": "",
	// cleat#4546: update handlers that publish query state and return, dispatched once, so a test can read when the state reached the store. Must verify cleanly.
	"updatestate": "",
	// cleat#4546: a long-running run with update handlers that publish query state (one slow, one counting), for the real-worker test. Must verify cleanly.
	"updatewindow": "",
	// cleat#4618: creates a promise and awaits it for five minutes, so a test can settle it through the API. Must verify cleanly.
	"promisewait": "",
	// cleat#4621: waits (promise, signal, sleep) for longer than MySQL's TIMESTAMP range. Must verify cleanly.
	"longwait": "",
	// cleat#5192: DeferPhase bracketing one of three DurableCalls. One entry point. Must verify cleanly.
	"deferphase": "",
	// cleat#3418: the one-call fixtures behind TestEachRewiredMethodWiresItsImport's
	// SetScope, GetScope and RunDetached rows (wasm/hostcall_wiring_test.go).
	// One entry point, one host call each, so they must verify cleanly. This
	// table was missed when they were added, and the guard below is what said so.
	"getscope":    "",
	"rundetached": "",
	"setscope":    "",
	// cleat#2407: two entry points split across two files, used by
	// TestWasmOutputName_CrossFileEntryPointsNameTheRightFile to prove
	// wasmOutputName resolves the SELECTED entry point's own file rather
	// than some other rule (alphabetically-first filename, package name).
	// Nothing unusual about the shape otherwise -- two single-string-param
	// entry points -- so it must verify cleanly like every other fixture
	// here.
	"wasmnamecrossfile": "",
	"waitacrosscap":     "",

	// cleat#1614's floor assertion. The same Retrier.Wait as methodglobalh
	// below, reaching the host through a cleat.HostCalls field on the
	// receiver. Phase 3 admits it, and this row is what stops the phase-0
	// tightening becoming "no method may reach the host".
	"methodreceiverfield": "",

	// The known-positive. A substring of the message, not just "some error":
	// "it must fail" is satisfied by failing for any reason at all, including
	// one this fixture was never written to exercise.
	"errors": "does not have a HostCalls parameter",

	// cleat#4123. Must verify cleanly HERE: this table measures entry-point threading and shape, which the fixture's functions satisfy (the typed
	// ones return a string for that reason). The non-determinism rules it exists for (E001, E002, E003, E008...) belong to the closure scan and
	// are asserted in internal/closure/side_effect_nondeterminism_test.go, which reads the same package.
	"sideeffectnondet": "",

	// cleat#1614. A method reaching the host through the package-level h.
	// The substring is the part that is specific to a METHOD: the generic
	// "does not have a HostCalls parameter" above would be satisfied by the
	// pre-1614 message, which told the author to declare the very global that
	// makes this panic.
	"methodglobalh": "a method cannot reach the host through a package-level",

	// cleat#1986 slice 2c. A workflow declaring its exposure class in source
	// with //cleat:exposure. It must verify cleanly -- the directive is
	// metadata, not a threading rule, and a fixture that declared an exposure
	// and then failed verification would be reporting the wrong thing about
	// the declaration path. The declaration itself is asserted by
	// TestABuiltFixtureDeclaresItsExposureFromSource in wasm/.
	"exposure": "",
	// cleat#3524. Two fixtures `cleat build` and `cleat vet` both REFUSE, on a
	// bad //cleat:exposure declaration. Both verify cleanly here on purpose:
	// the refusal is not a threading error, it is read from the usage scan, and
	// is asserted by TestVetAndBuildGiveOneAnswerOnTheRefusalsOnlyBuildUsedToTake.
	"exposureconflict": "",
	"exposureinvalid":  "",
}

// TestEveryGoFixtureMatchesItsExpectedVerification is cleat#1313.
//
// testdata/generics -- the repository's own generics fixture -- did not survive
// `cleat build`, and five test files referencing it all passed, because none ran
// the stage that fails. wasm/generics_build_test.go calls BuildOutputs directly,
// which skips VerifyThreading entirely, and no CI job runs `cleat build` on a Go
// example: `git grep 'cleat build' .github/workflows/` finds only --target rust
// and --target python.
//
// The code's own comment at internal/closure/threading.go said so already --
// "nothing in CI runs cleat build on a Go example" -- which is the part worth
// noting: the gap was documented at the site and documenting it changed nothing.
// A comment cannot go red.
//
// This drives analyze(), the same function cmd/cleat's build path calls, so it
// covers VerifyThreading rather than the generation stage the existing tests
// already reach. The WASM compile beyond it is covered for a fixture by
// TestGeneratedAdapterCompilesForEveryHostCall.
func TestEveryGoFixtureMatchesItsExpectedVerification(t *testing.T) {
	dir := testdataDir(t)

	// The population is DISCOVERED, not listed twice. A fixture added to
	// testdata/ and not to the table fails here rather than being silently
	// uncovered -- which is the failure mode this whole test exists to remove,
	// one level up.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("reading testdata: %v", err)
	}
	var found []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		matches, _ := filepath.Glob(filepath.Join(dir, e.Name(), "*.go"))
		if len(matches) == 0 {
			continue // e.g. vet-checks, which holds no top-level Go files
		}
		found = append(found, e.Name())
	}
	sort.Strings(found)

	if len(found) < 15 {
		t.Fatalf("found %d Go fixtures under testdata/, expected at least 15 -- "+
			"this discovery is matching almost nothing and the table below would "+
			"be checked against an empty population", len(found))
	}

	for _, name := range found {
		want, listed := goFixtureExpectations[name]
		if !listed {
			t.Errorf("testdata/%s holds Go files and is not in goFixtureExpectations.\n\n"+
				"Add it with \"\" if it must verify cleanly, or with a substring of the "+
				"error it must produce. An unlisted fixture is an unchecked one.", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			// analyze() takes a package pattern. The ./ prefix is required:
			// without it `testdata/basic` is read as an import path, every
			// invocation fails as a bad pattern, and a sweep reports every
			// fixture broken. Measured while scoping this -- 21 of 21 "failed",
			// and only a known-good control caught it.
			pattern := "./" + filepath.ToSlash(filepath.Join("..", "..", "testdata", name))
			threadingErrs := buildBlockingErrors(t, pattern)

			var msgs []string
			for _, e := range threadingErrs {
				msgs = append(msgs, e.Message)
			}
			joined := strings.Join(msgs, "\n")

			if want == "" {
				if len(threadingErrs) != 0 {
					t.Errorf("testdata/%s fails verification but is expected to pass:\n%s", name, joined)
				}
				return
			}
			if len(threadingErrs) == 0 {
				t.Errorf("testdata/%s is expected to be REJECTED and verified cleanly.\n\n"+
					"Either the fixture was repaired -- update the table -- or the check it "+
					"exercises stopped working, which is the regression this entry exists to "+
					"catch.", name)
				return
			}
			if !strings.Contains(joined, want) {
				t.Errorf("testdata/%s was rejected, but not for the expected reason.\n"+
					"want a message containing: %q\ngot:\n%s\n\n"+
					"Failing for some other reason satisfies \"it must fail\" while proving "+
					"nothing about the rule this fixture covers.", name, want, joined)
			}
		})
	}

	// And the reverse: an entry naming a fixture that no longer exists is a
	// grant covering nothing, and it silently shrinks the checked population.
	have := map[string]bool{}
	for _, n := range found {
		have[n] = true
	}
	for name := range goFixtureExpectations {
		if !have[name] {
			t.Errorf("goFixtureExpectations names %q, which is not a Go fixture under testdata/", name)
		}
	}
}

// TestAGenericFunctionIsNotAnEntryPoint pins the specific classification
// cleat#1313 turned on, because the table above would also go green if
// testdata/generics were simply edited to remove its generics.
//
// Two functions, caught two different ways, and only one of them was caught at
// all before the fix:
//
//   - Process[T] returns (T, error), so verifyEntryPointResults rejected it --
//     the right refusal for the wrong reason. The defect is that it is not an
//     entry point, not that T is not a string.
//   - GenericLeaf[T] returns error alone, passes that check, and was therefore
//     classified as an entry point and EXPORTED. Nothing objected.
//
// The second is the one worth a test: it is silent, and it is the shape the
// threading.go comment warns about for non-generic helpers too.
func TestAGenericFunctionIsNotAnEntryPoint(t *testing.T) {
	result, _, _, raw, _, tr := analyze("./../../testdata/generics")
	threadingErrs := dropAutoThreaded(raw, tr)

	if len(threadingErrs) != 0 {
		var msgs []string
		for _, e := range threadingErrs {
			msgs = append(msgs, e.Message)
		}
		t.Fatalf("testdata/generics does not verify:\n%s", strings.Join(msgs, "\n"))
	}

	for _, ep := range result.EntryPoints {
		short := ep[strings.LastIndex(ep, ".")+1:]
		if short == "Process" || short == "GenericLeaf" {
			t.Errorf("%s is a generic function and is classified as an entry point.\n\n"+
				"An entry point is exported with a concrete signature -- wasm/exports.go "+
				"declares `var __r string` and emits `return []byte(__r)` -- so there is "+
				"nothing to instantiate T with. GenericLeaf in particular returns error "+
				"alone, so the result check cannot catch it and it ships.", short)
		}
	}
	if len(result.EntryPoints) != 1 {
		t.Errorf("testdata/generics has %d entry point(s) %v, want 1 (EntryPoint).\n\n"+
			"Its own doc comments say which is which: Process is \"a generic workflow "+
			"helper ... in the durable closure\" and GenericLeaf is \"a generic durable "+
			"leaf\".", len(result.EntryPoints), result.EntryPoints)
	}
}

// buildBlockingErrors returns the threading errors that would actually stop
// `cleat build`, which is NOT the same set analyze() returns.
//
// VerifyThreading reports the PRE-TRANSFORM state deliberately, so it names
// functions auto-threading is about to fix; cmd/cleat drops those with
// dropAutoThreaded before deciding, and failing on them once made `cleat build`
// reject packages the next stage was designed to repair (IMPROVEMENT-PLAN
// 3.229).
//
// The first version of this test omitted that step and reported
// testdata/autothread as broken -- a fixture that exists precisely to have
// pre-transform errors and build cleanly anyway. It was wrong in the direction
// that matters least (over-reporting), but a test modelling a decision has to
// model the whole decision, or it is asserting something the product never
// claimed.
func buildBlockingErrors(t *testing.T, pattern string) []closure.ThreadingError {
	t.Helper()
	_, _, _, raw, _, tr := analyze(pattern)
	return dropAutoThreaded(raw, tr)
}
