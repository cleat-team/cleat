//go:build cgo

package engine

// cleat#4539, the Rust SDK's half. What this measures: when a Rust guest built with this SDK handles an update that arrives while it waits in `wait_for_event`, on the
// engine's real wasmtime backend, on the part-1 virtual-clock driver (READ: an_update_during_a_wait_for_event_waits_for_the_wait_test.go header; no real worker, no real
// store). The driver is shared with the Go half: this file passes its own entry point and numbers the update ids (uwfeScenarioEntry).
//
// NOT measured here: check F, the engine's part 2 of cleat#4539. Until it lands, an update pending when a slice EXPIRES is still handled when the wait returns (READ:
// engine/wait_for_event_interrupt.go, check I's preconditions).
// UNMEASURED: a guest of this SDK built before this change (none is in the tree; READ: `git ls-files '*.wasm'` lists no Rust module). The old-import guarantee rests on
// part 1's TestAGuestThatLinksOnlyTheOldImportIsNeverHandedTheOutcome. Every test name starts with TestRust: Cross-Language E2E selects the Rust tests by that prefix.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/wasm"
)

const rustUwfeEntry = "update_during_wait_for_event"

// rustUwfeSetup builds examples/rust-workflow (skips where cargo or wasm32-wasip1 is absent: see buildRustWasm) and returns the module and a resident backend.
func rustUwfeSetup(t *testing.T) ([]byte, *Runtime, *wasmtimeBackend) {
	t.Helper()
	b, err := os.ReadFile(buildRustWasm(t))
	if err != nil {
		t.Fatalf("read Rust WASM: %v", err)
	}
	if lang := wasm.DetectLanguage(b); lang != "rust" {
		t.Fatalf("the built module declares language %q, not \"rust\"; this test would be measuring another code path than the one it names", lang)
	}
	rt, wt := newResidentBackend(t, 30*time.Second)
	return b, rt, wt
}

// rustUwfeResult decodes the guest's result object.
func rustUwfeResult(t *testing.T, res string) (n int64, failed bool, errText string) {
	t.Helper()
	var r struct {
		N      int64  `json:"n"`
		Failed bool   `json:"failed"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal([]byte(res), &r); err != nil {
		t.Fatalf("the guest's result %q is not the object update_during_wait_for_event returns: %v", res, err)
	}
	return r.N, r.Failed, r.Error
}

// rustUwfeCode is the call-error code the guest read from the failed wait (`CallError::code()`), nil when the wait did not fail or the error had none (cleat#5270).
func rustUwfeCode(t *testing.T, res string) *uint32 {
	t.Helper()
	var r struct {
		Code *uint32 `json:"code"`
	}
	if err := json.Unmarshal([]byte(res), &r); err != nil {
		t.Fatalf("the guest's result %q is not the object update_during_wait_for_event returns: %v", res, err)
	}
	return r.Code
}

// rustUwfeWantCode fails unless the guest's failed wait carried call-error code want. 2 is callErrorUnavailable, which the engine answers a wait timeout and a
// non-claim-shaped output with (engine/wait_for_event.go; engine/callerrors.go), and is the one of the engine's two retryable codes a wait can give.
func rustUwfeWantCode(t *testing.T, label, res string, want uint32) {
	t.Helper()
	if got := rustUwfeCode(t, res); got == nil || *got != want {
		t.Errorf("%s: the failed wait's call-error code in %q is %v, want %d (cleat#5270: the Rust wait methods keep the host's code)", label, res, got, want)
	}
}

// T0: pinned by this test (TestRust...; command in the PR body). The update is handled at the wake that follows it, not when the wait returns, and the wait still ends at its original deadline.
func TestRustAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake(t *testing.T) {
	wasm, rt, wt := rustUwfeSetup(t)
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
			m := uwfeScenarioEntry(t, wasm, rt, wt, rustUwfeEntry, "", r.schedule, uwfeInterruptedUpdateWake)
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
			count, failed, _ := rustUwfeResult(t, m.result)
			if count != 1 {
				t.Errorf("the guest's result is %q, want the update applied once (n=1)", m.result)
			}
			if r.name == "a-event" && (failed || !strings.Contains(m.result, `"event":"{`)) {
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
			}
			if len(m.wakes) == 0 || !m.wakes[len(m.wakes)-1].Done {
				t.Errorf("the guest did not complete; wakes %d", len(m.wakes))
			}
		})
	}
}

// rustUwfeSecondUpdateWake is the wake of an update after the first: the same rows as the first's, with the cumulative resolved count at least 1.
func rustUwfeSecondUpdateWake(w uwfeWake) string {
	want := []EventType{EventTypeUpdateReceived, EventTypeUpdateCompleted, EventTypePluginCall, EventTypeAwaitSignals}
	if fmt.Sprint(w.Rows) != fmt.Sprint(want) || w.Claims != 1 || w.Resolved < 1 || w.Done {
		return fmt.Sprintf("want %v appended, 1 claim call, at least 1 promise resolved, still suspended", want)
	}
	return ""
}

// T1: pinned by this test (TestRust...; command in the PR body). Two interruptions in one wait: each update is handled at its own wake, each resumed call carries D and K, and the wait ends at the
// original deadline. The two updates are at +2000 (slice 1) and +20000 (the slice that runs 18000-42000 on the virtual clock).
func TestRustAWaitForEventInterruptedTwiceStillEndsAtItsOriginalDeadline(t *testing.T) {
	wasm, rt, wt := rustUwfeSetup(t)
	calls := 0
	expect := func(w uwfeWake) string {
		calls++
		if calls == 1 {
			return uwfeInterruptedUpdateWake(w)
		}
		return rustUwfeSecondUpdateWake(w)
	}
	m := uwfeScenarioEntry(t, wasm, rt, wt, rustUwfeEntry, "", []uwfeEvent{{2000, uwfeKindUpdate}, {20000, uwfeKindUpdate}}, expect)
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
	n, failed, _ := rustUwfeResult(t, m.result)
	if n != 2 || !failed {
		t.Errorf("the guest's result is %q, want both updates applied (n=2) and the wait timed out (failed:true)", m.result)
	}
}

// T2: pinned by this test (TestRust...; command in the PR body), for ONE host failure (a claim output with no boolean `found`, READ: engine/wait_for_event.go). The failure the new import reports reads
// exactly as the one the old import reports. It does not drive uwfeScenario: the fresh segment fails the call and completes in segment 0, which the driver's
// k==0 check does not allow.
func TestRustAWaitForEventHostFailureReadsAsItDidBefore(t *testing.T) {
	wasm, rt, wt := rustUwfeSetup(t)
	errs := map[string]string{}
	for _, mode := range []string{"", "external"} { // "" = the new import; "external" = the old one (see the guest's doc)
		w := uwfeNewWorldEntry(t, wasm, rt, wt, rustUwfeEntry, mode)
		w.claimOut = func() string { return `{"payload":"E"}` }
		wk, done := w.segment(0)
		if !done {
			t.Fatalf("mode %q: the guest did not complete in the fresh segment after the claim failed; rows %v", mode, wk.Rows)
		}
		_, failed, e := rustUwfeResult(t, w.result)
		if !failed {
			t.Fatalf("mode %q: the wait did not fail; result %q", mode, w.result)
		}
		if !strings.Contains(e, `no boolean "found"`) {
			t.Errorf("mode %q: the error %q does not carry the host's message", mode, e)
		}
		rustUwfeWantCode(t, fmt.Sprintf("mode %q", mode), w.result, 2)
		errs[mode] = e
	}
	if errs[""] != errs["external"] {
		t.Errorf("the failure reads differently through the new import and the old one:\n new: %q\n old: %q", errs[""], errs["external"])
	}
}

// T4: pinned by this test (TestRust...; command in the PR body). With external dispatch on (what cleat-js-plugin sets) the wait uses the old import and the update is handled only when the wait returns,
// as before this change. The guest's own handler never runs in this mode, so n stays 0 and the update is never resolved by it.
func TestRustAWaitWhoseUpdatesAreDispatchedElsewhereKeepsTheOldBehaviour(t *testing.T) {
	wasm, rt, wt := rustUwfeSetup(t)
	m := uwfeScenarioEntry(t, wasm, rt, wt, rustUwfeEntry, "external", []uwfeEvent{{2000, uwfeKindUpdate}}, uwfeDevelopUpdateWake)
	uwfeReport(t, "external", m)
	if uwfeHas(evTypesOf(m.hist), EventTypeUpdateReceived) {
		t.Errorf("an update_received row was recorded; rows %s", uwfeRowTypes(m.hist))
	}
	if last := m.wakes[len(m.wakes)-1]; last.Resolved != 0 {
		t.Errorf("%d promise(s) resolved, want 0 (this SDK does not dispatch in this mode)", last.Resolved)
	}
	n, failed, _ := rustUwfeResult(t, m.result)
	if n != 0 || !failed {
		t.Errorf("the guest's result is %q, want n=0 and the wait timed out (failed:true)", m.result)
	}
	rustUwfeWantCode(t, "the old import's timeout", m.result, 2)
}
