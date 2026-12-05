//go:build cgo

package engine

// cleat#4539, the Python SDK's half. What this measures: when a Python guest built with this SDK handles an update that arrives while it waits in
// HostCalls.wait_for_event, on the engine's real wasmtime backend, on the part-1 virtual-clock driver (READ: an_update_during_a_wait_for_event_waits_for_the_wait_test.go
// header; no real worker, no real store). The driver is shared with the Go and Rust halves: this file passes its own entry point.
//
// It exists because every other Python measurement of this feature fakes something. python-sdk/tests/test_wait_for_event.py fakes the binding, so it
// cannot see decodeCallOutcome or the host's packing at all; engine/component_wait_for_event_dispatch_test.go drives a hand-built packed word. Neither
// runs a real Python component, so "a Python workflow that waits is interrupted at its own wake" was UNMEASURED until this file -- and the Rust half
// (engine/rust_wait_for_event_update_wake_test.go) had four real-guest tests beside it.
//
// NOT measured here: check F, an update pending when a slice EXPIRES or already pending when the wait starts. The driver's update rows all land inside a
// slice, so every interruption below is check I's. check_f_interrupts_a_wait_for_event_end_to_end_test.go covers F for the Go fixture.
// NO EXTERNAL-DISPATCH TEST: the Rust half's T4 drives a mode in which the SDK leaves dispatch to a plugin, and the Python SDK has no equivalent switch
// (READ: python-sdk/cleat_sdk/host_calls.py has only the reentrancy guard _dispatching_updates), so there is no Python mode to measure.
// UNMEASURED: a Python guest built before this change (none is in the tree; READ: `git ls-files '*.wasm'` lists no Python module). The old-import guarantee
// rests on part 1's TestAGuestThatLinksOnlyTheOldImportIsNeverHandedTheOutcome. Every test name starts with TestPython: Cross-Language E2E selects the
// Python tests by that prefix, and tiers.yaml excludes them from the tier-1 gate where componentize-py is not installed.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

const pythonUwfeEntry = "update_during_wait_for_event"

// pythonUwfeSetup builds python-sdk/examples/update_during_wait_for_event_workflow.py (skips where componentize-py is absent: see newPythonWasmTestHelper)
// and returns the module and a resident backend.
func pythonUwfeSetup(t *testing.T) ([]byte, *Runtime, *wasmtimeBackend) {
	t.Helper()
	py := newPythonWasmTestHelper(t)
	if !py.toolsAvailable() {
		if toolchainRequired("python") {
			t.Fatalf("Python WASM prerequisites not met, but %s declares python: %s", requireToolchainEnv, py.missingTools())
		}
		t.Skip("Python WASM prerequisites not met: " + py.missingTools())
	}
	b, err := os.ReadFile(py.compileWorkflow(t, "update_during_wait_for_event_workflow.py", pythonUwfeEntry))
	if err != nil {
		t.Fatalf("read Python WASM: %v", err)
	}
	if lang := wasm.DetectLanguage(b); lang != "python" {
		t.Fatalf("the built module declares language %q, not \"python\"; this test would be measuring another code path than the one it names", lang)
	}
	rt, wt := newResidentBackend(t, 30*time.Second)
	return b, rt, wt
}

// pythonUwfeResult decodes the guest's result object. The entry returns a JSON document as a string, which the component path hands back JSON-quoted.
func pythonUwfeResult(t *testing.T, res string) (n int64, failed bool, event, errText string) {
	t.Helper()
	var r struct {
		N      int64  `json:"n"`
		Failed bool   `json:"failed"`
		Event  string `json:"event"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal([]byte(unwrapPythonResult(t, res)), &r); err != nil {
		t.Fatalf("the guest's result %q is not the object update_during_wait_for_event returns: %v", res, err)
	}
	return r.N, r.Failed, r.Event, r.Error
}

// T0: pinned by this test. The update is handled at the wake that follows it, not when the wait returns, and the wait still ends at its original deadline.
func TestPythonAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake(t *testing.T) {
	pyWasm, rt, wt := pythonUwfeSetup(t)
	rows := []struct {
		name     string
		schedule []uwfeEvent
	}{
		{"a-event", []uwfeEvent{{2000, uwfeKindUpdate}, {4000, uwfeKindEvent}}},
		{"a-timeout", []uwfeEvent{{2000, uwfeKindUpdate}}},
		{"b", []uwfeEvent{{50000, uwfeKindUpdate}}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			m := uwfeScenarioEntry(t, pyWasm, rt, wt, pythonUwfeEntry, "", r.schedule, uwfeInterruptedUpdateWake)
			uwfeReport(t, r.name, m)
			if m.handledAtMs != m.createdAtMs {
				t.Errorf("the update created at +%dms was handled at +%dms: it must be handled at the wake that follows its creation (cleat#4539). Rows %s", m.createdAtMs, m.handledAtMs, uwfeRowTypes(m.hist))
			}
			if m.handledAtMs >= m.waitReturnedAtMs {
				t.Errorf("handled at +%dms, the wait returned at +%dms: the update must be handled while the wait is still going. Rows %s", m.handledAtMs, m.waitReturnedAtMs, uwfeRowTypes(m.hist))
			}
			n := 0
			for _, e := range evTypesOf(m.hist) {
				if e == EventTypeUpdateReceived {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d update_received row(s), want exactly 1; rows %s", n, uwfeRowTypes(m.hist))
			}
			uwfeCheckInterruption(t, m)
			count, failed, event, errText := pythonUwfeResult(t, m.result)
			if count != 1 {
				t.Errorf("the guest's result is %q, want the update applied once (n=1)", m.result)
			}
			if r.name == "a-event" && (failed || !strings.Contains(event, `{`)) {
				t.Errorf("the guest's result is %q, want a claimed event", m.result)
			}
			if r.name != "a-event" && !failed {
				t.Errorf("the guest's result is %q, want the wait to have timed out (failed:true)", m.result)
			}
			if r.name != "a-event" {
				// The wait ends at its ORIGINAL deadline (m.budgetMs on the virtual clock), not at a restarted one.
				if d := m.waitReturnedAtMs - m.budgetMs; d < 0 || d > m.maxEps+uwfeInSliceMargin {
					t.Errorf("the wait returned at +%dms, the original deadline is +%dms (off by %dms). Rows %s", m.waitReturnedAtMs, m.budgetMs, d, uwfeRowTypes(m.hist))
				}
				// The wait TIMED OUT, so the failure the guest reports must be the host's, not a swallowed outcome or a resume error.
				if !strings.Contains(errText, "no event for claimplug/claim") {
					t.Errorf("the guest's error is %q, want the host's timeout for claimplug/claim", errText)
				}
			}
			if len(m.wakes) == 0 || !m.wakes[len(m.wakes)-1].Done {
				t.Errorf("the guest did not complete; wakes %d", len(m.wakes))
			}
		})
	}
}

// pythonUwfeSecondUpdateWake is the wake of an update after the first. It is the Rust half's rustUwfeSecondUpdateWake (rust_wait_for_event_update_wake_test.go),
// written out here rather than shared: the two halves keep their expectations beside their guests.
func pythonUwfeSecondUpdateWake(w uwfeWake) string {
	want := []EventType{EventTypeUpdateReceived, EventTypeUpdateCompleted, EventTypePluginCall, EventTypeAwaitSignals}
	if fmt.Sprint(w.Rows) != fmt.Sprint(want) || w.Claims != 1 || w.Resolved < 1 || w.Done {
		return fmt.Sprintf("want %v appended, 1 claim call, at least 1 promise resolved, still suspended", want)
	}
	return ""
}

// T1: pinned by this test. Two interruptions in one wait: each update is handled at its own wake, each resumed call carries D and K, and the wait ends at the
// original deadline. The two updates are at +2000 (slice 1) and +20000 (the slice that runs 18000-42000 on the virtual clock).
func TestPythonAWaitForEventInterruptedTwiceStillEndsAtItsOriginalDeadline(t *testing.T) {
	pyWasm, rt, wt := pythonUwfeSetup(t)
	calls := 0
	expect := func(w uwfeWake) string {
		calls++
		if calls == 1 {
			return uwfeInterruptedUpdateWake(w)
		}
		return pythonUwfeSecondUpdateWake(w)
	}
	m := uwfeScenarioEntry(t, pyWasm, rt, wt, pythonUwfeEntry, "", []uwfeEvent{{2000, uwfeKindUpdate}, {20000, uwfeKindUpdate}}, expect)
	uwfeReport(t, "twice", m)
	received := 0
	for i, r := range m.hist {
		if r.EventType != EventTypeUpdateReceived {
			continue
		}
		received++
		if i == 0 || m.hist[i-1].EventType != EventTypeAwaitSignals {
			t.Fatalf("update_received at row %d is not preceded by an await_signals; rows %s", i, uwfeRowTypes(m.hist))
		}
		if !r.UpdateInterruptsWait {
			t.Errorf("the update_received row %d is not marked UpdateInterruptsWait; rows %s", i, uwfeRowTypes(m.hist))
		}
		if i+3 >= len(m.hist) || m.hist[i+3].EventType != EventTypeAwaitSignals {
			t.Fatalf("update_received at row %d is not followed by [update_completed plugin_call await_signals]; rows %s", i, uwfeRowTypes(m.hist))
		}
		// The resumed await takes the interrupted slice's own deadline.
		sliceEnd := m.virt[i-1] + m.hist[i-1].TimeoutMs
		want := sliceEnd - m.virt[i+3]
		if d := m.hist[i+3].TimeoutMs - want; d > m.maxEps+5 || d < -(m.maxEps+5) {
			t.Errorf("the resumed await at row %d has TimeoutMs %d, want the interrupted slice's remainder %d", i+3, m.hist[i+3].TimeoutMs, want)
		}
	}
	if received != 2 {
		t.Errorf("%d update_received row(s), want 2; rows %s", received, uwfeRowTypes(m.hist))
	}
	if d := m.waitReturnedAtMs - m.budgetMs; d < 0 || d > m.maxEps+uwfeInSliceMargin {
		t.Errorf("the wait returned at +%dms, the original deadline is +%dms (off by %dms). Rows %s", m.waitReturnedAtMs, m.budgetMs, d, uwfeRowTypes(m.hist))
	}
	n, failed, _, _ := pythonUwfeResult(t, m.result)
	if n != 2 || !failed {
		t.Errorf("the guest's result is %q, want both updates applied (n=2) and the wait timed out (failed:true)", m.result)
	}
}
