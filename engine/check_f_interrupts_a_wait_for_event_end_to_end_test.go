//go:build cgo

package engine

// cleat#4539 part 2, check F end to end: a REAL guest (testdata/updatewaitforevent) on real wasmtime, on the part-1 virtual-clock driver
// (an_update_during_a_wait_for_event_waits_for_the_wait_test.go, reused unedited).
//
// THE FALSE GREEN THIS FILE AVOIDS. An update created at +5900 that also WAKES the run at +5900 is delivered by check I inside the slice, and would pass with
// check F disabled. So the driver here never wakes the run for the update: it puts the request in the store right after the first segment completes and wakes only at each frontier await's own
// deadline. The first wake after the update is the slice's expiry, at which the await row has expired, check I cannot take it, and only F can.

import (
	"fmt"
	"strings"
	"testing"
)

// uwfeRunWithSilentUpdate drives the guest with an update placed in the store at atMs and NO wake for it, waking at each frontier await's deadline until the guest
// completes. It returns the world, and the segment at which a promise first resolved.
func uwfeRunWithSilentUpdate(t *testing.T, w *uwfeWorld, atMs int64) (handled uwfeWake, wakes []uwfeWake, budgetMs int64) {
	t.Helper()
	var v int64
	placed := false
	for k := 0; k < uwfeMaxWakes; k++ {
		if !placed && v >= atMs {
			t.Fatalf("PRECONDITION FAILED: the wake at V=%d is not before the update's instant +%d", v, atMs)
		}
		wk, done := w.segment(v)
		if wk.Eps >= uwfeEpsLimitMs {
			t.Fatalf("PRECONDITION FAILED: segment %d took %dms", k, wk.Eps)
		}
		wakes = append(wakes, wk)
		if k == 0 {
			i := uwfeIndexOf(w.hist, EventTypeUpdateHandler)
			if i < 0 {
				t.Fatalf("PRECONDITION FAILED: no update_handler row in %s", uwfeRowTypes(w.hist))
			}
			budgetMs = w.virt[i] + uwfeBudgetMs
			// The request arrives between wakes: in the store, with no wake for it.
			w.us.pending = append(w.us.pending, UpdateRequestInfo{RequestID: "r-4539", UpdateName: "bump", Payload: `{}`, PromiseID: "p-4539"})
			placed = true
		} else if handled.V == 0 && wk.Resolved > 0 {
			handled = wk
		}
		if done {
			return handled, wakes, budgetMs
		}
		dl, ok := uwfeFrontierDeadline(w.hist, w.virt)
		if !ok {
			t.Fatalf("PRECONDITION FAILED: suspended with no frontier await; rows %s", uwfeRowTypes(w.hist))
		}
		v = dl
	}
	t.Fatalf("PRECONDITION FAILED: not complete after %d wakes; rows %s", uwfeMaxWakes, uwfeRowTypes(w.hist))
	return
}

func TestAnUpdatePendingWhenASliceExpiresIsHandledAtThatWake(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	w := uwfeNewWorld(t, wasm, rt, wt, "")
	handled, wakes, budget := uwfeRunWithSilentUpdate(t, w, 5900)
	for _, wk := range wakes {
		t.Logf("wake V=%d eps=%d +%v claims=%d resolved=%d done=%v", wk.V, wk.Eps, wk.Rows, wk.Claims, wk.Resolved, wk.Done)
	}
	last := wakes[len(wakes)-1]
	if handled.V == 0 || handled.V >= last.V {
		t.Fatalf("the update was handled at V=%d and the wait returned at V=%d: it must be handled at the slice's expiry, before the wait returns; rows %s", handled.V, last.V, uwfeRowTypes(w.hist))
	}
	if handled.V < uwfeEventualSliceMs-uwfeInSliceMargin || handled.V > uwfeEventualSliceMs+uwfeEpsLimitMs {
		t.Errorf("handled at V=%d, want the first slice's expiry (about +%d)", handled.V, uwfeEventualSliceMs)
	}
	want := []EventType{EventTypePluginCall, EventTypeUpdateReceived, EventTypeUpdateCompleted, EventTypePluginCall, EventTypeAwaitSignals}
	if fmt.Sprint(handled.Rows) != fmt.Sprint(want) || handled.Claims != 2 || handled.Resolved != 1 {
		t.Errorf("the expiry wake appended %v with %d claim calls and %d resolved, want %v, 2 and 1", handled.Rows, handled.Claims, handled.Resolved, want)
	}
	j := uwfeIndexOf(w.hist, EventTypeUpdateReceived)
	if j < 0 || w.hist[j].UpdateInterruptsWait {
		t.Errorf("the update_received row is missing or marked as check I's; rows %s", uwfeRowTypes(w.hist))
	} else if aw := w.hist[j+3]; aw.EventType != EventTypeAwaitSignals {
		t.Fatalf("PRECONDITION FAILED: rows %s", uwfeRowTypes(w.hist))
	} else if got, wantT := aw.TimeoutMs, eventRecheckDelayMs(1); got != wantT {
		// Nothing is carried after F: the resumed slice is the next one of the schedule (after check I it would be the interrupted slice's remainder).
		t.Errorf("the resumed await has TimeoutMs %d, want the next slice %d", got, wantT)
	}
	if d := last.V - budget; d < 0 || d > last.Eps+uwfeInSliceMargin+uwfeEpsLimitMs {
		t.Errorf("the wait returned at V=%d, the original deadline is +%d: an interrupted wait ends at its original deadline", last.V, budget)
	}
	if !strings.Contains(w.result, `"failed":true`) || !strings.Contains(w.result, `"n":1`) {
		t.Errorf("the result is %q, want a timed-out wait with the update applied once", w.result)
	}
}

// uwfeEventualSliceMs is the first slice of the recheck schedule.
var uwfeEventualSliceMs = eventRecheckDelayMs(0)

// A history written by checks I and F replays whole, in a world whose update store is EMPTY, to the same result: nothing appended, no claim served, nothing
// resolved. MEASURED LIMIT (2026-12-03, mutant: F's replay arm made to read the store; `go test ./engine/ -run TestAnInterruptedHistoryReplaysTheSameWithTheStoreEmptied` stayed green): this row does not turn red when check F's replay arm is made to read the store (the guest absorbs the divergence and still returns
// the same result string), so the guard for "the replay reads the history, not the store" is the session-level rows in
// check_f_interrupts_a_wait_for_event_test.go, which read the divergence text. This row shows the real guest's histories replay without appending anything.
func TestAnInterruptedHistoryReplaysTheSameWithTheStoreEmptied(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	rows := map[string]func(t *testing.T) *uwfeWorld{
		"F": func(t *testing.T) *uwfeWorld {
			w := uwfeNewWorld(t, wasm, rt, wt, "")
			uwfeRunWithSilentUpdate(t, w, 5900)
			return w
		},
		"I": func(t *testing.T) *uwfeWorld {
			w := uwfeNewWorld(t, wasm, rt, wt, "")
			// An update inside a slice, with a wake for it: check I.
			var v int64
			for k := 0; k < uwfeMaxWakes; k++ {
				if k == 1 {
					w.us.pending = append(w.us.pending, UpdateRequestInfo{RequestID: "r-4539", UpdateName: "bump", Payload: `{}`, PromiseID: "p-4539"})
					v = 2000
				}
				_, done := w.segment(v)
				if done {
					return w
				}
				if k == 0 {
					v = 2000
					continue
				}
				dl, ok := uwfeFrontierDeadline(w.hist, w.virt)
				if !ok {
					t.Fatalf("PRECONDITION FAILED: rows %s", uwfeRowTypes(w.hist))
				}
				v = dl
			}
			t.Fatalf("PRECONDITION FAILED: not complete")
			return nil
		},
	}
	for name, build := range rows {
		t.Run(name, func(t *testing.T) {
			w := build(t)
			if uwfeIndexOf(w.hist, EventTypeUpdateReceived) < 0 {
				t.Fatalf("PRECONDITION FAILED: no delivery in %s", uwfeRowTypes(w.hist))
			}
			if marked := w.hist[uwfeIndexOf(w.hist, EventTypeUpdateReceived)].UpdateInterruptsWait; marked != (name == "I") {
				t.Fatalf("PRECONDITION FAILED: row %s wrote a delivery with marked=%v", name, marked)
			}
			want := w.result
			lastV := w.virt[len(w.virt)-1]
			r := &uwfeWorld{t: t, rt: w.rt, wt: w.wt, wasm: w.wasm, input: w.input, us: &fakeUpdateStore{}, aw: &awaitWorld{deliveries: map[string][]SignalDelivery{}},
				hist: append([]EventRecord(nil), w.hist...), virt: append([]int64(nil), w.virt...)}
			wk, done := r.segment(lastV)
			if len(wk.Rows) != 0 || wk.Claims != 0 || wk.Resolved != 0 || !done || r.result != want {
				t.Errorf("the replay appended %v, served %d claim calls, resolved %d, done=%v, result %q; want nothing appended, 0, 0, done, %q", wk.Rows, wk.Claims, wk.Resolved, done, r.result, want)
			}
		})
	}
}
