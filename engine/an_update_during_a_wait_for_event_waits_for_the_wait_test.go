//go:build cgo

package engine

// cleat#4539, the spike's T0: an update that arrives while a run is suspended INSIDE WaitForEvent, driven end to end by a REAL guest on real wasmtime
// (testdata/updatewaitforevent) against a claim-shaped plugin function, and measured.
//
// THIS FILE PINS A KNOWN LIMITATION OF cleat#4539. On develop the update is handled only when the wait returns (the event arrives, or the budget is spent;
// MEASURED by TestKnownLimitCleat4539... in this file, `go test ./engine/ -run TestKnownLimitCleat4539 -count=1 -v`). The mechanism is READ at develop
// 215e80e2: the loop in wait_for_event.go records a plugin_call (the claim) and then an await_signals, and the SDK's poll sits in front of the FIRST plugin_call, where
// it answers "nothing found" without consuming anything (ForeignFirst, updater.go). pollOverWait delivers only across a WAIT row, and a plugin_call is not one.
// An engine change that fixes #4539 makes TestKnownLimitCleat4539... FAIL, on purpose: delete it or invert it in that change, deliberately.
//
// The unit-level sibling, TestAnUpdateDuringAWaitForEventIsNotDeliveredYetBecauseThePollSitsInFrontOfItsClaimRow, pins the same claim on a HAND-BUILT history.
// This file is the same claim with a real guest, and it measures how long the update waits.
//
// TIME. No row sleeps. The test keeps a VIRTUAL clock per workflow, and each wake is one Replay of the history the previous segment wrote, as on a worker.
// Two clocks decide what a replay does, and neither has a seam that serves a test (READ, at the head this was written against):
//   - the durable clock s.nowMs: seeded by WithWorkflowStartTime, moved by each consumed row's TimestampMs, and set by a FRESH row to time.Now() (recordEvent);
//   - the real clock realNowMs(), which decides whether the frontier await has expired (signaller.go) and is time.Now() unless WithClock is set.
// So before every wake at virtual instant V the test computes A = time.Now() - V, rewrites every recorded row's TimestampMs to A + its virtual instant (the
// timestamp is in no checksum: eventRecordToPayload writes none), and builds the engine with WithWorkflowStartTime(A). Inside that segment virtual time is
// real time minus A, so an await is expired exactly when the driver's V has passed its deadline. The frame's error is the segment's own wall time (eps), printed
// and bounded; it does not accumulate, because every wake re-anchors. The wake SCHEDULE does accumulate the segments' wall time, and that is correct: the
// driver wakes at each frontier await's own computed deadline (virt + TimeoutMs), never at a nominal 6000/18000/42000.
//
// WHAT THIS DOES NOT MEASURE: a real worker, a real store, or the wake path itself (CreateUpdateRequest makes a suspended run claimable at once on every
// dialect, READ in docs/design/wait-for-event-update-delivery-spike.md; an_update_in_one_long_wait_is_handled_on_every_dialect_test.go shows it for a plain
// AwaitSignals). These are virtual-clock numbers on the engine's logic.
//
// Deviation from the task's wording for row b, recorded: no seam shortens the recheck schedule (eventRecheckMs and eventRecheckMaxMs are consts), and none was
// added. The row is measured by waking at each recorded slice's own deadline through the real 6000/12000/24000 schedule on the virtual clock.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	uwfeBudgetMs      = int64(60_000) // the guest's WaitForEvent timeout
	uwfeEpsLimitMs    = int64(1000)   // a segment that takes longer cannot be told apart from a slice boundary
	uwfeMaxWakes      = 24
	uwfeEventSignal   = "__evt:claim"
	uwfeInSliceMargin = int64(1000)
)

type uwfeKind int

const (
	uwfeKindUpdate uwfeKind = iota
	uwfeKindEvent
)

// uwfeEvent is something the outside world does at a virtual instant.
type uwfeEvent struct {
	atMs int64
	kind uwfeKind
}

// uwfeWake is what one segment did.
type uwfeWake struct {
	V, Eps   int64
	Rows     []EventType // the rows this segment APPENDED
	Claims   int         // calls the claim function served in this segment
	Resolved int         // promises resolved so far: a CUMULATIVE count (len(w.us.resolved)), not this segment's
	Done     bool
}

// uwfeMeasure is everything a row asserts on.
type uwfeMeasure struct {
	createdAtMs, handledAtMs, waitReturnedAtMs int64
	budgetMs                                   int64 // virt[update_handler] + 60000: the loop's deadline is taken at its first host call, after that row (READ: deadline := s.nowMs + timeoutMs, wait_for_event.go)
	wakes                                      []uwfeWake
	hist                                       []EventRecord
	virt                                       []int64
	maxEps, sumDelta                           int64
	result                                     string
}

// uwfeUpdateWakeExpect is what a segment that wakes the run for the update (and nothing else) must have done. It is a parameter of the driver and NOT a constant
// in it: develop appends nothing and makes no claim, and a design that handles the update there appends rows and claims again. The pin sets develop's; any
// other test sets its own. "" means the wake was as expected.
type uwfeUpdateWakeExpect func(w uwfeWake) string

func uwfeDevelopUpdateWake(w uwfeWake) string {
	if len(w.Rows) != 0 || w.Claims != 0 || w.Resolved != 0 || w.Done {
		return "want 0 rows appended, 0 claim calls, nothing resolved, still suspended (develop)"
	}
	return ""
}

type uwfeWorld struct {
	t       *testing.T
	rt      *Runtime
	wt      *wasmtimeBackend
	wasm    []byte
	input   string
	flag    atomic.Bool
	claims  atomic.Int32
	us      *fakeUpdateStore
	aw      *awaitWorld
	hist    []EventRecord
	virt    []int64
	nextSig int64
	result  string
}

func uwfeClaimRegistry(w *uwfeWorld) *PluginRegistry {
	pr := NewPluginRegistry()
	if err := pr.Register("claimplug", "claim", func(ctx context.Context, input string) (string, error) {
		w.claims.Add(1)
		if w.flag.Load() {
			return `{"found":true,"payload":"E"}`, nil
		}
		return `{"found":false}`, nil
	}); err != nil {
		w.t.Fatalf("registering the claim function: %v", err)
	}
	return pr
}

func uwfeEngine(w *uwfeWorld, startMs int64) *Engine {
	return NewEngine(w.rt, &mockCaller{}, WithBackends(WasmtimeLanguages, w.wt), WithWorkflowID("uwfe-wf"),
		WithWorkflowStartTime(startMs), WithUpdateStore(w.us), WithSignalStore(w.aw), WithPluginRegistry(uwfeClaimRegistry(w)))
}

// uwfeWarmUp runs the guest once on the backend with throwaway state, so the module is compiled before the first measured segment.
func uwfeWarmUp(t *testing.T, w *uwfeWorld) {
	t.Helper()
	ww := &uwfeWorld{t: t, rt: w.rt, wt: w.wt, wasm: w.wasm, input: w.input, us: &fakeUpdateStore{}, aw: &awaitWorld{deliveries: map[string][]SignalDelivery{}}}
	eng := uwfeEngine(ww, time.Now().UnixMilli())
	res, _, susp, _, _, err := eng.Execute(context.Background(), w.wasm, "UpdateDuringWaitForEvent", json.RawMessage(w.input))
	if err != nil || (susp == nil && res == "") {
		t.Fatalf("PRECONDITION FAILED: the warm-up run ended with result %q, suspension %v, error %v", res, susp != nil, err)
	}
}

// segment runs one wake at virtual instant v and returns what it did.
func (w *uwfeWorld) segment(v int64) (uwfeWake, bool) {
	t := w.t
	t.Helper()
	a := time.Now().UnixMilli() - v
	hist := make([]EventRecord, len(w.hist))
	copy(hist, w.hist)
	for i := range hist {
		hist[i].TimestampMs = a + w.virt[i]
	}
	eng := uwfeEngine(w, a)
	claims0 := int(w.claims.Load())
	var (
		res  string
		out  []EventRecord
		susp *SuspendResult
		err  error
	)
	if len(hist) == 0 {
		res, out, susp, _, _, err = eng.Execute(context.Background(), w.wasm, "UpdateDuringWaitForEvent", json.RawMessage(w.input))
	} else {
		res, out, susp, _, _, err = eng.Replay(context.Background(), w.wasm, "UpdateDuringWaitForEvent", json.RawMessage(w.input), hist)
	}
	eps := time.Now().UnixMilli() - a - v
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: the segment at V=%d failed: %v (rows so far %v)", v, err, evTypesOf(w.hist))
	}
	if len(out) < len(w.hist) {
		t.Fatalf("PRECONDITION FAILED: the segment at V=%d returned %d rows, fewer than the %d it was given", v, len(out), len(w.hist))
	}
	wk := uwfeWake{V: v, Eps: eps, Claims: int(w.claims.Load()) - claims0, Resolved: len(w.us.resolved)}
	for j := len(w.hist); j < len(out); j++ {
		wk.Rows = append(wk.Rows, out[j].EventType)
		w.virt = append(w.virt, out[j].TimestampMs-a)
	}
	w.hist = out
	if susp == nil && res != "" {
		wk.Done = true
		w.result = res
	}
	// A consumed delivery leaves the queue, as ConsumeSignal does in a store.
	if len(w.aw.consumed) > 0 {
		w.aw.deliveries[uwfeEventSignal] = nil
		w.aw.consumed = nil
	}
	return wk, wk.Done
}

func uwfeRowTypes(h []EventRecord) string { return fmt.Sprint(evTypesOf(h)) }

func uwfeHas(rows []EventType, typ EventType) bool {
	for _, r := range rows {
		if r == typ {
			return true
		}
	}
	return false
}

func uwfeIndexOf(h []EventRecord, typ EventType) int {
	for i, r := range h {
		if r.EventType == typ {
			return i
		}
	}
	return -1
}

// uwfeNewWorld builds a world for one guest mode and warms the backend up (see uwfeWarmUp).
func uwfeNewWorld(t *testing.T, wasm []byte, rt *Runtime, wt *wasmtimeBackend, mode string) *uwfeWorld {
	t.Helper()
	w := &uwfeWorld{t: t, rt: rt, wt: wt, wasm: wasm, input: fmt.Sprintf(`{"mode":%q}`, mode),
		us: &fakeUpdateStore{}, aw: &awaitWorld{deliveries: map[string][]SignalDelivery{}}}
	uwfeWarmUp(t, w)
	return w
}

// uwfeScenario drives one row to completion: a fresh segment at V=0, then one wake at each instant the schedule or the frontier await names, until the guest
// completes. Every segment is checked against what the loop must have recorded (READ, wait_for_event.go) and a mismatch is PRECONDITION FAILED with the rows.
func uwfeScenario(t *testing.T, wasm []byte, rt *Runtime, wt *wasmtimeBackend, mode string, schedule []uwfeEvent, expectUpdateWake uwfeUpdateWakeExpect) uwfeMeasure {
	t.Helper()
	w := uwfeNewWorld(t, wasm, rt, wt, mode)
	m := uwfeMeasure{}
	pending := append([]uwfeEvent(nil), schedule...)
	var v, lastEnd int64
	var done bool

	for k := 0; k < uwfeMaxWakes; k++ {
		// What the outside world does at V, BEFORE the wake.
		isUpdateWake := false
		for len(pending) > 0 && pending[0].atMs <= v {
			ev := pending[0]
			pending = pending[1:]
			if k > 0 {
				if ev.atMs < lastEnd {
					t.Fatalf("PRECONDITION FAILED: event at V=%d is before the previous segment ended (V=%d)", ev.atMs, lastEnd)
				}
				if dl, ok := uwfeFrontierDeadline(w.hist, w.virt); ok && ev.atMs > dl-uwfeInSliceMargin {
					t.Fatalf("PRECONDITION FAILED: event at V=%d is not inside the slice ending at %d (needs %dms of margin); rows %s", ev.atMs, dl, uwfeInSliceMargin, uwfeRowTypes(w.hist))
				}
			}
			switch ev.kind {
			case uwfeKindUpdate:
				w.us.pending = append(w.us.pending, UpdateRequestInfo{RequestID: "r-4539", UpdateName: "bump", Payload: `{}`, PromiseID: "p-4539"})
				m.createdAtMs = ev.atMs
				isUpdateWake = true
			case uwfeKindEvent:
				w.flag.Store(true)
				w.nextSig++
				w.aw.deliveries[uwfeEventSignal] = []SignalDelivery{{ID: w.nextSig, Payload: `{}`}}
			}
		}

		nHist := len(w.hist)
		wk, fin := w.segment(v)
		done = fin
		lastEnd = v + wk.Eps
		if wk.Eps > m.maxEps {
			m.maxEps = wk.Eps
		}
		m.wakes = append(m.wakes, wk)
		if wk.Eps >= uwfeEpsLimitMs {
			t.Fatalf("PRECONDITION FAILED: segment %d took %dms, the virtual schedule needs < %dms", k, wk.Eps, uwfeEpsLimitMs)
		}
		if k == 0 {
			m.budgetMs = 0
			if i := uwfeIndexOf(w.hist, EventTypeUpdateHandler); i >= 0 {
				m.budgetMs = w.virt[i] + uwfeBudgetMs
			}
			if m.budgetMs == 0 {
				t.Fatalf("PRECONDITION FAILED: no update_handler row in %s; the loop's deadline is anchored at it", uwfeRowTypes(w.hist))
			}
		}
		uwfeCheckSegment(t, &m, w, k, nHist, wk, isUpdateWake, expectUpdateWake)
		if m.handledAtMs == 0 && len(w.us.resolved) > 0 {
			m.handledAtMs = v
		}
		if m.waitReturnedAtMs == 0 && uwfeWaitReturned(wk.Rows) {
			m.waitReturnedAtMs = v
		}
		if done {
			break
		}
		// The next wake: the nearest of the next outside event and the frontier await's own computed deadline.
		next := int64(-1)
		if len(pending) > 0 {
			next = pending[0].atMs
		}
		if dl, ok := uwfeFrontierDeadline(w.hist, w.virt); ok && (next < 0 || dl < next) {
			next = dl
		}
		if next < 0 {
			t.Fatalf("PRECONDITION FAILED: the guest is suspended and nothing will wake it; rows %s", uwfeRowTypes(w.hist))
		}
		if next < lastEnd {
			next = lastEnd
		}
		v = next
	}
	if !done {
		t.Fatalf("PRECONDITION FAILED: the guest had not completed after %d wakes; rows %s", uwfeMaxWakes, uwfeRowTypes(w.hist))
	}
	m.hist = w.hist
	m.result = w.result
	m.virt = w.virt
	for _, wk := range m.wakes {
		m.sumDelta += wk.Eps
	}
	return m
}

// uwfeFrontierDeadline is the virtual instant the history's last row, an await_signals, expires at; ok is false when the last row is not one.
func uwfeFrontierDeadline(h []EventRecord, virt []int64) (int64, bool) {
	if len(h) == 0 || h[len(h)-1].EventType != EventTypeAwaitSignals {
		return 0, false
	}
	i := len(h) - 1
	return virt[i] + h[i].TimeoutMs, true
}

// uwfeWaitReturned is true when the segment's appended rows end the loop: a claim that is NOT followed by an await in the same segment (found, or the budget spent).
func uwfeWaitReturned(rows []EventType) bool {
	for i, r := range rows {
		if r == EventTypePluginCall && (i+1 >= len(rows) || rows[i+1] != EventTypeAwaitSignals) {
			return true
		}
	}
	return false
}

// uwfeCheckSegment states what the loop must have recorded in segment k (READ, engine/wait_for_event.go) and fails with PRECONDITION FAILED when it did not.
func uwfeCheckSegment(t *testing.T, m *uwfeMeasure, w *uwfeWorld, k, nHist int, wk uwfeWake, isUpdateWake bool, expectUpdateWake uwfeUpdateWakeExpect) {
	t.Helper()
	fail := func(want string) {
		t.Fatalf("PRECONDITION FAILED: segment %d at V=%d (eps %dms): %s; appended %v, %d claim call(s), %d promise(s) resolved, done=%v; full history %s",
			k, wk.V, wk.Eps, want, wk.Rows, wk.Claims, wk.Resolved, wk.Done, uwfeRowTypes(w.hist))
	}
	rows := wk.Rows
	// The claim and the await that follows it: the await's TimeoutMs is the schedule's slice, or what is left of the budget when that is smaller.
	checkAwait := func(claimIdx, awaitIdx int) {
		attempt := 0
		for _, r := range w.hist[:claimIdx] {
			if r.EventType == EventTypePluginCall {
				attempt++
			}
		}
		want := eventRecheckDelayMs(attempt)
		if rem := m.budgetMs - w.virt[claimIdx]; rem < want {
			want = rem
		}
		if got := w.hist[awaitIdx].TimeoutMs; got != want {
			fail(fmt.Sprintf("the await at row %d has TimeoutMs %d, want %d (attempt %d, budget %d, its claim at %d)", awaitIdx, got, want, attempt, m.budgetMs, w.virt[claimIdx]))
		}
	}
	switch {
	case k == 0:
		want := []EventType{EventTypeUpdateHandler, EventTypePluginCall, EventTypeAwaitSignals}
		if fmt.Sprint(rows) != fmt.Sprint(want) || wk.Claims != 1 || wk.Done {
			fail(fmt.Sprintf("the fresh segment must append exactly %v with 1 claim call and stay suspended", want))
		}
		checkAwait(nHist+1, nHist+2)
	case isUpdateWake:
		if msg := expectUpdateWake(wk); msg != "" {
			fail("the update's own wake: " + msg)
		}
	case len(rows) == 0:
		// A wake that changed nothing and is not the update's: only possible for the event's own wake in a design that does not need it; a row says so.
		fail("a wake that appended nothing and is not the update's own")
	default:
		// A slice-expiry wake: [plugin_call, await_signals] (the wait goes on), or [plugin_call] alone (the budget is spent), or the delivery of the event.
		switch {
		case fmt.Sprint(rows) == fmt.Sprint([]EventType{EventTypePluginCall, EventTypeAwaitSignals}):
			if wk.Claims != 1 || wk.Done {
				fail("a slice-expiry wake must make 1 claim call and stay suspended")
			}
			checkAwait(nHist, nHist+1)
		case rows[0] == EventTypePluginCall && wk.Done && !uwfeHas(rows, EventTypeAwaitSignals):
			// The wake that ends the wait by timeout: its first appended row is the claim (READ at 215e80e2: the claim comes before the remaining-budget check,
			// wait_for_event.go), then the guest's own dispatch point records the update it had waiting.
			if wk.Claims != 1 {
				fail("the wake that ends the wait by timeout must make 1 claim call")
			}
		case rows[0] == EventTypeSignalReceived && wk.Done:
			// The event's wake: the delivery, the claim that now finds it, then the guest's dispatch point after the wait.
			if wk.Claims != 1 {
				fail("the event's wake must make 1 claim call")
			}
		default:
			fail("rows this wake should not have appended")
		}
	}
}

// uwfeReport prints one row's measurement.
func uwfeReport(t *testing.T, name string, m uwfeMeasure) {
	t.Helper()
	notHandling := 0
	for _, wk := range m.wakes {
		if wk.V >= m.createdAtMs && wk.V < m.handledAtMs {
			notHandling++
		}
	}
	var wakes []string
	for _, wk := range m.wakes {
		wakes = append(wakes, fmt.Sprintf("%d(eps %d, +%v, claims %d)", wk.V, wk.Eps, wk.Rows, wk.Claims))
	}
	t.Logf("row %s: created +%dms, wakes that did not handle it %d, handled +%dms, wait returned +%dms, latency %dms, bound %dms (budget at +%dms), max eps %dms, sum eps %dms\n  wakes: %s",
		name, m.createdAtMs, notHandling, m.handledAtMs, m.waitReturnedAtMs, m.handledAtMs-m.createdAtMs, uwfeBudgetMs, m.budgetMs, m.maxEps, m.sumDelta, strings.Join(wakes, "; "))
}

// uwfeSetup builds the fixture and the backend once per test.
func uwfeSetup(t *testing.T) ([]byte, *Runtime, *wasmtimeBackend) {
	t.Helper()
	wasm, err := os.ReadFile(buildFixtureWasm(t, "updatewaitforevent"))
	if err != nil {
		t.Fatalf("reading the fixture: %v", err)
	}
	rt, wt := newResidentBackend(t, 30*time.Second)
	return wasm, rt, wt
}

func TestKnownLimitCleat4539AnUpdateArrivingDuringWaitForEventIsHandledOnlyWhenTheWaitReturns(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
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
			m := uwfeScenario(t, wasm, rt, wt, "", r.schedule, uwfeDevelopUpdateWake)
			uwfeReport(t, r.name, m)
			notHandling := 0
			for _, wk := range m.wakes {
				if wk.V >= m.createdAtMs && wk.V < m.handledAtMs {
					notHandling++
				}
			}
			if notHandling < 1 {
				t.Errorf("THE KNOWN LIMIT OF cleat#4539 IS GONE: the update created at +%dms was handled at +%dms, with no wake in between that left it waiting. An engine change fixed it; delete or invert this test deliberately. Rows %s",
					m.createdAtMs, m.handledAtMs, uwfeRowTypes(m.hist))
			}
			if m.handledAtMs != m.waitReturnedAtMs {
				t.Errorf("handledAtMs=%d, waitReturnedAtMs=%d: on develop the update is handled at the wake where the wait returns (cleat#4539). Rows %s", m.handledAtMs, m.waitReturnedAtMs, uwfeRowTypes(m.hist))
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
			// The last two assertions stop the pin passing for a guest that crashed: the update was applied once and the guest completed.
			if !strings.Contains(m.result, `"n":1`) || (r.name == "a-event" && (!strings.Contains(m.result, `"event":"{`) || strings.Contains(m.result, `"failed":true`))) {
				t.Errorf("the guest's result is %q, want n=1 (and, for the event row, a claimed event)", m.result)
			}
			if len(m.wakes) == 0 || !m.wakes[len(m.wakes)-1].Done {
				t.Errorf("the guest did not complete; wakes %d", len(m.wakes))
			}
		})
	}
}
