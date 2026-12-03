//go:build cgo

package engine

// PROTOTYPE tests of design H (cleat#4539 step 2 spike). NOT MERGED. This file uses ONLY the driver of the spike's pin (an_update_during_a_wait_for_event_waits_for_the_wait_test.go),
// so it compiles on develop as well: the same T0, with its expectation INVERTED, is red on develop and green on the prototype.

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func uwfeAnyUpdateWake(uwfeWake) string { return "" }

// uwfeFirstIdx is the index of the first row of the type, or -1.
func uwfeFirstIdx(h []EventRecord, typ EventType) int { return uwfeIndexOf(h, typ) }

func TestCleat4539PrototypeHAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	for _, r := range []struct {
		name     string
		schedule []uwfeEvent
	}{
		{"a-event", []uwfeEvent{{2000, uwfeKindUpdate}, {4000, uwfeKindEvent}}},
		{"b", []uwfeEvent{{50000, uwfeKindUpdate}}},
	} {
		r := r
		t.Run(r.name, func(t *testing.T) {
			m := uwfeScenario(t, wasm, rt, wt, "", r.schedule, uwfeAnyUpdateWake)
			uwfeReport(t, r.name, m)
			if m.handledAtMs != m.createdAtMs {
				t.Errorf("handledAtMs=%d, want createdAtMs=%d: the update waited for the wait (cleat#4539). Rows %s", m.handledAtMs, m.createdAtMs, uwfeRowTypes(m.hist))
			}
			// The run is still suspended in the wait after the update's own wake.
			for _, wk := range m.wakes {
				if wk.V == m.createdAtMs && wk.Done {
					t.Errorf("the guest completed at the update's own wake (+%dms); it must stay suspended in the wait", wk.V)
				}
			}
			// What the update's wake did (reported, and asserted for the prototype's shape): the marked delivery, the handler's completion, a new claim and a new await.
			i := uwfeFirstIdx(m.hist, EventTypeUpdateReceived)
			if i < 0 || !m.hist[i].UpdateInterruptsWait {
				t.Errorf("the first update_received is not marked UpdateInterruptsWait (rows %s)", uwfeRowTypes(m.hist))
				return
			}
			// the carried deadline: the await row the delivery consumed, its stamp plus its timeout
			var carried int64
			for j := i - 1; j >= 0; j-- {
				if m.hist[j].EventType == EventTypeAwaitSignals {
					carried = m.virt[j] + m.hist[j].TimeoutMs
					break
				}
			}
			tail := evTypesOf(m.hist[i:])
			if len(tail) >= 5 && tail[1] == EventTypeUpdateCompleted && tail[2] == EventTypePluginCall && tail[3] == EventTypeAwaitSignals {
				na := m.hist[i+3]
				t.Logf("row %s: the update's wake appended %v; the resumed await's TimeoutMs=%d at +%d (ends +%d), the interrupted slice's deadline was +%d", r.name, tail[:4], na.TimeoutMs, m.virt[i+3], m.virt[i+3]+na.TimeoutMs, carried)
				if m.virt[i+3]+na.TimeoutMs > carried+1 {
					t.Errorf("the resumed await ends at +%d, after the interrupted slice's deadline +%d", m.virt[i+3]+na.TimeoutMs, carried)
				}
			} else {
				t.Errorf("the update's wake appended %v, want [update_received update_completed plugin_call await_signals ...]", tail)
			}
			// Only the row with no event ends by the budget: the wait ends at the ORIGINAL start + 60 s, not later.
			if r.name == "b" {
				lo, hi := m.budgetMs, m.budgetMs+m.maxEps+1
				if m.waitReturnedAtMs < lo || m.waitReturnedAtMs > hi {
					t.Errorf("the wait returned at +%d, want within [%d, %d] (the ORIGINAL budget)", m.waitReturnedAtMs, lo, hi)
				}
			}
			if !strings.Contains(m.result, `"n":1`) {
				t.Errorf("guest result %q, want n=1", m.result)
			}
		})
	}
}

// The deadline test: an update that arrives at 40 s of the 60 s wait (slice 2, nominally [18000, 42000)) is handled at its own wake, and the wait still ends at the
// ORIGINAL start + 60 s, not 40 s + 60 s. The interruption, the handler and the resumed call all happen in the one segment at 40000.
func TestCleat4539PrototypeHAnInterruptedWaitEndsAtItsOriginalDeadline(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	m := uwfeScenario(t, wasm, rt, wt, "", []uwfeEvent{{40000, uwfeKindUpdate}}, uwfeAnyUpdateWake)
	uwfeReport(t, "deadline-40000", m)
	if m.handledAtMs != 40000 {
		t.Errorf("handledAtMs=%d, want 40000 (the update's own wake)", m.handledAtMs)
	}
	lo, hi := m.budgetMs, m.budgetMs+m.maxEps+1
	if m.waitReturnedAtMs < lo || m.waitReturnedAtMs > hi {
		t.Errorf("the timeout reached the guest at +%dms, want within [%d, %d] (the ORIGINAL budget); a wait restarted at the interruption would end near +100000", m.waitReturnedAtMs, lo, hi)
	}
	if i := uwfeFirstIdx(m.hist, EventTypeUpdateReceived); i >= 0 && i+3 < len(m.hist) {
		t.Logf("the first resumed await: TimeoutMs=%d recorded at +%d", m.hist[i+3].TimeoutMs, m.virt[i+3])
	}
}

// The old guest: built on develop's SDK (engine/testdata/updatewaitforevent_develop.wasm, built from develop 215e80e2 plus the spike's fixture), it links only
// cleat_wait_for_event, so the prototype's host never hands it the new outcome, even with an update pending. The update then waits as today: the pin's expectations hold.
func TestCleat4539PrototypeHAGuestBuiltBeforeTheOutcomeIsNeverHandedIt(t *testing.T) {
	wasm, err := os.ReadFile("testdata/updatewaitforevent_develop.wasm")
	if err != nil {
		t.Fatalf("reading the old guest: %v", err)
	}
	_, rt, wt := uwfeSetup(t)
	m := uwfeScenario(t, wasm, rt, wt, "", []uwfeEvent{{2000, uwfeKindUpdate}, {4000, uwfeKindEvent}}, uwfeDevelopUpdateWake)
	uwfeReport(t, "old-guest a-event", m)
	if m.handledAtMs != m.waitReturnedAtMs || m.handledAtMs == m.createdAtMs {
		t.Errorf("handledAtMs=%d waitReturnedAtMs=%d createdAtMs=%d: an old guest must wait as it does on develop", m.handledAtMs, m.waitReturnedAtMs, m.createdAtMs)
	}
	if strings.Contains(m.result, `"failed":true`) || !strings.Contains(m.result, `"n":1`) {
		t.Errorf("the old guest's result is %q: it must complete with the event and n=1", m.result)
	}
}

// h-expiry: an update that is pending at a SLICE-EXPIRY wake. The wake is at the first await's own computed deadline W (6000 + the first segment's wall time), at which the
// replayed await is expired by construction (realNowMs() >= stamp + timeout), so check I cannot fire there and only check F (at the frontier, after the fresh claim) can. The update
// is created at W-100, after segment 0 ended, with NO wake of its own: it is coalesced into the slice-expiry wake, as a reclaim that lands after the slice ended would be.
func TestCleat4539PrototypeHAnUpdatePendingAtASliceExpiryWake(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	w := uwfeNewWorld(t, wasm, rt, wt, "")
	w0, _ := w.segment(0)
	if fmt.Sprint(w0.Rows) != fmt.Sprint([]EventType{EventTypeUpdateHandler, EventTypePluginCall, EventTypeAwaitSignals}) {
		t.Fatalf("PRECONDITION FAILED: segment 0 appended %v", w0.Rows)
	}
	W, ok := uwfeFrontierDeadline(w.hist, w.virt)
	if !ok || W-100 < w0.Eps {
		t.Fatalf("PRECONDITION FAILED: the first await's deadline %d (ok %v) leaves no room after segment 0 (%dms)", W, ok, w0.Eps)
	}
	w.us.pending = append(w.us.pending, UpdateRequestInfo{RequestID: "r-4539", UpdateName: "bump", Payload: `{}`, PromiseID: "p-4539"})
	wk, _ := w.segment(W)
	t.Logf("update created at +%dms, no wake of its own; the slice-expiry wake at +%dms appended %v, %d claim call(s), %d promise(s) resolved", W-100, W, wk.Rows, wk.Claims, wk.Resolved)
	if wk.Resolved != 1 {
		t.Errorf("the update was not handled at the slice-expiry wake +%d: appended %v", W, wk.Rows)
		// Where it IS handled: wake at each following frontier deadline until it is.
		for i := 0; i < 8 && wk.Resolved == 0 && !wk.Done; i++ {
			next, ok := uwfeFrontierDeadline(w.hist, w.virt)
			if !ok {
				break
			}
			wk, _ = w.segment(next)
			t.Logf("wake +%d appended %v, %d promise(s) resolved", next, wk.Rows, wk.Resolved)
		}
	}
}
