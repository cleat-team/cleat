package engine

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The Rust half of the defer-segment stop sentinel, held from this side for the
// same reason as the Java and AssemblyScript versions: nothing in either
// language can see the other.
//
// Rust is the strongest of the three. Go panics and Java throws; AssemblyScript
// can only set a flag (§3.106); Rust returns Err(CallError::Suspended) through
// suspend(), which also sets the #[cleat_entry] backstop -- so even the host
// calls that return (String, Option<String>) rather than Result end the segment
// when a workflow body discards the error half. §3.87 (#643) is what made that
// shape possible: before it, suspension was a panic on a target with no
// unwinding.

const rustMemorySrc = "../crates/cleat-sdk/src/memory.rs"
const rustHostCallsSrc = "../crates/cleat-sdk/src/host_calls.rs"

func readRustSDK(t *testing.T, path string) string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v\n\n"+
			"These tests hold the Rust SDK to the engine's stop sentinel by reading its "+
			"source. If the SDK moved, re-point them -- do not delete them, because the two "+
			"copies have nothing else holding them together.", path, err)
	}
	return string(src)
}

func TestTheRustSDKAgreesOnTheStopBit(t *testing.T) {
	src := readRustSDK(t, rustMemorySrc)

	re := regexp.MustCompile(`(?m)^\s*pub const SUSPEND_STOP_BIT: i64 = 1 << (\d+);`)
	m := re.FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("no `pub const SUSPEND_STOP_BIT: i64 = 1 << N;` in %s.\n\n"+
			"A regex that matches nothing passes vacuously, so this is a failure rather "+
			"than a skip. Either the constant was renamed -- re-point this test -- or the "+
			"SDK stopped decoding the stop sentinel, in which case 'rust' must not be added "+
			"to deferSegmentLanguages.", rustMemorySrc)
	}

	wantShift := -1
	for i := 0; i < 64; i++ {
		if callSuspendSentinel == int64(1)<<uint(i) {
			wantShift = i
			break
		}
	}
	if wantShift < 0 {
		t.Fatal("callSuspendSentinel is no longer a single bit; this test compares shifts " +
			"and needs rewriting alongside whatever replaced it")
	}
	if got := m[1]; got != strconv.Itoa(wantShift) {
		t.Errorf("the Rust SDK's SUSPEND_STOP_BIT is bit %s, the engine's callSuspendSentinel "+
			"is bit %d", got, wantShift)
	}
}

// rustCallsTheHostCanRefuse are the Rust SDK functions whose host import calls
// stopBeforeNewWork(), so the host can set bit 31 on their result.
//
// Same rule and same reason for being a list rather than "every host call" as
// the Java and AssemblyScript versions: bit 31 is REACHABLE in packSleepResult,
// so a guard on the sleep path would be a defect.
var rustCallsTheHostCanRefuse = []sdkRefusableCall{
	// The plain call goes through step, so its refusal is the dispatcher's and the host method is the site (cleat#4152, G3).
	{"cleat_call", "DurableCall"},
	// The host retry loop (cleat#5198): the _json form is the binding, and the serde form and cleat_call_with_retry delegate to it, so this is the one Rust site. Java lists its pair the same way.
	{"cleat_call_with_host_retry_json", "DurableCallWithRetry"},
	{"cleat_call_with_host_retry_json", "freshCallWithRetry"},
	// cleat_defer joined in cleat#5253: a registration after a suspension (a continue-as-new, cleat#4285) is refused, and read as error code 0 the stop word is an empty, successful id.
	{"cleat_defer", "DurableDefer"},
	// side_effect_recorded joined in cleat#4113: a fresh lookup in a stopped workflow is refused so the function never runs.
	{"side_effect_recorded", "SideEffectRecorded"},
	// delete_cron joined in cleat#4083, with the stop_requested guard in
	// host_calls.rs. The simple layout reads a stop as error code 0, which is a
	// successful delete.
	{"delete_cron", "DeleteCron"},
	// schedule_cron joined here when the exemption that said it did not exist was found false (cleat#5197 review): the binding is in host_calls.rs and tests the stop bit.
	{"schedule_cron", "ScheduleCron"},
	// continue_as_new and continue_as_new_versioned joined in cleat#4159, with the stop_requested guards in host_calls.rs. The simple layout
	// reads a stop as error code 0, a success, so the continuation went on and the defer segment's cleanup was consumed.
	{"continue_as_new", "ContinueAsNew"},
	{"continue_as_new_versioned", "ContinueAsNewWithVersion"},
	// create_promise and set_scope joined in the cleat#4079 audit, with the
	// stop_requested guards in host_calls.rs. Both layouts read a refusal as
	// error code 0, a success.
	{"create_promise", "CreatePromise"},
	{"set_scope", "SetScope"}, // goes through step; see the Java list
	// resolve_promise and reject_promise joined in cleat#4079: a defer segment's body must not settle a promise another run may
	// be waiting on. The simple layout reads a stop as error code 0, which is a successful settlement.
	{"resolve_promise", "ResolvePromise"},
	{"reject_promise", "RejectPromise"},
	// The heartbeat call goes through step, so its refusal is the dispatcher's and the host method is the site (cleat#4152, G3).
	{"cleat_call_heartbeat", "DurableCallWithHeartbeat"},
	{"child_workflow", "childWorkflowWithVersion"},
	{"child_workflow_with_options", "childWorkflowWithVersion"},
	// plugin_call goes through step, so its refusal is the dispatcher's and the host method is the site (cleat#4152, G3).
	{"plugin_call", "PluginCall"},
	{"plugin_call_streaming", "PluginCallStreaming"},
	{"await_signals_ms", "durableAwaitSignals"},
	// AwaitPromise is a stop site through suspendingAwaitResult rather than
	// stopBeforeNewWork (cleat#3383): a fresh await that has to wait answers with
	// the sentinel, and bit 31 lands inside this layout's timed-out field.
	{"await_promise_ms", "AwaitPromise"},
	// wait_for_event_ms, not wait_for_event: the latter delegates, so the stop
	// guard lives in the _ms form -- the same shape as await_signals_ms above.
	{"wait_for_event_ms", "waitForEventLoop"},           // the old-import path, kept for a guest whose updates this SDK does not dispatch (cleat#4539; READ: crates/cleat-sdk/src/updates.rs dispatch_is_inert)
	{"wait_for_event_resumable_ms", "waitForEventLoop"}, // the one call of cleat_wait_for_event_resumable; wait_for_event_ms's loop calls it (cleat#4539)
	{"acquire_lock_ms", "AcquireLock"},
	{"poll_update", "DurablePollUpdate"},
	{"complete_update", "DurableCompleteUpdate"},
	{"signal_workflow", "SignalWorkflow"},
	{"cleat_send", "DurableSend"},
	{"schedule_invoke_ms", "DurableScheduleInvoke"},
	// send_signal_and_wait_ms was here until 2026-09-06. It is no longer a
	// host call: IMPROVEMENT-PLAN 3.220 made it a composite over
	// create_promise + signal_workflow + await_promise, so there is no
	// import of its own for the host to refuse.
	//
	// Removing it does NOT weaken this guard, and that was checked rather
	// than assumed. Of the three callees, only SignalWorkflow called
	// stopBeforeNewWork; AwaitPromise joined it as a stop site in cleat#3383,
	// through suspendingAwaitResult, and is listed above as await_promise_ms.
	// CreatePromise and ResolvePromise still refuse nothing, which is why they
	// were never on this list. So every refusable call the composite makes is
	// covered, by the entry that owns it.
	//
	//	for f in CreatePromise AwaitPromise ResolvePromise SignalWorkflow; do
	//	  awk "/func \(s \*execSession\) $f\(/,/^}$/" engine/promises.go \
	//	    engine/signaller.go | grep -c stopBeforeNewWork; done
	//	# 0 0 0 1
	{"side_effect", "SideEffect"},
	{"cleat_fetch", "Fetch"},
	// Both detached entry points name the UNEXPORTED runDetached, which is
	// where stopBeforeNewWork is consulted; RunDetached and StartDetached are
	// thin wrappers over it and consult nothing themselves (cleat#1154).
	// TestEverySDKCoversEveryHostStopSite checks that the name in this column
	// really is a host stop site, and it caught both of these named wrong.
	{"run_detached", "runDetached"},
	{"start_detached", "runDetached"},
}

var rustCallsThatMustNotCheck = map[string]string{
	"cleat_sleep_ms": "packSleepResult is the one layout in which bit 31 is REACHABLE -- " +
		"TestStopSentinelBitsAcrossEveryLayout measures it as reachable=ff0000fffffffc00 -- " +
		"so a guard here would read an ordinary sleep result as a stop. It is also the one " +
		"call that does not need a sentinel: it already returns Err(suspend()) from its own " +
		"status byte.",
}

// rustFnBody returns the source of the named function, from its declaration to
// the start of the next one at the same indentation.
func rustFnBody(t *testing.T, src, fn string) string {
	t.Helper()
	decl := regexp.MustCompile(`(?m)^    pub fn ` + regexp.QuoteMeta(fn) + `\b`)
	loc := decl.FindStringIndex(src)
	if loc == nil {
		t.Fatalf("no `    pub fn %s` in %s.\n\n"+
			"A lookup that finds nothing passes vacuously. Either the function was renamed "+
			"-- update rustCallsTheHostCanRefuse -- or it was deleted, in which case check "+
			"whether the host call it made went with it.", fn, rustHostCallsSrc)
	}
	rest := src[loc[1]:]
	if next := regexp.MustCompile(`(?m)^    pub fn `).FindStringIndex(rest); next != nil {
		return rest[:next[0]]
	}
	return rest
}

func TestEveryRustCallTheHostCanRefuseChecksTheStopBit(t *testing.T) {
	src := readRustSDK(t, rustHostCallsSrc)

	// The identifier is CAPTURED, not assumed to be named `result`.
	// AssemblyScript's sideEffect takes a parameter called `result`, so its
	// local is `hostResult`; a fixed name reported that guarded method as
	// unguarded. The worse direction is the silent one: a method that guarded
	// one word while decoding another would have PASSED. Requiring the same
	// identifier in both closes it.
	guard := regexp.MustCompile(`stop_requested\((\w+)\)`)
	decode := regexp.MustCompile(`memory::decode_\w+\((\w+)\)`)

	for _, c := range rustCallsTheHostCanRefuse {
		fn := c.sdk
		body := rustFnBody(t, src, fn)
		gi := guard.FindStringSubmatchIndex(body)
		if gi == nil {
			t.Errorf("%s never calls stop_requested, so the host can refuse this call and the "+
				"guest will decode the refusal as an ordinary result", fn)
			continue
		}
		guarded := body[gi[2]:gi[3]]
		di := decode.FindStringSubmatchIndex(body)
		if di != nil {
			decoded := body[di[2]:di[3]]
			if decoded != guarded {
				t.Errorf("%s guards %q but decodes %q. The guard has to test the WORD THE\nDECODER READS; testing a different local passes this check and lets the refusal\nthrough untouched.", fn, guarded, decoded)
			}
			if di[0] < gi[0] {
				t.Errorf("%s decodes a field before calling stop_requested. Order is the contract: "+
					"in the await-signals layout bit 31 lands inside the timed-out field, so "+
					"decoding first turns a stop into an ordinary timeout and the workflow runs "+
					"on -- doing the new work the defer segment exists to prevent, with nothing "+
					"to see.", fn)
			}
		}
	}
}

func TestTheRustSleepPathDoesNotCheckTheStopBit(t *testing.T) {
	src := readRustSDK(t, rustHostCallsSrc)
	for fn, why := range rustCallsThatMustNotCheck {
		body := rustFnBody(t, src, fn)
		if strings.Contains(body, "stop_requested(") {
			t.Errorf("%s calls stop_requested, and it must not.\n\n%s", fn, why)
		}
	}
}

// stop_requested must go through suspend(), not set CallError::Suspended
// itself. suspend() also marks the #[cleat_entry] backstop, and that backstop
// is the only thing that ends the segment when a workflow body discards the
// error half of a (String, Option<String>) return -- which six of the eight
// guarded functions have.
func TestTheRustStopGoesThroughSuspend(t *testing.T) {
	src := readRustSDK(t, rustHostCallsSrc)
	body := regexp.MustCompile(`(?s)fn stop_requested\(result: i64\) -> bool \{.*?\n\}`).FindString(src)
	if body == "" {
		t.Fatalf("no `fn stop_requested(result: i64) -> bool` in %s", rustHostCallsSrc)
	}
	if !strings.Contains(body, "suspend()") {
		t.Errorf("stop_requested does not call suspend().\n\nIt must: suspend() sets the "+
			"#[cleat_entry] backstop, and six of the eight guarded host calls return "+
			"(String, Option<String>) rather than Result, so a workflow body can discard the "+
			"error and keep going. The backstop is what still ends the segment. Body was:\n\n%s",
			body)
	}
}
