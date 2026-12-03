//go:build cgo

package engine

// PROTOTYPE tests of design H (cleat#4539 step 2 spike). NOT MERGED. This file uses ONLY the driver of the spike's pin (an_update_during_a_wait_for_event_waits_for_the_wait_test.go),
// so it compiles on develop as well: the same T0, with its expectation INVERTED, is red on develop and green on the prototype.

import (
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
