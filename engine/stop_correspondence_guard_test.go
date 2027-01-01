package engine

import (
	"fmt"
	goscanner "go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// A host call the host can refuse mid-defer-segment has THREE surfaces, and all
// three have to agree or the refusal is lost on the way to some guest.
//
//	1. the host      -- `if s.stopBeforeNewWork() { return callSuspendSentinel }`
//	2. the Go guest  -- the adapter's decoder wrapped in withSuspendCheck, so it
//	                    tests bit 31 BEFORE reading any field
//	3. the component -- a WIT signature returning result<string, call-failure>,
//	                    so `suspended` is a case of the type rather than a value
//	                    a service could also produce
//
// WHY A GUARD AND NOT A CONVENTION. Four separate changes have each added one of
// these by hand and the inventory came up short three times: §3.83 guarded
// `cleat_call`; §3.84 added four more and its table omitted
// `DurableCallWithHeartbeat` from the very family it was enumerating; §3.104
// added `Fetch`, noting the inventory had been built "by reading the entry
// points a guest uses to reach a service"; §3.111 added the heartbeat as the
// eighth. The count is not the argument. The argument is that the fifth person
// will add one by hand too.
//
// `withSuspendCheck`'s own comment already claims what this test enforces --
// "so the check cannot be forgotten by a decoder that is added later" -- and
// that claim was false the day it was written, because the wrapper is opt-in and
// the heartbeat adapter was the counterexample for weeks.
//
// WHAT ALREADY EXISTS AND WHY THIS IS NOT IT. The Java parity test
// (java_sdk_stop_bit_parity_test.go) pins the host-side count and fires when it
// moves -- it is what caught §3.111 -- but it checks ONE guest language, and
// Rust (and AssemblyScript, until cleat#4023 removed it) had per-method coverage
// with no host-side pin at all, so a ninth site passed both of them silently. This test is about the
// correspondence rather than about any one SDK.

// exemption reasons. Constants rather than comments, because "why is this
// exempt" has to be answerable by grep, and because a comment gets copied onto
// the next entry without being reread -- at which point two entries appear to
// have the same reason when they do not.
type exemptReason string

const (
	// reasonNoGoAdapter: Go never imports this host function, so there is no
	// decoder to wrap. Not a gap -- the Go guest reaches the same host function
	// through one that IS guarded.
	reasonNoGoAdapter exemptReason = "no-go-adapter"

	// reasonNotInTheComponentWorld: the host function has no WIT declaration at
	// all, so a component guest cannot call it and there is no signature to
	// carry the refusal. There was a sibling, reasonWitIsStillCoreABI, for a
	// function the world DOES declare and declares wrongly (out-pointers into
	// linear memory); it had one user, DurableAwaitSignals, and was deleted when
	// cleat#3786 redesigned that signature, because a constant nothing carries is
	// a reason nobody can be held to.
	reasonNotInTheComponentWorld exemptReason = "not-in-the-component-world"
)

// stopSurface declares, for one host stop site, which Go adapters and which WIT
// functions carry the same refusal. Discovery of the SITES is automatic; only
// the naming is declared, because the three surfaces use three naming
// conventions and none is derivable from the others (DurableCallWithRetry is
// `durable-call-retry`, not `durable-call-with-retry`).
type stopSurface struct {
	adapters   []string
	wit        []string
	adapterWhy exemptReason // set when adapters is deliberately empty
	witWhy     exemptReason // set when wit is deliberately empty

	// py names the Python SDK methods that decode this call, and is REQUIRED
	// when the WIT function returns a scalar rather than result<...>.
	//
	// For a result<...> call the component guest cannot misread a stop: the
	// refusal is a case of the return type and there is no other way to read
	// it. A scalar return gives that up -- bit 31 arrives inside an ordinary
	// word -- so something has to assert the SDK tests it, and this is that
	// something. Dropping the WIT requirement without adding this would have
	// removed a structural guarantee and replaced it with nothing.
	py []string
}

var stopSurfaces = map[string]stopSurface{
	// The host stops a defer registration only in a segment over a KILLED run (WithStopAtLastStoppable, cleat#4079), where
	// the registration can be the last stoppable event. WIT durable-defer returns result<string, call-failure> for that;
	// both Go adapters carry the sentinel test even though no core module is given this stop today, because the host cannot
	// know which language reads it and bit 31 is free in the layout.
	"DurableDefer": {
		adapters: []string{"DurableDefer", "DurableDeferFunc"},
		wit:      []string{"durable-defer"},
	},
	// resolve_promise and reject_promise (cleat#4079): effects another run may be waiting on, so a defer segment's body must not make
	// them. Both return a packed u64, so the stop rides in bit 31 like send's and run_detached's, decoded by every SDK
	// (py names the Python methods; reply_to_signal is an SDK method over resolve_promise and needs no entry of its own).
	"ResolvePromise": {
		adapters: []string{"ResolvePromise"},
		wit:      []string{"durable-resolve-promise"},
		py:       []string{"resolve_promise"},
	},
	"RejectPromise": {
		adapters: []string{"RejectPromise"},
		wit:      []string{"durable-reject-promise"},
		py:       []string{"reject_promise"},
	},
	"AcquireLock": {
		// The first stop site whose WIT function returns a SCALAR rather than
		// result<string, call-failure>, which is why witCallOutcomeFuncs now
		// reports a third category. §3.113 recorded the rule as wrong for
		// numeric calls and deliberately did not change it, on the grounds
		// that a rule loosened before it has a case is a rule nobody can
		// falsify. This is the case.
		// "AcquireLockMs" was here until 2026-09-05. It named an adapterDefs
		// entry for a field cleat.HostCallsOptions does not have, so the
		// generator emitted `AcquireLockMs:` into the struct literal and no
		// workflow using a lock could compile. cleat_acquire_lock reaches the
		// host through the AcquireLock adapter alone -- HostCallsImpl.AcquireLockMs
		// calls opts.AcquireLock. See IMPROVEMENT-PLAN.md 3.204.
		adapters: []string{"AcquireLock"},
		wit:      []string{"durable-acquire-lock"},
		py:       []string{"acquire_lock_ms"},
	},
	// The three fire-and-forget calls (§3.302). All scalar-returning, so each needs `py`.
	//
	// Until cleat#4193 these three declared `adapters: nil` with reasonNoGoAdapter, on the grounds that they were ABSENT FROM wasm/usage.go.
	// That was already false: wasm/usage.go maps cleat_signal_workflow, cleat_send and cleat_schedule_invoke to the SignalWorkflow, DurableSend
	// and ScheduleInvoke adapters, so the scanner records them as used and HostCallsOptions carries their fields. What was missing was the
	// sentinel test in those three adapters, and this entry excused it -- the entry named the reason a Go adapter SHOULD be absent, and a
	// declaration is not a measurement. The d0 probe (tests/hostcalls/runner, TestR1StopProbe) measured the consequence: a Go guest refused in
	// a defer segment read the sentinel as errCode 0x80000000, ran on and executed the step the segment exists to prevent.
	//
	// DurableScheduleInvoke's entry is keyed by the ENGINE method, but the adapter is `ScheduleInvoke`: adapterDefs is keyed by the field name
	// the generator emits, and `DurableScheduleInvoke` is not one (allAdapters would refuse it).
	"SignalWorkflow": {
		adapters: []string{"SignalWorkflow"},
		wit:      []string{"durable-signal-workflow"},
		py:       []string{"signal_workflow"},
	},
	"DurableSend": {
		adapters: []string{"DurableSend"},
		wit:      []string{"durable-send"},
		py:       []string{"send"},
	},
	"DurableScheduleInvoke": {
		adapters: []string{"ScheduleInvoke"},
		wit:      []string{"durable-schedule-invoke"},
		py:       []string{"schedule_invoke"},
	},
	// The three string-returning calls (§3.300). Before that change their WIT
	// spelled the return as a bare `string`, which has nowhere to put the
	// sentinel -- so these are the calls §3.113 identified as needing the
	// signature change rather than the scalar rule §3.301 introduced. No `py`
	// field: once the return is result<...>, the component guest cannot misread
	// a stop, which is the guarantee `py` exists to substitute for.
	"SideEffect": {
		adapters: []string{"SideEffect"},
		wit:      []string{"side-effect"},
	},
	"ScheduleCron": {
		adapters: []string{"ScheduleCron"},
		wit:      []string{"durable-schedule-cron"},
	},
	// cleat#4113: the lookup that lets an SDK skip running a side effect's function on replay. A FRESH lookup in a stopped workflow is
	// refused so the function, which may call an API, never runs.
	"SideEffectRecorded": {
		adapters: []string{"SideEffectRecorded"},
		wit:      []string{"side-effect-recorded"},
	},
	// cleat#4159: a defer segment's body must not continue as new. Both calls return a packed u64 (a scalar), so the stop rides in bit 31
	// and every SDK has to test it: Go's adapters are guarded, Java and Rust carry the check, C# tests it first in Packed.CheckHostResult,
	// and py names the Python methods that do.
	"ContinueAsNew": {
		adapters: []string{"ContinueAsNew"},
		wit:      []string{"durable-continue-as-new"},
		py:       []string{"continue_as_new"},
	},
	"ContinueAsNewWithVersion": {
		adapters: []string{"ContinueAsNewWithVersion"},
		wit:      []string{"continue-as-new-versioned"},
		py:       []string{"continue_as_new_versioned"},
	},
	// cleat#4083. Go's adapter is guarded; Java and Rust carry the check. The WIT function returned nothing until
	// cleat#5176 made it result<_, call-failure>, so a component guest receives the stop now.
	"DeleteCron": {
		adapters: []string{"DeleteCron"},
		wit:      []string{"durable-delete-cron"},
	},
	// The cleat#4079 audit. Go's adapters are guarded; Java and Rust carry the
	// check. CreatePromise's WIT function returns result<string, call-failure>
	// (cleat#5170), and SetScope's does too (cleat#5145), so a component guest
	// receives the stop at both.
	"CreatePromise": {
		adapters: []string{"CreatePromise"},
		wit:      []string{"durable-create-promise"},
	},
	// Keyed by SetScope, the method that goes through step (the refusal is the dispatcher's, cleat#4211); it is also the Go adapter.
	"SetScope": {
		adapters: []string{"SetScope"},
		wit:      []string{"set-scope"},
	},
	// Keyed by DurableCall, the method that goes through step: the refusal is the dispatcher's (cleat#4152, G3), and the method is also the Go adapter.
	"DurableCall": {
		adapters: []string{"DurableCall"},
		wit:      []string{"durable-call"},
	},
	"DurableCallWithRetry": {
		adapters: []string{"DurableCallWithRetry"},
		wit:      []string{"durable-call-retry"},
	},
	// The attempt loop of the same host call (cleat#4210): it stops between attempts after a refused event write, with the sentinel the call's
	// entry returns, so the adapter and the WIT function are the ones above.
	"freshCallWithRetry": {
		adapters: []string{"DurableCallWithRetry"},
		wit:      []string{"durable-call-retry"},
	},
	// Keyed by DurableCallWithHeartbeat, the method that goes through step: the refusal is the dispatcher's (cleat#4152, G3), and the method is also the Go adapter.
	"DurableCallWithHeartbeat": {
		adapters: []string{"DurableCallWithHeartbeat"},
		wit:      []string{"durable-call-heartbeat"},
	},
	// One host method serves both entry points, which is why the method count
	// (8) and the entry-point count (9) differ, and why §3.84's table shows
	// fewer rows than either. Any sentence about "how many paths" has to say
	// which of the three it means.
	"childWorkflowWithVersion": {
		adapters: []string{"ChildWorkflow", "ChildWorkflowWithOptions"},
		wit:      []string{"durable-child-workflow", "durable-child-workflow-with-options"},
	},
	// Keyed by PluginCall, the method that goes through step: the refusal is the dispatcher's (cleat#4152, G3).
	"PluginCall": {
		adapters: []string{"PluginCall"},
		wit:      []string{"plugin-call"},
	},
	// Keyed by PluginCallStreaming, the method that goes through step: the refusal is the dispatcher's (cleat#4152, G3).
	"PluginCallStreaming": {
		adapters: []string{"PluginCallStreaming"},
		wit:      []string{"plugin-call-streaming"},
	},
	"Fetch": {
		// cleat/runtime_workflow.go's DurableFetch routes through
		// DurableCall("http", "fetch", ...), which is guarded above, so a Go
		// guest never imports cleat_fetch and there is no adapter to wrap.
		// The exposure §3.104 fixed was to Java and AssemblyScript, which do
		// import it directly.
		adapters:   nil,
		adapterWhy: reasonNoGoAdapter,
		wit:        []string{"fetch"},
	},
	// The detached-run site, reached by TWO host calls: cleat_run_detached and
	// cleat_start_detached, which is the same work returning the run id
	// (cleat#1154). engine.execSession.RunDetached and .StartDetached both
	// delegate to the unexported runDetached, which is where
	// stopBeforeNewWork is consulted -- so the key is the shared body and both
	// adapters are named.
	//
	// This entry carried `adapterWhy: reasonNoGoAdapter` and
	// `witWhy: reasonNotInTheComponentWorld` until cleat#1154, and by then BOTH
	// exemptions were stale. They were true when written: Go's RunDetached took
	// a closure, which cannot cross the ABI, and Python had no binding. #806
	// changed the Go signature and added the wasm/usage.go row; §3.253 added
	// durable-run-detached to cleat.wit and wired the Python method. Neither
	// change removed the exemption, and nothing failed -- an exemption is only
	// ever read when something is missing, so a stale one silently covers
	// whatever arrives at that line next. What it covered here was a real
	// defect: the RunDetached adapter did not test the sentinel, so a Go guest
	// refused mid-segment read bit 31 as errCode=0x80000000 and got an ordinary
	// error rather than ErrSuspend.
	"runDetached": {
		adapters: []string{"RunDetached", "StartDetached"},
		wit:      []string{"durable-run-detached"},
		py:       []string{"run_detached"},
	},
	// The two update calls. Both consult stopBeforeNewWork for the same reason
	// DurableAwaitSignals does: delivering an update runs guest code that can
	// start calls, children and timers, and completing one settles a caller's
	// promise. A defer segment exists to run a terminated workflow's cleanup,
	// not to service new requests.
	//
	// DurablePollUpdate's WIT function returns result<string, call-failure>
	// (cleat#5145), so a component guest receives the stop. DurableCompleteUpdate
	// below still carries reasonNotInTheComponentWorld, which is stale: the WIT
	// declares durable-complete-update (-> u64), so it has a signature and wants
	// a `py` entry rather than that reason. Left as found; this change closes
	// only the two string callbacks.
	"DurablePollUpdate": {
		adapters: []string{"PollUpdate"},
		wit:      []string{"durable-poll-update"},
	},
	"DurableCompleteUpdate": {
		adapters: []string{"CompleteUpdate"},
		wit:      nil,
		witWhy:   reasonNotInTheComponentWorld,
	},
	// The ENGINE method is durableAwaitSignals, not the exported DurableAwaitSignals: since cleat#4750 the exported method is a one-line delegate, and the
	// stop text (suspendingAwaitResult) lives in the unexported constructor both callers share — one construction of the await's stepArgs, so the wait carry
	// (cleat#4511) cannot drift between the public import and the WaitForEvent loop. The host site and its ABI adapter are unchanged: DurableAwaitSignals still
	// reaches this method for cleat_await_signals. The scan keys on the method that holds the text, which is why the key moved and the adapters did not.
	"durableAwaitSignals": {
		adapters: []string{"DurableAwaitSignals"},
		// The WIT function returns result<signal-outcome, call-failure> since
		// cleat#3786. It was
		//   (names, timeout-ms, sig-name-ptr, sig-name-max-len, payload-ptr,
		//    payload-max-len) -> u64
		// -- out-pointers addressing the guest's linear memory, while the
		// component dispatch writes into a HOST buffer -- so it never worked on a
		// component (§3.267), and a stop could only ride inside the word. The stop
		// is call-failure.suspended now, like every other result-returning
		// function here.
		wit: []string{"durable-await-signals"},
	},
	"AwaitPromise": {
		// A stop site by suspendingAwaitResult alone (cleat#3383): it never asks
		// stopBeforeNewWork, so an await_promise in a defer segment is not
		// refused -- only a suspending one is answered with the sentinel.
		//
		// The WIT function returns result<await-outcome, call-failure> since
		// cleat#3425 (it was a bare `string`, which had no case for a stop, a
		// timeout or an error). The stop is call-failure.suspended, like every
		// other result-returning function here.
		adapters: []string{"AwaitPromise"},
		wit:      []string{"durable-await-promise"},
	},
	"waitForEventLoop": {
		// The loop both cleat_wait_for_event and cleat_wait_for_event_resumable run (WaitForEvent and WaitForEventResumable only delegate to it, cleat#4539).
		// The claim/register/re-claim loop the application used to write by hand
		// (cleat#2998). It consults stopBeforeNewWork for the same reason a
		// fresh await does: it registers an awaiter and then suspends, so in a
		// defer segment it would leave a terminated workflow waiting for a
		// signal instead of finishing its cleanup.
		//
		// Both WIT functions it serves are declared now (cleat#4539, the Python
		// half): cleat:host-calls/durable-wait's durable-wait-for-event and
		// durable-wait-for-event-resumable, both result<string, call-failure>.
		// Until that commit the loop had no declaration to name and carried
		// reasonNotInTheComponentWorld; the Python SDK binds both calls, so
		// neither the "not in the component world" reason nor the old
		// "the Python SDK does not bind this call at all" note is true any more.
		//
		// No `py`, which follows rather than being an omission: `py` exists to
		// substitute for the guarantee a result<...> return provides, and both
		// functions carry that return already.
		adapters: []string{"WaitForEvent", "WaitForEventResumable"},
		wit:      []string{"durable-wait-for-event", "durable-wait-for-event-resumable"},
	},
}

func repoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", rel))
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(b)
}

// hostStopSites returns the execSession methods that can answer a guest with
// the stop sentinel: those that consult stopBeforeNewWork, and those that
// return suspendingAwaitResult.
//
// The second kind was invisible to this scan until cleat#3383. A suspending
// await returns the sentinel so the guest cannot take its timeout branch
// (cleat#3378), which makes the call a stop site whether or not it ever asks
// about a defer segment. DurableAwaitSignals and WaitForEvent happened to be
// sites already through stopBeforeNewWork; AwaitPromise is the first call that
// reaches the sentinel only this way, so a scan keyed on one name reported a
// guarded Go adapter with no host site behind it.
//
// The definition of stopBeforeNewWork itself contains its own name and is not a
// caller. Excluding it is not cosmetic: including it inflates the count by one,
// and a count is exactly the thing that cannot tell you it counted itself. The
// first hand-run of this scan reported 8 where the answer was 7.
func hostStopSites(t *testing.T) map[string]bool {
	t.Helper()
	return hostStopSitesIn(engineSources(t))
}

// hostStopSitesIn is the scan over sources already read (file name -> text), so the rule can be tested on text. It derives the set of specs that are
// no stop site from the SAME sources (neverStopIn over their declarations), so there is no set to hand it wrong: a spec declared BEFORE its host call,
// which no adjacency can attribute to that call, is how a test makes the set decide something.
func hostStopSitesIn(sources map[string]string) map[string]bool {
	unrefused := neverStopIn(specDeclsIn(sources))
	decl := regexp.MustCompile(`(?m)^func \(s \*execSession\) ([A-Za-z_]\w*)\(`)
	sites := map[string]bool{}
	for _, src := range sources {
		locs := decl.FindAllStringSubmatchIndex(src, -1)
		for i, loc := range locs {
			name := src[loc[2]:loc[3]]
			end := len(src)
			if i+1 < len(locs) {
				end = locs[i+1][0]
			}
			// step is the dispatcher (cleat#4152): it consults stopBeforeNewWork for every host call that goes through it, so it is not a host
			// call and counting it would name a site no guest can reach. The host calls that go through it ARE sites, and are found below.
			//
			// canPark is the park helper's eligibility test (cleat#4152, W2b): it consults stopBeforeNewWork to decide whether a wait may PARK, and
			// it answers parkOrSuspend with a bool, never a refusal to a guest, so it is not a host call and counting it would name a site no guest
			// can reach. The exemption says something about CALLERS, like leaveReplay's: canPark is called only from parkOrSuspend, and
			// TestCanParkIsCalledOnlyByParkOrSuspend (park_test.go) fails if another function calls it, because a caller that used it to refuse a
			// guest would consult canPark and never stopBeforeNewWork, and this scan could not see it.
			if name == "stopBeforeNewWork" || name == "suspendingAwaitResult" || name == "step" || name == "canPark" {
				continue
			}
			body := src[loc[0]:end]
			if callsInCode(body, "stopBeforeNewWork") || callsInCode(body, "suspendingAwaitResult") || goesThroughStep(body, unrefused) {
				sites[name] = true
			}
		}
	}
	return sites
}

// stepCall matches the dispatcher call a host call makes in code: s.step(ctx, m, &someStep, ...).
var stepCall = regexp.MustCompile(`\bs\.step\(`)

// stepCallSpec reads which spec a host call hands to the dispatcher: s.step(ctx, m, &someStep, ...).
var stepCallSpec = regexp.MustCompile(`\bs\.step\(\s*[^,()]+,\s*[^,()]+,\s*&(\w+)`)

// specDecl finds the package-level `var x = stepSpec{ ... }` declarations; the body ends at the first closing brace in column 0, which a
// declaration's own closures (indented with tabs) never contain.
var specDecl = regexp.MustCompile(`(?s)\nvar (\w+) = stepSpec\{(.*?)\n\}`)

// neverRefusedSpecs names the specs declared `Refuse: neverRefuse`: steps the dispatcher does NOT refuse (cleat#4211). The scans that count REFUSAL
// sites read it (the Java parity count of `stopBeforeNewWork` sites, the hand-off test): a call that goes through step is a refusal site only if its
// spec can be refused, so counting every s.step caller one (as this scan did while every non-Pure step was refused) reports ReleaseLock as a call
// the SDKs must guard, and the Java count one too high. Reading the declaration, not a list kept here, means a new spec that says
// `Refuse: neverRefuse` is understood the day it is written. A spec with any OTHER Refuse is not in this set and so counts as a site: the scan
// cannot prove an arbitrary Refuse never refuses, and over-counting fails loudly.
func neverRefusedSpecs(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for name, body := range stepSpecDecls(t) {
		if declaresNeverRefuse(body) {
			out[name] = true
		}
	}
	return out
}

// neverStopSpecs names the specs a host call can go through WITHOUT being a host STOP site: never refused AND unable to answer the guest with the stop
// sentinel in any other way. "Never refused" and "never a stop site" are different claims, and conflating them was the defect W4 of cleat#4152
// found. await_promise is declared `Refuse: neverRefuse` (it never asked stopBeforeNewWork: a defer body records and suspends), and it is STILL a
// stop site, because a suspending await answers the guest with the sentinel (cleat#3383) and every SDK has to check the stop bit on it. So a spec
// that can return suspendingAwaitResult() or callSuspendSentinel from its own declaration, or waits through awaitSuspendOrPark, is not in this set
// whatever its Refuse says. Without that,
// moving the call onto the dispatcher dropped it from the host stop sites and the SDK coverage test then told the SDKs to stop guarding it. Only the
// stop-site scan (hostStopSites) reads this; the refusal counts read neverRefusedSpecs, because await_promise is not a REFUSAL site and the Java
// parity count is one of refusals.
func neverStopSpecs(t *testing.T) map[string]bool {
	t.Helper()
	return neverStopIn(stepSpecDecls(t))
}

// stepSpecDecls reads every `var x = stepSpec{ ... }` declaration in the engine's non-test source: name -> the declaration's body, comments blanked.
func stepSpecDecls(t *testing.T) map[string]string {
	t.Helper()
	return specDeclsIn(engineSources(t))
}

// engineSources reads the engine's non-test Go source: file name -> text.
func engineSources(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading engine/: %v", err)
	}
	out := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		b, err := os.ReadFile(e.Name())
		if err != nil {
			t.Fatalf("reading %s: %v", e.Name(), err)
		}
		out[e.Name()] = string(b)
	}
	return out
}

// specDeclsIn is stepSpecDecls over sources already read.
func specDeclsIn(sources map[string]string) map[string]string {
	out := map[string]string{}
	for _, src := range sources {
		for _, m := range specDecl.FindAllStringSubmatch(blankComments(src), -1) {
			out[m[1]] = m[2]
		}
	}
	return out
}

var neverRefuseDecl = regexp.MustCompile(`\bRefuse:\s*neverRefuse\b`)
var sentinelToken = regexp.MustCompile(`\bcallSuspendSentinel\b`)

// waitCall matches a call to awaitSuspendOrPark, the wait both awaits share. Its contract is the point: a wait that does not settle SUSPENDS the run and
// hands the guest the stop word (suspendingAwaitResult), so a spec that waits through it is a stop site by construction. Reading only the two places a
// spec spells the stop itself (an invented-deadline branch, an event-cap refusal) left that status resting on branches a refactor could move behind a
// helper without changing what the call does (cleat-review, #4270). It has arguments, so callsInCode, which matches `name()`, cannot see it.
var waitCall = regexp.MustCompile(`\bawaitSuspendOrPark\(`)

// declaresNeverRefuse says whether a spec's declaration reads `Refuse: neverRefuse`.
func declaresNeverRefuse(body string) bool { return neverRefuseDecl.MatchString(body) }

// canAnswerWithTheStop says whether a spec's declaration can hand the guest the stop sentinel, by calling suspendingAwaitResult() or naming
// callSuspendSentinel in code. The declaration is read with comments already blanked.
func canAnswerWithTheStop(body string) bool {
	return callsInCode(body, "suspendingAwaitResult") || sentinelToken.MatchString(body) || waitCall.MatchString(body)
}

// neverStopIn is neverStopSpecs over declarations already read, so the rule can be tested on text.
func neverStopIn(decls map[string]string) map[string]bool {
	out := map[string]bool{}
	for name, body := range decls {
		if declaresNeverRefuse(body) && !canAnswerWithTheStop(body) {
			out[name] = true
		}
	}
	return out
}

// goesThroughStep reports whether a host call's text (the method and the spec value that follows it, up to the next method) calls the
// dispatcher with a spec the dispatcher can refuse. A call that went through step with a Pure spec would be wrongly counted a stop site; the
// dispatcher's own tests assert no spec declares Pure and records (cleat#4152). A call to a spec in unrefused (`Refuse: neverRefuse`) is not a site.
//
// A step call whose spec this cannot read counts as a site: that over-reports, and an over-count fails loudly (the Java count's equality), where
// an under-count would pass a call the SDKs do not guard.
//
// The text it reads runs from a method to the NEXT method, so a package-level helper (not a method) that calls s.step and sits between two
// methods is attributed to the one before it. That can only ADD a site, and the Java count's equality then fails loudly: the safe direction.
func goesThroughStep(body string, unrefused map[string]bool) bool {
	code := blankComments(body)
	calls := stepCall.FindAllStringIndex(code, -1)
	if len(calls) == 0 {
		return false
	}
	named := stepCallSpec.FindAllStringSubmatch(code, -1)
	if len(named) < len(calls) {
		return true
	}
	for _, m := range named {
		if !unrefused[m[1]] {
			return true
		}
	}
	return false
}

// callsInCode reports whether src contains a call `name()` in CODE: the three
// tokens name ( ) as the Go scanner reads them, which skips comments and keeps a
// string literal as one token.
//
// It replaced strings.Contains on the raw method text, and the difference is the
// whole point. A substring scan cannot tell a call from a sentence about the
// call: the comment cleat#3383 added above AwaitPromise's deadline-passed return
// quoted `suspendingAwaitResult()`, so with all three real returns reverted this
// scan still counted AwaitPromise as a stop site and the guard reported
// agreement. Measured by the reviewer on that head: reverted host, comment
// present, PASS; the same revert with the comment reworded, FAIL. A check that
// is satisfied by the text describing the thing it checks passes on exactly the
// trees it exists to reject.
func callsInCode(src, name string) bool {
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var sc goscanner.Scanner
	// A body is a fragment, not a file, and it may end mid-token; errors are
	// expected and say nothing about whether a call was seen.
	sc.Init(file, []byte(src), func(token.Position, string) {}, 0)
	var ident, lparen bool
	for {
		_, tok, lit := sc.Scan()
		if tok == token.EOF {
			return false
		}
		switch {
		case ident && lparen && tok == token.RPAREN:
			return true
		case ident && tok == token.LPAREN:
			lparen = true
			continue
		}
		ident = tok == token.IDENT && lit == name
		lparen = false
	}
}

// adaptersWithSuspendCheck returns the adapterDefs keys whose decoder is wrapped
// in withSuspendCheck, and the full set of keys, from wasm/adapter_metadata.go.
func adaptersWithSuspendCheck(t *testing.T) (wrapped, all map[string]bool) {
	t.Helper()
	src := repoFile(t, "wasm/adapter_metadata.go")
	key := regexp.MustCompile(`(?m)^\t"([A-Za-z]+)": \{`)
	locs := key.FindAllStringSubmatchIndex(src, -1)
	wrapped, all = map[string]bool{}, map[string]bool{}
	for i, loc := range locs {
		name := src[loc[2]:loc[3]]
		end := len(src)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		all[name] = true
		if strings.Contains(src[loc[0]:end], "ResultStmts: withSuspendCheck(") {
			wrapped[name] = true
		}
	}
	return wrapped, all
}

// witCallOutcomeFuncs returns the WIT interface functions returning
// result<string, call-failure>, and the full set of function names.
// witCallOutcomeFuncs splits cleat.wit's functions three ways, not two.
//
// `outcome` returns result<string, call-failure>: a stop is a case of the type
// and a component guest cannot read it as anything else.
//
// `scalar` returns u64 or s64, wide enough to carry bit 31 with the sentinel's
// other 63 bits zero. A stop is expressible, but NOT structurally unmissable --
// the guest has to test for it, which is why a stopSurface naming a scalar WIT
// function must also name the Python methods that do (see the `py` field).
//
// s64 is included and u32 is not. Bit 31 is the sign bit of a 32-bit word, so
// on a u32 the sentinel is either unrepresentable or aliases a negative value
// depending on how the binding lifts it; on s64 it is an ordinary positive
// 2147483648. No stop site returns u32 today and this is what stops one being
// added quietly.
func witCallOutcomeFuncs(t *testing.T) (outcome, scalar, all map[string]bool) {
	t.Helper()
	return classifyWitFuncs(repoFile(t, "python-sdk/wit/cleat.wit"))
}

// witFuncDecl matches one WIT function declaration, with or without a return type. The parameters may not contain ';', which is what keeps a
// function with NO return (`durable-defer-phase: func(on: bool);`) from swallowing the declaration after it: this used to read
// `func\(.*?\)\s*->`, whose non-greedy body ran on past the first ';' to the next arrow. That attributed the next function's return to the
// wrong name and dropped the next function from the set, so durable-continue-as-new, the declaration right after durable-defer-phase, was
// invisible to every check that reads this (cleat#4159).
var witFuncDecl = regexp.MustCompile(`(?s)\n\s*([a-z0-9-]+): func\(([^;]*?)\)\s*(?:->\s*([^;]+))?;`)

// classifyWitFuncs is witCallOutcomeFuncs over a source text, so a test can hand it a known positive.
func classifyWitFuncs(src string) (outcome, scalar, all map[string]bool) {
	outcome, scalar, all = map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, m := range witFuncDecl.FindAllStringSubmatch(src, -1) {
		name, ret := m[1], strings.TrimSpace(m[3])
		all[name] = true
		switch {
		case strings.Contains(ret, "call-failure"):
			outcome[name] = true
		case ret == "u64", ret == "s64":
			scalar[name] = true
		}
	}
	return outcome, scalar, all
}

// TestTheWitScanSeesTheFunctionAfterOneWithNoReturn is the known positive for the extractor above. The first declaration returns nothing, as
// durable-defer-phase does, and the second returns a scalar, as durable-continue-as-new does.
func TestTheWitScanSeesTheFunctionAfterOneWithNoReturn(t *testing.T) {
	const src = "interface x {\n    /// a\n    durable-defer-phase: func(on: bool);\n\n    /// b\n    durable-continue-as-new: func(input: string) -> u64;\n\n" +
		"    some-call: func(\n        input: string,\n    ) -> result<string, call-failure>;\n}\n"
	outcome, scalar, all := classifyWitFuncs(src)
	for _, name := range []string{"durable-defer-phase", "durable-continue-as-new", "some-call"} {
		if !all[name] {
			t.Errorf("%s is missing from the scanned set %v", name, all)
		}
	}
	if !scalar["durable-continue-as-new"] || scalar["durable-defer-phase"] {
		t.Errorf("scalar set = %v, want durable-continue-as-new and not durable-defer-phase", scalar)
	}
	if !outcome["some-call"] || len(outcome) != 1 {
		t.Errorf("outcome set = %v, want exactly some-call", outcome)
	}
}

// pySDKStopChecks reports which Python HostCalls methods test the stop sentinel
// before decoding, by parsing the SDK rather than trusting a list.
//
// "Tests it" means reaching _raise_if_stopped, directly or through
// _check_host_result, which calls it first. Both are in host_calls.py.
func pySDKStopChecks(t *testing.T) map[string]bool {
	t.Helper()
	src := repoFile(t, "python-sdk/cleat_sdk/host_calls.py")
	out := map[string]bool{}
	def := regexp.MustCompile(`(?m)^    def (\w+)\(`)
	locs := def.FindAllStringSubmatchIndex(src, -1)
	for i, loc := range locs {
		end := len(src)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		body := src[loc[0]:end]
		name := src[loc[2]:loc[3]]
		if strings.Contains(body, "_raise_if_stopped(") || strings.Contains(body, "_check_host_result(") {
			out[name] = true
		}
	}
	return out
}

func sortedStopKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// TestTheThreeStopSurfacesAgree is the guard. See the file comment for why the
// correspondence is three-way rather than two.
func TestTheThreeStopSurfacesAgree(t *testing.T) {
	sites := hostStopSites(t)
	wrappedAdapters, allAdapters := adaptersWithSuspendCheck(t)
	outcomeWit, scalarWit, allWit := witCallOutcomeFuncs(t)
	pyChecks := pySDKStopChecks(t)

	// -- vacuity, per thing rather than per total ---------------------------
	//
	// A floor on a total is satisfied by the wrong things being present: an
	// earlier guard in this repo passed `len(x) >= 8` while nine AssemblyScript
	// cases were invisible, because eight Java and Rust ones remained. So each
	// scan is checked for a specific member it cannot legitimately lose as well
	// as for a plausible size.
	for _, c := range []struct {
		what string
		got  map[string]bool
		min  int
		must string
		// alsoIf names a second reason the canary can be absent, when the scan
		// being too narrow is not the only one.
		alsoIf string
	}{
		{"host stop sites", sites, 6, "DurableCall", ""},
		// A member only the suspendingAwaitResult arm of the scan can find
		// (cleat#3383). Without it, narrowing the scan back to
		// stopBeforeNewWork passes this vacuity check and fails only the
		// reverse direction below, for a reason that reads like a host regression.
		{"host stop sites", sites, 6, "AwaitPromise",
			"OR AwaitPromise's host sites were reverted: it is a stop site only by returning " +
				"suspendingAwaitResult() in code (cleat#3383), so check engine/promises.go before " +
				"widening the scan"},
		{"adapters with withSuspendCheck", wrappedAdapters, 6, "DurableCall", ""},
		{"all adapterDefs keys", allAdapters, 30, "DurableSleep", ""},
		{"WIT call-outcome functions", outcomeWit, 6, "durable-call", ""},
		{"WIT scalar-returning functions", scalarWit, 15, "durable-acquire-lock", ""},
		// The canary is deliberately NOT acquire_lock_ms, the method this file
		// actually requires. Using the method under test makes the vacuity check
		// fire first when it is removed, so the per-site check below can never
		// be reached and cannot be falsified. Measured: it did exactly that.
		{"Python methods testing the stop sentinel", pyChecks, 8, "signal_workflow", ""},
		{"all WIT functions", allWit, 30, "durable-sleep", ""},
	} {
		if len(c.got) < c.min {
			t.Fatalf("%s: found %d, expected at least %d -- this scan is matching "+
				"almost nothing and would pass whatever the tree said", c.what, len(c.got), c.min)
		}
		if !c.got[c.must] {
			why := "the scan is reading the wrong thing"
			if c.alsoIf != "" {
				why += ", " + c.alsoIf
			}
			t.Fatalf("%s: %q is missing, so %s. "+
				"A size floor alone would not have caught this: the other entries are present.",
				c.what, c.must, why)
		}
	}

	// -- 1. every host stop site declares its surfaces ----------------------
	for _, site := range sortedStopKeys(sites) {
		if _, ok := stopSurfaces[site]; !ok {
			t.Errorf("engine method %q can answer a guest with the stop sentinel (it consults stopBeforeNewWork or returns suspendingAwaitResult) and is not in stopSurfaces.\n\n"+
				"A new host stop site means a guest can now be refused on a call it may not "+
				"check. Add an entry naming its Go adapter and its WIT function, or an "+
				"exemption with a reason constant. Do not add an empty entry.", site)
		}
	}

	// -- 2. no stale entries ------------------------------------------------
	declared := map[string]bool{}
	for k := range stopSurfaces {
		declared[k] = true
	}
	for _, site := range sortedStopKeys(declared) {
		if !sites[site] {
			t.Errorf("stopSurfaces names %q, which no longer consults stopBeforeNewWork or returns suspendingAwaitResult.\n\n"+
				"Either the guard was removed from the host -- which is the regression this "+
				"test exists for -- or the method was renamed and this entry was not.", site)
		}
	}

	// -- 3. and 4. each declared surface actually carries the check ---------
	for _, site := range sortedStopKeys(sites) {
		s, ok := stopSurfaces[site]
		if !ok {
			continue // already reported above
		}

		if len(s.adapters) == 0 {
			if s.adapterWhy == "" {
				t.Errorf("stopSurfaces[%q] names no Go adapter and gives no reason.\n\n"+
					"An empty list with no reason is indistinguishable from an entry "+
					"somebody has not finished.", site)
			}
		} else if s.adapterWhy != "" {
			t.Errorf("stopSurfaces[%q] names adapters %v AND carries the exemption %q.\n\n"+
				"The exemption is stale: the thing it excuses is present.", site, s.adapters, s.adapterWhy)
		}
		for _, a := range s.adapters {
			if !allAdapters[a] {
				t.Errorf("stopSurfaces[%q] names Go adapter %q, which is not in adapterDefs.", site, a)
				continue
			}
			if !wrappedAdapters[a] {
				t.Errorf("the host can refuse %s, but the Go adapter %q does not use "+
					"withSuspendCheck.\n\nA Go guest reads bit 31 through that decoder as an "+
					"ordinary field -- for the durable-call layout that is responseLen=0, "+
					"errCode=0: an empty SUCCESSFUL response. The guest then runs on and does "+
					"the work the segment exists to prevent. This is §3.83's defect, and #672 "+
					"measured that it presents as defers_run=0 with a suspension that looks "+
					"correct from outside.", site, a)
			}
		}

		if len(s.py) > 0 {
			allScalar := len(s.wit) > 0
			for _, w := range s.wit {
				if !scalarWit[w] {
					allScalar = false
				}
			}
			if !allScalar {
				t.Errorf("stopSurfaces[%q] names Python methods %v, but its WIT functions do "+
					"not all return scalars.\n\n`py` is the substitute for the result<...> "+
					"guarantee and means nothing where that guarantee holds. An entry carrying "+
					"both was probably copied from one that needed it.", site, s.py)
			}
		}

		if len(s.wit) == 0 {
			if s.witWhy == "" {
				t.Errorf("stopSurfaces[%q] names no WIT function and gives no reason.", site)
			}
		} else if s.witWhy != "" {
			t.Errorf("stopSurfaces[%q] names WIT functions %v AND carries the exemption %q.\n\n"+
				"The exemption is stale: the thing it excuses is present.",
				site, s.wit, s.witWhy)
		}
		for _, w := range s.wit {
			if !allWit[w] {
				t.Errorf("stopSurfaces[%q] names WIT function %q, which is not in cleat.wit.", site, w)
				continue
			}
			switch {
			case outcomeWit[w]:
				// A stop is a case of the return type. Nothing further to check:
				// the guest cannot receive it as anything else.
			case scalarWit[w]:
				// Expressible but missable, so the Python surface is required.
				// This is the branch §3.113 argued for and left unwritten.
				if len(s.py) == 0 {
					t.Errorf("the host can refuse %s, and WIT function %q returns a scalar "+
						"rather than result<string, call-failure>.\n\nThat is allowed -- bit 31 "+
						"fits -- but it gives up the guarantee the result type provided, so the "+
						"entry must name the Python SDK methods that test the sentinel. Add `py`.",
						site, w)
					continue
				}
				for _, meth := range s.py {
					if !pyChecks[meth] {
						t.Errorf("the host can refuse %s through the scalar-returning WIT "+
							"function %q, but the Python method %q does not reach "+
							"_raise_if_stopped.\n\nA component guest decodes the word's fields "+
							"and bit 31 reads as an ordinary value -- for the lock layout that is "+
							"errCode=0, acquired=false, an unremarkable \"someone else holds it\". "+
							"The workflow takes that branch and runs on. §3.202 is the same defect "+
							"on await_signals.", site, w, meth)
					}
				}
			default:
				t.Errorf("the host can refuse %s, but WIT function %q returns neither "+
					"result<string, call-failure> nor a 64-bit scalar.\n\nA component guest has "+
					"no case in which to receive the refusal and no free bit to carry it, so it "+
					"arrives as a value the service could also have produced -- the "+
					"forgeable-sentinel problem §3.83 and §3.110 both exist to remove.", site, w)
			}
		}
	}

	// -- 5. and 6. the reverse directions ----------------------------------
	//
	// Both are needed. A guard on a call the host never refuses is not free:
	// bit 31 is REACHABLE in one layout (packSleepResult, measured by
	// TestStopSentinelBitsAcrossEveryLayout), so a stray check there would read
	// an ordinary result as a stop. The forward direction cannot see that.
	declaredAdapters, declaredWit := map[string]bool{}, map[string]bool{}
	for _, s := range stopSurfaces {
		for _, a := range s.adapters {
			declaredAdapters[a] = true
		}
		for _, w := range s.wit {
			declaredWit[w] = true
		}
	}
	for _, a := range sortedStopKeys(wrappedAdapters) {
		if !declaredAdapters[a] {
			t.Errorf("Go adapter %q uses withSuspendCheck but no host stop site declares it.\n\n"+
				"Either a host guard was removed and this decoder now tests a bit the host "+
				"never sets, or the adapter is guarding a call that must NOT be guarded -- "+
				"see javaCallsThatMustNotCheck for the layout where bit 31 is reachable.", a)
		}
	}
	for _, msg := range outcomeWitExemptionErrors(outcomeWit, declaredWit, neverStopSpecs(t), outcomeWitNotAStopSite) {
		t.Error(msg)
	}

	t.Logf("stop surfaces in agreement: %d host sites, %d guarded Go adapters, %d WIT "+
		"call-outcome functions", len(sites), len(wrappedAdapters), len(outcomeWit))
}

// exemptReason for an outcome WIT function that is not a stop site: the type carries failures only.
const reasonCallFailureCarriesFailuresOnly exemptReason = "call-failure-carries-failures-only"

// exemptReason for the three child awaits (cleat#5185): never refused, so never a bit-31 stop site, but they DO answer `err(suspended)`, through
// their own packed word (packAwaitChildResultSuspend, 1<<62, ABI.md 2.22) and decodeChildAwaitOutcome. Not reasonCallFailureCarriesFailuresOnly,
// which would be false for them.
const reasonSuspendsOnItsOwnWord exemptReason = "suspends-on-its-own-word"

// notAStopSite is one exemption from the "a call-failure function must be a declared stop site" rule: the WIT function, the step spec that
// backs it, and why the host never makes it the `suspended` case.
type notAStopSite struct {
	spec string // the stepSpec variable in engine/, which neverStopSpecs must still list
	why  exemptReason
}

// outcomeWitNotAStopSite is the closed list of WIT functions typed result<..., call-failure> that the host can never make a bit-31 STOP SITE
// (the refusal and the stop sentinel callSuspendSentinel that stopSurfaces declares). The type is there for FAILURES: the call's packed word
// carries an errCode that a bare string discarded (cleat#5177). Two reasons are recorded, and they are not the same claim:
// reasonCallFailureCarriesFailuresOnly says the call can never answer `suspended` at all, and reasonSuspendsOnItsOwnWord says it DOES, but from
// its own word and not the stop sentinel (the three child awaits).
//
//   - durable-list-crons: listCronsStep is `Refuse: neverRefuse` and cannot answer the stop sentinel after a suspension either
//     (engine/schedules.go), so it is not a host stop site and no stopSurfaces entry can honestly name it. It is typed result<string,
//     call-failure> so a store failure is an err(failed) and not a successful string holding the message.
//   - durable-await-child, durable-await-all-children, durable-await-any-child: their specs are `Refuse: neverRefuse` and call none of
//     suspendingAwaitResult / callSuspendSentinel / awaitSuspendOrPark, so no stopSurfaces entry can honestly name them. A pending child is
//     `err(suspended)` from packAwaitChildResultSuspend (decodeChildAwaitOutcome), in every context (cleat#5185).
//
// A row is held to what it says by outcomeWitExemptionErrors: it goes stale the moment its spec can refuse or answer the stop.
var outcomeWitNotAStopSite = map[string]notAStopSite{
	"durable-list-crons": {spec: "listCronsStep", why: reasonCallFailureCarriesFailuresOnly},

	"durable-await-child":        {spec: "awaitChildStep", why: reasonSuspendsOnItsOwnWord},
	"durable-await-all-children": {spec: "awaitAllChildrenStep", why: reasonSuspendsOnItsOwnWord},
	"durable-await-any-child":    {spec: "awaitAnyChildStep", why: reasonSuspendsOnItsOwnWord},
}

// outcomeWitExemptionErrors is direction 6 of TestTheThreeStopSurfacesAgree over values already read, so each rule can be handed a
// known positive. It reports:
//
//	(a) an outcome function that is neither declared by a stop site nor exempt;
//	(b) an exemption whose spec is not in neverStop: the spec became refusable or able to answer the stop, so the call IS a stop site and
//	    must be declared in stopSurfaces instead;
//	(c) an exemption whose WIT function is no longer an outcome function;
//	(d) an exemption whose WIT function is also declared by a stop site, which makes the exemption a second, contradictory answer.
func outcomeWitExemptionErrors(outcome, declared map[string]bool, neverStop map[string]bool, rows map[string]notAStopSite) []string {
	var errs []string
	for _, w := range sortedStopKeys(outcome) {
		if _, exempt := rows[w]; !declared[w] && !exempt {
			errs = append(errs, fmt.Sprintf("WIT function %q returns result<..., call-failure> but no host stop "+
				"site declares it.\n\nThe type promises a refusal the host cannot produce. If the host never refuses "+
				"this call (its spec is `Refuse: neverRefuse` and cannot answer the stop), add a row to outcomeWitNotAStopSite "+
				"instead.", w))
		}
	}
	names := make([]string, 0, len(rows))
	for w := range rows {
		names = append(names, w)
	}
	sort.Strings(names)
	for _, w := range names {
		row := rows[w]
		if !neverStop[row.spec] {
			errs = append(errs, fmt.Sprintf("outcomeWitNotAStopSite[%q] says %s is never a stop site, but it is not in neverStopSpecs: "+
				"the spec can now refuse or answer a guest with the stop, so %q IS a stop site.\n\nDeclare it in stopSurfaces "+
				"and delete this row; the row is stale.", w, row.spec, w))
		}
		if !outcome[w] {
			errs = append(errs, fmt.Sprintf("outcomeWitNotAStopSite[%q] exempts a function that is no longer typed result<..., call-failure>; "+
				"delete the row.", w))
		}
		if declared[w] {
			errs = append(errs, fmt.Sprintf("outcomeWitNotAStopSite[%q] exempts a function that stopSurfaces also declares as a stop site; "+
				"it cannot be both.", w))
		}
	}
	return errs
}

// TestOutcomeWitExemptionsRefuseAStaleRow is the known positive for outcomeWitExemptionErrors: each rule is given a fixture that
// breaks it, and the real tree's row is given none.
func TestOutcomeWitExemptionsRefuseAStaleRow(t *testing.T) {
	outcome := map[string]bool{"a-call": true, "b-call": true}
	rows := map[string]notAStopSite{"b-call": {spec: "bStep", why: reasonCallFailureCarriesFailuresOnly}}
	never := map[string]bool{"bStep": true}
	clean := func() []string {
		return outcomeWitExemptionErrors(outcome, map[string]bool{"a-call": true}, never, rows)
	}
	if got := clean(); len(got) != 0 {
		t.Fatalf("the baseline fixture must be clean, got %v", got)
	}
	for _, c := range []struct {
		name     string
		outcome  map[string]bool
		declared map[string]bool
		never    map[string]bool
		rows     map[string]notAStopSite
		want     string
	}{
		{"(a) undeclared and unexempt", outcome, map[string]bool{}, never, rows, `"a-call" returns result<..., call-failure> but no host stop site declares it`},
		{"(b) spec no longer never-stop", outcome, map[string]bool{"a-call": true}, map[string]bool{}, rows, "it is not in neverStopSpecs"},
		{"(c) not an outcome function", map[string]bool{"a-call": true}, map[string]bool{"a-call": true}, never, rows, "no longer typed result"},
		{"(d) also declared", outcome, map[string]bool{"a-call": true, "b-call": true}, never, rows, "also declares as a stop site"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := strings.Join(outcomeWitExemptionErrors(c.outcome, c.declared, c.never, c.rows), "\n")
			if !strings.Contains(got, c.want) {
				t.Errorf("errors %q do not contain %q", got, c.want)
			}
		})
	}
	// The real tree: every row the map holds is backed, so the rule reports nothing against it.
	outcomeWit, _, _ := witCallOutcomeFuncs(t)
	declared := map[string]bool{}
	for _, s := range stopSurfaces {
		for _, w := range s.wit {
			declared[w] = true
		}
	}
	if got := outcomeWitExemptionErrors(outcomeWit, declared, neverStopSpecs(t), outcomeWitNotAStopSite); len(got) != 0 {
		t.Errorf("the real tree's exemptions report %v", got)
	}
	wantRows := []string{"durable-list-crons", "durable-await-child", "durable-await-all-children", "durable-await-any-child"}
	if len(outcomeWitNotAStopSite) != len(wantRows) {
		t.Errorf("the real tree has %d exemption rows, want exactly %v", len(outcomeWitNotAStopSite), wantRows)
	}
	for _, w := range wantRows {
		if _, ok := outcomeWitNotAStopSite[w]; !ok || !outcomeWit[w] {
			t.Errorf("want an exemption row for %s and it typed result<..., call-failure>: row=%v outcome=%v", w, ok, outcomeWit[w])
		}
	}
}

// TestEveryResultReturningWitFunctionCanActuallyCarryTheStop closes a gap the
// three-way guard above cannot see.
//
// TestTheThreeStopSurfacesAgree checks the WIT *declaration*. It does not check
// the dispatcher that implements it, and those are different things: a function
// can be declared `result<string, call-failure>` while its dispatcher calls
// setResultString, which lifts the payload and throws the packed word's error
// and sentinel bits away. The declaration then promises a refusal the host
// cannot deliver.
//
// Measured 2026-09-04 while adding §3.300: reverting dispatchSideEffect to
// setResultString with the WIT left as result<...> failed NOTHING in the engine
// suite. The mismatch surfaces only when a real component guest makes that call,
// which no unit test does.
//
// Two hops, both parsed rather than declared, because both are already written
// down: the interface tables in component_callbacks.go map a WIT name to a
// cbType, and the switch in component_cgo.go maps a cbType to its dispatcher.
func TestEveryResultReturningWitFunctionCanActuallyCarryTheStop(t *testing.T) {
	outcomeWit, _, _ := witCallOutcomeFuncs(t)
	callbacks := repoFile(t, "engine/component_callbacks.go")
	cgo := repoFile(t, "engine/component_cgo.go")

	witToCb := map[string]string{}
	for _, m := range regexp.MustCompile(`"([a-z0-9-]+)":\s*(cbType\w+),`).FindAllStringSubmatch(callbacks, -1) {
		witToCb[m[1]] = m[2]
	}
	cbToDispatch := map[string]string{}
	for _, m := range regexp.MustCompile(`case (cbType\w+):\s*\n\s*return entry\.backend\.(dispatch\w+)\(`).FindAllStringSubmatch(cgo, -1) {
		cbToDispatch[m[1]] = m[2]
	}

	// Vacuity, per thing: a scan that matched nothing would pass every case.
	if len(witToCb) < 30 || witToCb["durable-call"] == "" {
		t.Fatalf("wit->cbType scan found %d entries, durable-call=%q; it is reading the "+
			"wrong thing", len(witToCb), witToCb["durable-call"])
	}
	if len(cbToDispatch) < 30 || cbToDispatch["cbTypeDurableCallString"] == "" {
		t.Fatalf("cbType->dispatch scan found %d entries, cbTypeDurableCallString=%q; it is "+
			"reading the wrong thing", len(cbToDispatch), cbToDispatch["cbTypeDurableCallString"])
	}

	for _, w := range sortedStopKeys(outcomeWit) {
		cb, ok := witToCb[w]
		if !ok {
			t.Errorf("WIT function %q returns result<string, call-failure> but no interface "+
				"table in component_callbacks.go maps it to a cbType, so no dispatcher serves "+
				"it and a component guest calling it reaches nothing.", w)
			continue
		}
		fn, ok := cbToDispatch[cb]
		if !ok {
			t.Errorf("WIT function %q maps to %s, which the switch in component_cgo.go does "+
				"not dispatch.", w, cb)
			continue
		}
		body := funcBody(t, cgo+callbacks, fn)
		if strings.Contains(body, "setResultString(") {
			t.Errorf("%s serves %q, which is declared result<string, call-failure>, but it "+
				"calls setResultString.\n\nThat lifts the payload and discards the packed "+
				"word's error and sentinel bits, so the refusal the signature promises can "+
				"never arrive. Use setResultCallOutcome(decodeCallOutcome(...)), which tests "+
				"the sentinel by mask before reading any field.", fn, w)
		}
		if !strings.Contains(body, "setResultCallOutcome(") {
			t.Errorf("%s serves %q, declared result<string, call-failure>, but never calls "+
				"setResultCallOutcome, so it cannot produce the err case at all.", fn, w)
		}
	}
}

// funcBody returns the source of a Go function from its declaration to the
// closing brace at column 0. Fails rather than returning "" when absent: a
// lookup that finds nothing would make every assertion above pass vacuously.
func funcBody(t *testing.T, src, name string) string {
	t.Helper()
	re := regexp.MustCompile(`(?m)^func \([a-z]+ \*wasmtimeBackend\) ` + regexp.QuoteMeta(name) + `\(`)
	loc := re.FindStringIndex(src)
	if loc == nil {
		t.Fatalf("no func %s in the component sources", name)
	}
	rest := src[loc[0]:]
	if end := regexp.MustCompile(`(?m)^\}`).FindStringIndex(rest); end != nil {
		return rest[:end[1]]
	}
	return rest
}

// callsInCode is what lets the scan above tell a call from prose, so it gets its
// own known-positives: a scan helper that cannot be shown to refuse a comment or
// a string is the defect it replaced.
func TestCallsInCodeSeesACallAndNotAnythingElse(t *testing.T) {
	for _, c := range []struct {
		name string
		src  string
		want bool
	}{
		{"a real call", "func f() int64 { return s.suspendingAwaitResult() }", true},
		{"a call with whitespace before the paren", "x := suspendingAwaitResult ( )", true},
		{"only a line comment", "// return s.suspendingAwaitResult(): a suspending await", false},
		{"only a block comment", "/* s.suspendingAwaitResult() */", false},
		{"only a string literal", `msg := "call suspendingAwaitResult() here"`, false},
		{"a different name", "return s.suspendingAwaitResultX()", false},
		{"the name without a call", "f := s.suspendingAwaitResult", false},
		{"a call with arguments is not this call", "s.suspendingAwaitResult(1)", false},
		{"a comment AND a real call", "// suspendingAwaitResult()\nreturn s.suspendingAwaitResult()", true},
		{"a source that ends mid-token", `return s.suspendingAwaitResult() + "unterminated`, true},
	} {
		if got := callsInCode(c.src, "suspendingAwaitResult"); got != c.want {
			t.Errorf("%s: callsInCode = %v, want %v\n  src: %s", c.name, got, c.want, c.src)
		}
	}
}
