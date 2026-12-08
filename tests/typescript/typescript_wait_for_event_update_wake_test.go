package typescript

// cleat#4539, the TypeScript half: an update that arrives while a TypeScript workflow is suspended inside `ctx.waitForEvent` is handled at the wake that
// follows it, and the wait still ends at the deadline the workflow asked for.
//
// WHAT THIS HOLDS. A BUILT module (fixture testdata/workflows/update_wait_for_event.ts, run through the real QuickJS runtime plugin) on real wasmtime, driven
// wake by wake against a claim-shaped plugin function, exactly as the Go and Rust halves are in the engine package (engine/an_update_during_a_wait_for_event_
// waits_for_the_wait_test.go is the model, and the driver below is a compact port of it). It lives here and not in engine/ because the only CI job that
// provisions the TypeScript toolchain runs this package (.github/workflows/typescript-tier2.yml): an engine-package test would skip everywhere.
//
// TIME. No row sleeps. A virtual clock per workflow: before every wake at virtual instant V the driver rewrites every recorded row's TimestampMs to A+virt[i]
// (A = now-V; the timestamp is in no checksum) and builds the engine with WithWorkflowStartTime(A). Inside a segment virtual time is real time minus A, so an
// await is expired exactly when V has passed its deadline. The segment's own wall time (eps) is printed on every run and bounded by tsEpsLimitMs.
//
// Check F (the engine's part 2, cleat#4746, merged) is on this head. For this SDK it is MEASURED for a wait that starts with an update pending (the
// F shape in TestTypeScriptAWaitForEventStartedInADrainGapKeepsThePollNext) and READ, not measured, for an update pending when a slice expires (ABI.md 2.61).
// NOT covered: a real worker, a real store, a wake through the store's own claim path, a guest built BEFORE this change (none is in the tree; the guarantee
// that the host never hands code 9 to a guest that links only the old import rests on the engine's TestAGuestThatLinksOnlyTheOldImportIsNeverHandedTheOutcome).

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

const (
	tsBudgetMs      = int64(60_000) // the guest's waitForEvent timeout
	tsEpsLimitMs    = int64(1000)   // a segment that takes longer cannot be told apart from a slice boundary
	tsMaxWakes      = 24
	tsEventSignal   = "__evt:claim"
	tsInSliceMargin = int64(1000)
)

type tsKind int

const (
	tsKindUpdate tsKind = iota
	tsKindEvent
)

type tsEvent struct {
	atMs int64
	kind tsKind
}

type tsWake struct {
	V, Eps   int64
	Rows     []engine.EventType // the rows this segment APPENDED
	Claims   int                // calls the claim function served in this segment
	Resolved int                // promises resolved so far: CUMULATIVE
	Done     bool
}

type tsMeasure struct {
	createdAtMs, handledAtMs, waitReturnedAtMs int64
	budgetMs                                   int64 // virt[update_handler] + 60000: the loop's deadline is taken at its first host call, after that row
	wakes                                      []tsWake
	hist                                       []engine.EventRecord
	virt                                       []int64
	maxEps, sumEps                             int64
	result                                     string
}

// tsUpdateWakeExpect says what the update's own wake (the nth, from 1) must have appended. "" means as expected.
type tsUpdateWakeExpect func(w tsWake, nth int) string

// tsInterruptedUpdateWake is the update's own wake: the delivery, then the loop's resumed claim and await, suspended again.
func tsInterruptedUpdateWake(w tsWake, nth int) string {
	want := []engine.EventType{engine.EventTypeUpdateReceived, engine.EventTypeUpdateCompleted, engine.EventTypePluginCall, engine.EventTypeAwaitSignals}
	if fmt.Sprint(w.Rows) != fmt.Sprint(want) || w.Claims != 1 || w.Resolved != nth || w.Done {
		return fmt.Sprintf("want %v appended, 1 claim call, %d promise(s) resolved, still suspended", want, nth)
	}
	return ""
}

// tsSignals is an engine.SignalStore that DELIVERS: a delivery stays queued until the driver clears it after the segment that consumed it.
type tsSignals struct {
	mu         sync.Mutex
	deliveries map[string][]engine.SignalDelivery
	consumed   int
}

func (s *tsSignals) DeliverSignal(context.Context, string, string, string) error { return nil }
func (s *tsSignals) PollSignal(_ context.Context, _, name string) (engine.SignalDelivery, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ds := s.deliveries[name]; len(ds) > 0 {
		return ds[0], true, nil
	}
	return engine.SignalDelivery{}, false, nil
}
func (s *tsSignals) ConsumeSignal(context.Context, string, int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.consumed++
	return nil
}
func (s *tsSignals) PollCancellation(context.Context, string) (bool, string, error) {
	return false, "", nil
}

// addUpdate puts one more pending request in the store, mid-run.
func (m *memUpdates) addUpdate(reqID, promID, name, payload string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, &memUpdateRow{info: engine.UpdateRequestInfo{RequestID: reqID, UpdateName: name, Payload: payload, PromiseID: promID, Status: "pending"}})
}

func (m *memUpdates) resolved() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.settled)
}

type tsWorld struct {
	t       *testing.T
	rt      *engine.Runtime
	wt      engine.WasmBackend
	wasm    []byte
	entry   string
	input   string
	flag    atomic.Bool
	claims  atomic.Int32
	us      *memUpdates
	sig     *tsSignals
	hist    []engine.EventRecord
	virt    []int64
	nextSig int64
	result  string
	// claimOut, when non-nil, replaces the claim function's answer.
	claimOut func() string
}

const tsEntry = "update_during_wait_for_event"

func tsRegistry(w *tsWorld) *engine.PluginRegistry {
	pr := engine.NewPluginRegistry()
	if err := pr.Register("claimplug", "claim", func(context.Context, string) (string, error) {
		w.claims.Add(1)
		if w.claimOut != nil {
			return w.claimOut(), nil
		}
		if w.flag.Load() {
			return `{"found":true,"payload":"E"}`, nil
		}
		return `{"found":false}`, nil
	}); err != nil {
		w.t.Fatalf("registering the claim function: %v", err)
	}
	if err := pr.Register("demo", "echo", func(_ context.Context, in string) (string, error) {
		return `{"said":"hello","input":` + in + `}`, nil
	}); err != nil {
		w.t.Fatalf("registering demo/echo: %v", err)
	}
	return pr
}

func tsEngine(w *tsWorld, startMs int64) *engine.Engine {
	return engine.NewEngine(w.rt, nopCaller{}, engine.WithBackends(engine.WasmtimeLanguages, w.wt), engine.WithWorkflowID("ts-uwfe-wf"),
		engine.WithWorkflowStartTime(startMs), engine.WithUpdateStore(w.us), engine.WithSignalStore(w.sig), engine.WithPluginRegistry(tsRegistry(w)))
}

// tsSetup builds the fixture and one runtime and backend per test.
func tsSetup(t *testing.T) ([]byte, *engine.Runtime, engine.WasmBackend) {
	t.Helper()
	root := needToolchain(t)
	src := "tests/typescript/testdata/workflows/update_wait_for_event.ts"
	res := build(t, root, src, tsEntry)
	if res.exit != 0 {
		t.Fatalf("building %s failed (exit %d):\n%s", src, res.exit, res.output)
	}
	wasm, err := os.ReadFile(res.module)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	rt, err := engine.NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("engine.NewRuntime: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close(ctx) })
	wt, err := engine.NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("engine.NewWasmtimeBackend: %v", err)
	}
	return wasm, rt, wt
}

func tsNewWorld(t *testing.T, wasm []byte, rt *engine.Runtime, wt engine.WasmBackend, mode string) *tsWorld {
	t.Helper()
	input := fmt.Sprintf(`{"mode":%q}`, mode)
	w := &tsWorld{t: t, rt: rt, wt: wt, wasm: wasm, entry: tsEntry, input: input, us: newMemUpdates(), sig: &tsSignals{deliveries: map[string][]engine.SignalDelivery{}}}
	// Warm-up on throwaway state, so the first measured segment does not measure the compiler.
	ww := &tsWorld{t: t, rt: rt, wt: wt, wasm: wasm, entry: tsEntry, input: input, us: newMemUpdates(), sig: &tsSignals{deliveries: map[string][]engine.SignalDelivery{}}}
	res, _, susp, _, _, err := tsEngine(ww, time.Now().UnixMilli()).Execute(context.Background(), wasm, tsEntry, json.RawMessage(input))
	if err != nil || (susp == nil && res == "") {
		t.Fatalf("PRECONDITION FAILED: the warm-up run ended with result %q, suspension %v, error %v", res, susp != nil, err)
	}
	return w
}

func tsTypes(h []engine.EventRecord) []engine.EventType {
	out := make([]engine.EventType, len(h))
	for i := range h {
		out[i] = h[i].EventType
	}
	return out
}

func tsRowTypes(h []engine.EventRecord) string { return fmt.Sprint(tsTypes(h)) }

func tsIndexOf(h []engine.EventRecord, typ engine.EventType) int {
	for i, r := range h {
		if r.EventType == typ {
			return i
		}
	}
	return -1
}

func tsHas(rows []engine.EventType, typ engine.EventType) bool {
	for _, r := range rows {
		if r == typ {
			return true
		}
	}
	return false
}

// segment runs one wake at virtual instant v.
func (w *tsWorld) segment(v int64) (tsWake, bool) {
	t := w.t
	t.Helper()
	a := time.Now().UnixMilli() - v
	hist := make([]engine.EventRecord, len(w.hist))
	copy(hist, w.hist)
	for i := range hist {
		hist[i].TimestampMs = a + w.virt[i]
	}
	eng := tsEngine(w, a)
	claims0 := int(w.claims.Load())
	var (
		res  string
		out  []engine.EventRecord
		susp *engine.SuspendResult
		err  error
	)
	if len(hist) == 0 {
		res, out, susp, _, _, err = eng.Execute(context.Background(), w.wasm, w.entry, json.RawMessage(w.input))
	} else {
		res, out, susp, _, _, err = eng.Replay(context.Background(), w.wasm, w.entry, json.RawMessage(w.input), hist)
	}
	eps := time.Now().UnixMilli() - a - v
	if err != nil {
		t.Fatalf("PRECONDITION FAILED: the segment at V=%d failed: %v (rows so far %s)", v, err, tsRowTypes(w.hist))
	}
	if len(out) < len(w.hist) {
		t.Fatalf("PRECONDITION FAILED: the segment at V=%d returned %d rows, fewer than the %d it was given", v, len(out), len(w.hist))
	}
	wk := tsWake{V: v, Eps: eps, Claims: int(w.claims.Load()) - claims0, Resolved: w.us.resolved()}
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
	w.sig.mu.Lock()
	if w.sig.consumed > 0 {
		w.sig.deliveries[tsEventSignal] = nil
		w.sig.consumed = 0
	}
	w.sig.mu.Unlock()
	return wk, wk.Done
}

// tsFrontierDeadline is the virtual instant the history's last row, an await_signals, expires at.
func tsFrontierDeadline(h []engine.EventRecord, virt []int64) (int64, bool) {
	if len(h) == 0 || h[len(h)-1].EventType != engine.EventTypeAwaitSignals {
		return 0, false
	}
	i := len(h) - 1
	return virt[i] + h[i].TimeoutMs, true
}

// tsEventRecheckDelayMs is a LOCAL COPY of the engine's unexported eventRecheckDelayMs (engine/wait_for_event.go: 6000 ms doubled `attempt` times, capped at
// 300000 ms). A change there makes checkAwait below fail with PRECONDITION FAILED, which is the way it is found.
func tsEventRecheckDelayMs(attempt int) int64 {
	d := int64(6000)
	for i := 0; i < attempt && d < 300_000; i++ {
		d *= 2
	}
	if d > 300_000 {
		d = 300_000
	}
	return d
}

// tsScenario drives one row to completion: a fresh segment at V=0, then one wake at each instant the schedule or the frontier await names.
func tsScenario(t *testing.T, wasm []byte, rt *engine.Runtime, wt engine.WasmBackend, mode string, schedule []tsEvent, expectUpdateWake tsUpdateWakeExpect) tsMeasure {
	t.Helper()
	w := tsNewWorld(t, wasm, rt, wt, mode)
	nUpdates := 0
	m := tsMeasure{}
	pending := append([]tsEvent(nil), schedule...)
	var v, lastEnd int64
	var done bool
	for k := 0; k < tsMaxWakes; k++ {
		isUpdateWake := false
		for len(pending) > 0 && pending[0].atMs <= v {
			ev := pending[0]
			pending = pending[1:]
			if k > 0 {
				if ev.atMs < lastEnd {
					t.Fatalf("PRECONDITION FAILED: event at V=%d is before the previous segment ended (V=%d)", ev.atMs, lastEnd)
				}
				if dl, ok := tsFrontierDeadline(w.hist, w.virt); ok && ev.atMs > dl-tsInSliceMargin {
					t.Fatalf("PRECONDITION FAILED: event at V=%d is not inside the slice ending at %d (needs %dms of margin); rows %s", ev.atMs, dl, tsInSliceMargin, tsRowTypes(w.hist))
				}
			}
			switch ev.kind {
			case tsKindUpdate:
				// The first update keeps "r-4539"; later ones are numbered, because a request id completed in this execution is never offered again.
				nUpdates++
				rid, pid := "r-4539", "p-4539"
				if nUpdates > 1 {
					rid, pid = fmt.Sprintf("r-4539-%d", nUpdates), fmt.Sprintf("p-4539-%d", nUpdates)
				}
				w.us.addUpdate(rid, pid, "bump", `{}`)
				m.createdAtMs = ev.atMs
				isUpdateWake = true
			case tsKindEvent:
				w.flag.Store(true)
				w.nextSig++
				w.sig.mu.Lock()
				w.sig.deliveries[tsEventSignal] = []engine.SignalDelivery{{ID: w.nextSig, Payload: `{}`}}
				w.sig.mu.Unlock()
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
		if wk.Eps >= tsEpsLimitMs {
			t.Fatalf("PRECONDITION FAILED: segment %d took %dms, the virtual schedule needs < %dms", k, wk.Eps, tsEpsLimitMs)
		}
		if k == 0 {
			if i := tsIndexOf(w.hist, engine.EventTypeUpdateHandler); i >= 0 {
				m.budgetMs = w.virt[i] + tsBudgetMs
			}
			if m.budgetMs == 0 {
				t.Fatalf("PRECONDITION FAILED: no update_handler row in %s; the loop's deadline is anchored at it", tsRowTypes(w.hist))
			}
		}
		tsCheckSegment(t, &m, w, k, nHist, wk, isUpdateWake, nUpdates, expectUpdateWake)
		if m.handledAtMs == 0 && w.us.resolved() > 0 {
			m.handledAtMs = v
		}
		if m.waitReturnedAtMs == 0 && wk.Done {
			// In every fixture mode the guest completes in the wake in which the wait returns.
			m.waitReturnedAtMs = v
		}
		if done {
			break
		}
		next := int64(-1)
		if len(pending) > 0 {
			next = pending[0].atMs
		}
		if dl, ok := tsFrontierDeadline(w.hist, w.virt); ok && (next < 0 || dl < next) {
			next = dl
		}
		if next < 0 {
			t.Fatalf("PRECONDITION FAILED: the guest is suspended and nothing will wake it; rows %s", tsRowTypes(w.hist))
		}
		if next < lastEnd {
			next = lastEnd
		}
		v = next
	}
	if !done {
		t.Fatalf("PRECONDITION FAILED: the guest had not completed after %d wakes; rows %s", tsMaxWakes, tsRowTypes(w.hist))
	}
	m.hist, m.result, m.virt = w.hist, w.result, w.virt
	for _, wk := range m.wakes {
		m.sumEps += wk.Eps
	}
	return m
}

// tsCheckSegment states what the loop must have recorded in segment k (READ, engine/wait_for_event.go) and fails with PRECONDITION FAILED when it did not.
func tsCheckSegment(t *testing.T, m *tsMeasure, w *tsWorld, k, nHist int, wk tsWake, isUpdateWake bool, nth int, expectUpdateWake tsUpdateWakeExpect) {
	t.Helper()
	fail := func(want string) {
		t.Fatalf("PRECONDITION FAILED: segment %d at V=%d (eps %dms): %s; appended %v, %d claim call(s), %d promise(s) resolved, done=%v; full history %s",
			k, wk.V, wk.Eps, want, wk.Rows, wk.Claims, wk.Resolved, wk.Done, tsRowTypes(w.hist))
	}
	rows := wk.Rows
	// The claim and the await after it: the await's TimeoutMs is the schedule's slice, or what is left of the budget when that is smaller. A claim that follows
	// an update_completed is the resumed call's re-claim of the interrupted slice, so it is not a slice of its own; only claims count, not the workflow's own plugin calls.
	checkAwait := func(claimIdx, awaitIdx int) {
		attempt := 0
		for i, r := range w.hist[:claimIdx] {
			if r.EventType == engine.EventTypePluginCall && r.PluginName == "claimplug" && !(i > 0 && w.hist[i-1].EventType == engine.EventTypeUpdateCompleted) {
				attempt++
			}
		}
		want := tsEventRecheckDelayMs(attempt)
		if rem := m.budgetMs - w.virt[claimIdx]; rem < want {
			want = rem
		}
		if got := w.hist[awaitIdx].TimeoutMs; got != want {
			fail(fmt.Sprintf("the await at row %d has TimeoutMs %d, want %d (attempt %d, budget %d, its claim at %d)", awaitIdx, got, want, attempt, m.budgetMs, w.virt[claimIdx]))
		}
	}
	switch {
	case k == 0:
		want := []engine.EventType{engine.EventTypeUpdateHandler, engine.EventTypePluginCall, engine.EventTypeAwaitSignals}
		if fmt.Sprint(rows) != fmt.Sprint(want) || wk.Claims != 1 || wk.Done {
			fail(fmt.Sprintf("the fresh segment must append exactly %v with 1 claim call and stay suspended", want))
		}
		checkAwait(nHist+1, nHist+2)
	case isUpdateWake:
		if msg := expectUpdateWake(wk, nth); msg != "" {
			fail("the update's own wake: " + msg)
		}
	case len(rows) == 0:
		fail("a wake that appended nothing and is not the update's own")
	default:
		switch {
		case fmt.Sprint(rows) == fmt.Sprint([]engine.EventType{engine.EventTypePluginCall, engine.EventTypeAwaitSignals}):
			if wk.Claims != 1 || wk.Done {
				fail("a slice-expiry wake must make 1 claim call and stay suspended")
			}
			checkAwait(nHist, nHist+1)
		case rows[0] == engine.EventTypePluginCall && wk.Done && !tsHas(rows, engine.EventTypeAwaitSignals):
			if wk.Claims != 1 {
				fail("the wake that ends the wait by timeout must make 1 claim call")
			}
		case rows[0] == engine.EventTypeSignalReceived && wk.Done:
			if wk.Claims != 1 {
				fail("the event's wake must make 1 claim call")
			}
		default:
			fail("rows this wake should not have appended")
		}
	}
}

// tsReport prints one row's measurement; every test prints it, so the local run and the CI log both carry max eps.
func tsReport(t *testing.T, name string, m tsMeasure) {
	t.Helper()
	var wakes []string
	for _, wk := range m.wakes {
		wakes = append(wakes, fmt.Sprintf("%d(eps %d, +%v, claims %d)", wk.V, wk.Eps, wk.Rows, wk.Claims))
	}
	t.Logf("row %s: created +%dms, handled +%dms, wait returned +%dms, budget %dms (deadline at +%dms), max eps %dms (limit %dms), sum eps %dms\n  wakes: %s",
		name, m.createdAtMs, m.handledAtMs, m.waitReturnedAtMs, tsBudgetMs, m.budgetMs, m.maxEps, tsEpsLimitMs, m.sumEps, strings.Join(wakes, "; "))
}

// tsCheckInterruptions asserts, for EVERY update_received in the history, what the interruption left around it: [await_signals update_received
// update_completed plugin_call await_signals], the received row marked UpdateInterruptsWait, and the resumed await carrying the interrupted slice's remainder
// (the wait carry clipped by the schedule's slice for attempt K, so a restarted attempt shows here).
func tsCheckInterruptions(t *testing.T, m tsMeasure, want int) {
	t.Helper()
	n := 0
	for i, r := range m.hist {
		if r.EventType != engine.EventTypeUpdateReceived {
			continue
		}
		n++
		j := i - 1
		if j < 0 || m.hist[j].EventType != engine.EventTypeAwaitSignals || len(m.hist) < j+5 || m.hist[j+2].EventType != engine.EventTypeUpdateCompleted ||
			m.hist[j+3].EventType != engine.EventTypePluginCall || m.hist[j+4].EventType != engine.EventTypeAwaitSignals {
			t.Fatalf("PRECONDITION FAILED: the delivery at row %d is not [await_signals update_received update_completed plugin_call await_signals]; rows %s", i, tsRowTypes(m.hist))
		}
		if !m.hist[j+1].UpdateInterruptsWait {
			t.Errorf("the update_received row %d is not marked UpdateInterruptsWait; rows %s", i, tsRowTypes(m.hist))
		}
		sliceEnd := m.virt[j] + m.hist[j].TimeoutMs
		wantMs := sliceEnd - m.virt[j+4]
		got := m.hist[j+4].TimeoutMs
		if d := got - wantMs; d > m.maxEps+5 || d < -(m.maxEps+5) {
			t.Errorf("the resumed await at row %d has TimeoutMs %d, want the interrupted slice's remainder %d (slice ends at +%d, the resumed await was recorded at +%d)", j+4, got, wantMs, sliceEnd, m.virt[j+4])
		}
	}
	if n != want {
		t.Errorf("%d update_received row(s), want exactly %d; rows %s", n, want, tsRowTypes(m.hist))
	}
}

func tsAtOriginalDeadline(t *testing.T, m tsMeasure) {
	t.Helper()
	if d := m.waitReturnedAtMs - m.budgetMs; d < 0 || d > m.maxEps+tsInSliceMargin {
		t.Errorf("the wait returned at +%dms, the original deadline is +%dms (off by %dms): an interrupted wait must end at its original deadline. Rows %s", m.waitReturnedAtMs, m.budgetMs, d, tsRowTypes(m.hist))
	}
}

func TestTypeScriptAnUpdateArrivingDuringWaitForEventIsHandledAtItsOwnWake(t *testing.T) {
	wasm, rt, wt := tsSetup(t)
	rows := []struct {
		name     string
		schedule []tsEvent
	}{
		{"a-event", []tsEvent{{2000, tsKindUpdate}, {4000, tsKindEvent}}},
		{"a-timeout", []tsEvent{{2000, tsKindUpdate}}},
		{"b", []tsEvent{{50000, tsKindUpdate}}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			m := tsScenario(t, wasm, rt, wt, "", r.schedule, tsInterruptedUpdateWake)
			tsReport(t, r.name, m)
			if m.handledAtMs != m.createdAtMs {
				t.Errorf("the update created at +%dms was handled at +%dms, want the wake that follows its creation (cleat#4539). Rows %s", m.createdAtMs, m.handledAtMs, tsRowTypes(m.hist))
			}
			if m.handledAtMs >= m.waitReturnedAtMs {
				t.Errorf("handled at +%dms, the wait returned at +%dms: the update must be handled while the wait is still going. Rows %s", m.handledAtMs, m.waitReturnedAtMs, tsRowTypes(m.hist))
			}
			tsCheckInterruptions(t, m, 1)
			var got struct {
				N      int  `json:"n"`
				Failed bool `json:"failed"`
				Event  struct {
					Found bool `json:"found"`
				} `json:"event"`
			}
			if err := json.Unmarshal([]byte(m.result), &got); err != nil {
				t.Fatalf("the guest's result %q is not the expected shape: %v", m.result, err)
			}
			if got.N != 1 {
				t.Errorf("the guest's result is %q, want n=1: the update applied once", m.result)
			}
			if r.name == "a-event" {
				if got.Failed || !got.Event.Found {
					t.Errorf("the guest's result is %q, want a claimed event for the event row", m.result)
				}
			} else {
				if !got.Failed {
					t.Errorf("the guest's result is %q, want the wait to have timed out (failed:true)", m.result)
				}
				tsAtOriginalDeadline(t, m)
			}
		})
	}
}

// Two interruptions in one wait, the second in the slice of attempt 2 (slices are 6000, 12000, 24000 ms): the wait still ends at the ORIGINAL deadline, and each
// resumed await carries the interrupted slice's remainder, which the engine computes from the deadline D and the attempt K the guest handed back.
func TestTypeScriptAWaitForEventInterruptedTwiceStillEndsAtItsOriginalDeadline(t *testing.T) {
	wasm, rt, wt := tsSetup(t)
	m := tsScenario(t, wasm, rt, wt, "", []tsEvent{{2000, tsKindUpdate}, {20000, tsKindUpdate}}, tsInterruptedUpdateWake)
	tsReport(t, "twice", m)
	tsCheckInterruptions(t, m, 2)
	tsAtOriginalDeadline(t, m)
	if !strings.Contains(m.result, `"failed":true`) || !strings.Contains(m.result, `"n":2`) {
		t.Errorf("the guest's result is %q, want the wait to have timed out (failed:true) with both updates applied (n:2)", m.result)
	}
}

// A host call the workflow makes in the SAME TICK as a wait the host interrupts. ABI.md 2.61 requires the poll to be the next host call after the interruption:
// the host leaves the interrupted slice's await row unconsumed for it, so a call that reached the engine first would meet that row and diverge. The SDK decides
// the interrupted outcome synchronously for this reason (groups/plugins.ts, `step`).
func TestTypeScriptAHostCallInTheSameTickAsAnInterruptedWaitForEventDoesNotDiverge(t *testing.T) {
	wasm, rt, wt := tsSetup(t)
	expect := func(w tsWake, nth int) string {
		want := []engine.EventType{engine.EventTypeUpdateReceived, engine.EventTypePluginCall, engine.EventTypeUpdateCompleted, engine.EventTypePluginCall, engine.EventTypeAwaitSignals}
		if fmt.Sprint(w.Rows) != fmt.Sprint(want) || w.Claims != 1 || w.Resolved != nth || w.Done {
			return fmt.Sprintf("want %v appended, 1 claim call, %d promise(s) resolved, still suspended", want, nth)
		}
		return ""
	}
	m := tsScenario(t, wasm, rt, wt, "sametick", []tsEvent{{2000, tsKindUpdate}}, expect)
	tsReport(t, "sametick", m)
	// Position, not a count: the first appended row of the update's wake is the delivery.
	j := tsIndexOf(m.hist, engine.EventTypeUpdateReceived)
	if j < 1 || !m.hist[j].UpdateInterruptsWait || m.hist[j-1].EventType != engine.EventTypeAwaitSignals {
		t.Fatalf("the update_received is not marked UpdateInterruptsWait right after the interrupted await; rows %s", tsRowTypes(m.hist))
	}
	if m.hist[j+1].PluginName != "demo" || m.hist[j+3].PluginName != "claimplug" {
		t.Errorf("the echo (%q) and the resumed claim (%q) are not where they are expected; rows %s", m.hist[j+1].PluginName, m.hist[j+3].PluginName, tsRowTypes(m.hist))
	}
	var got struct {
		N         int    `json:"n"`
		Failed    bool   `json:"failed"`
		EchoError string `json:"echoError"`
	}
	if err := json.Unmarshal([]byte(m.result), &got); err != nil {
		t.Fatalf("the guest's result %q is not the expected shape: %v", m.result, err)
	}
	if got.N != 1 || got.EchoError != "" || !got.Failed {
		t.Errorf("the guest's result is %q, want n=1, no echoError, and the wait timed out (failed:true)", m.result)
	}
	tsAtOriginalDeadline(t, m)
}

// A waitForEvent STARTED IN THE GAP of a running drain, with a durable call in the same tick (cleat#4539), and what the SDK does with the wait that was
// interrupted before it.
//
// Two updates are pending at once, so the resume's drain runs the first handler; the handler starts, `gapTicks` microtask hops after it returns, a second wait
// (the "gap wait", input {w:"gap"}) and an echo call. The first wait (the "main wait", input {w:"main"}) is the one whose interruption started the drain.
// What this measures, per tick whose rows have the check-F shape (a {w:"gap"} claim followed by an unmarked update_received of r-gap-2):
//
//	(a) r-gap-2 is handled at its own wake;
//	(b) the main wait's own last claim is at its original deadline (cleat#4539: the resumed call must not be made while an update is open, or the engine
//	    cannot interrupt it and it overruns);
//	(d) the main wait's last claim comes before the gap wait's first claim after the F shape: the waits take turns, in that order;
//	(e) an update added inside a slice of the gap wait's own resumed call (r-gap-3) is handled at its wake;
//	(f) the gap wait ends at its own deadline;
//	(h) an update added inside the main wait's resumed slice (r-gap-0, V=4000) is handled at its wake. This is the case a re-check in `whenIdle` exists
//	    for: the update is first seen by the main wait's resumed await, which starts a new drain before the gap wait's queued resume runs.
//
// READ, not claimed: the F-shape is what part 2's check F records for a wait started while an update is pending (engine/wait_for_event_interrupt.go).
type tsGapUpdate struct {
	at       int64
	reqID    string
	optional bool // dropped, not a failure, when it does not fall inside a slice; an F tick asserts it was injected
}

type tsGapRun struct {
	ticks                int
	w                    *tsWorld
	wakes                []int64
	budget, maxEps       int64
	inject3At            int64 // 0 when r-gap-3 was not injected
	injected             []tsGapUpdate
	gapTimeoutMs         int64
	completedAt          map[string]int64
	receivedMarked       map[string]bool
	fRow                 int // row i of the F shape, -1 when none
	inBracket            bool
	mainLast, gapLast    int // last claim rows of each wait, -1 when none
	gapFirstAfterF       int // the gap wait's first claim row after row fRow+1, -1 when none
	mainFirstAfterF      int
	claims               int
	result, rows, wakeFn string
}

func tsClaimWho(r engine.EventRecord) string {
	if r.EventType != engine.EventTypePluginCall || r.PluginName != "claimplug" {
		return ""
	}
	switch {
	case strings.Contains(r.PluginInput, `"gap"`):
		return "gap"
	case strings.Contains(r.PluginInput, `"main"`):
		return "main"
	}
	return "?"
}

// tsGapDrive runs one gapTicks value to completion. The next wake is the earliest of: the frontier await's deadline, the main wait's deadline while the main
// wait has not returned, and a pending injection.
func tsGapDrive(t *testing.T, wasm []byte, rt *engine.Runtime, wt engine.WasmBackend, ticks int, gapTimeoutMs int64, withThird bool) tsGapRun {
	t.Helper()
	w := tsNewWorld(t, wasm, rt, wt, "gap")
	w.input = fmt.Sprintf(`{"mode":"gap","gapTicks":%d,"gapTimeoutMs":%d}`, ticks, gapTimeoutMs)
	run := tsGapRun{ticks: ticks, w: w, gapTimeoutMs: gapTimeoutMs, fRow: -1}
	var pending []tsGapUpdate
	var v, lastEnd int64
	done, third := false, false
	for k := 0; k < tsMaxWakes; k++ {
		if k > 0 {
			rest := pending[:0]
			for _, u := range pending {
				if u.at <= v {
					if dl, ok := tsFrontierDeadline(w.hist, w.virt); ok && u.at > dl-tsInSliceMargin {
						if u.optional {
							continue
						}
						t.Fatalf("PRECONDITION FAILED: ticks=%d update %s at V=%d is not inside the slice ending at %d (needs %dms of margin); rows %s", ticks, u.reqID, u.at, dl, tsInSliceMargin, tsRowTypes(w.hist))
					}
					w.us.addUpdate(u.reqID, "p"+strings.TrimPrefix(u.reqID, "r"), "bump", `{}`)
					run.injected = append(run.injected, u)
				} else {
					rest = append(rest, u)
				}
			}
			pending = rest
		}
		wk, fin := w.segment(v)
		done = fin
		lastEnd = v + wk.Eps
		run.wakes = append(run.wakes, v)
		if wk.Eps > run.maxEps {
			run.maxEps = wk.Eps
		}
		if wk.Eps >= tsEpsLimitMs {
			t.Fatalf("PRECONDITION FAILED: ticks=%d segment %d took %dms, the virtual schedule needs < %dms", ticks, k, wk.Eps, tsEpsLimitMs)
		}
		if k == 0 {
			i := tsIndexOf(w.hist, engine.EventTypeUpdateHandler)
			if i < 0 {
				t.Fatalf("PRECONDITION FAILED: ticks=%d no update_handler row in %s", ticks, tsRowTypes(w.hist))
			}
			run.budget = w.virt[i] + tsBudgetMs
			pending = []tsGapUpdate{{2000, "r-gap-1", false}, {2000, "r-gap-2", false}, {4000, "r-gap-0", true}}
		}
		if done {
			break
		}
		// r-gap-3: inside a slice of the gap wait's own resumed call, found by the rows and defined on every code under test.
		if withThird && !third {
			if n := len(w.hist); n > 0 && w.hist[n-1].EventType == engine.EventTypeAwaitSignals && w.virt[n-1] >= run.budget-tsInSliceMargin {
				who := ""
				for j := n - 2; j >= 0 && who == ""; j-- {
					who = tsClaimWho(w.hist[j])
				}
				if who == "gap" {
					at := w.virt[n-1] + 2000
					third = true
					if dl, _ := tsFrontierDeadline(w.hist, w.virt); at <= dl-tsInSliceMargin {
						run.inject3At = at
						pending = append(pending, tsGapUpdate{at, "r-gap-3", false})
					}
				}
			}
		}
		next := int64(-1)
		consider := func(x int64) {
			if next < 0 || x < next {
				next = x
			}
		}
		if dl, ok := tsFrontierDeadline(w.hist, w.virt); ok {
			consider(dl)
		}
		mainReturned := false
		for i, r := range w.hist {
			if tsClaimWho(r) == "main" && w.virt[i] >= run.budget-tsInSliceMargin {
				mainReturned = true
			}
		}
		if !mainReturned && run.budget > lastEnd {
			consider(run.budget)
		}
		for _, u := range pending {
			consider(u.at)
		}
		if next < 0 {
			t.Fatalf("PRECONDITION FAILED: ticks=%d the guest is suspended and nothing will wake it; rows %s", ticks, tsRowTypes(w.hist))
		}
		if next < lastEnd {
			next = lastEnd
		}
		v = next
	}
	if !done {
		t.Fatalf("PRECONDITION FAILED: ticks=%d the guest had not completed after %d wakes; wakes %v; rows %s", ticks, tsMaxWakes, run.wakes, tsRowTypes(w.hist))
	}
	run.claims = int(w.claims.Load())
	run.result, run.rows = w.result, tsRowTypes(w.hist)
	run.completedAt, run.receivedMarked = map[string]int64{}, map[string]bool{}
	for i, r := range w.hist {
		switch r.EventType {
		case engine.EventTypeUpdateCompleted:
			for _, id := range []string{"r-gap-0", "r-gap-1", "r-gap-2", "r-gap-3"} {
				if strings.Contains(r.UpdateRequestID, id) {
					run.completedAt[id] = w.virt[i]
				}
			}
		case engine.EventTypeUpdateReceived:
			for _, id := range []string{"r-gap-0", "r-gap-1", "r-gap-2", "r-gap-3"} {
				if strings.Contains(r.UpdateRequestID, id) {
					run.receivedMarked[id] = r.UpdateInterruptsWait
				}
			}
		}
	}
	// Classify.
	h := w.hist
	run.mainLast, run.gapLast, run.mainFirstAfterF, run.gapFirstAfterF = -1, -1, -1, -1
	for i := range h {
		switch tsClaimWho(h[i]) {
		case "main":
			run.mainLast = i
		case "gap":
			run.gapLast = i
		}
		if run.fRow < 0 && tsClaimWho(h[i]) == "gap" && i+1 < len(h) && h[i+1].EventType == engine.EventTypeUpdateReceived &&
			!h[i+1].UpdateInterruptsWait && strings.Contains(h[i+1].UpdateRequestID, "r-gap-2") {
			run.fRow = i
		}
	}
	if run.fRow >= 0 {
		for i := run.fRow + 2; i < len(h); i++ {
			if run.gapFirstAfterF < 0 && tsClaimWho(h[i]) == "gap" {
				run.gapFirstAfterF = i
			}
			if run.mainFirstAfterF < 0 && tsClaimWho(h[i]) == "main" {
				run.mainFirstAfterF = i
			}
		}
	}
	// In the bracket: the gap wait's first claim lies between r-gap-1's received and completed rows.
	rcv, cmp := -1, -1
	for i, r := range h {
		if strings.Contains(r.UpdateRequestID, "r-gap-1") {
			if r.EventType == engine.EventTypeUpdateReceived && rcv < 0 {
				rcv = i
			}
			if r.EventType == engine.EventTypeUpdateCompleted && cmp < 0 {
				cmp = i
			}
		}
	}
	for i := range h {
		if tsClaimWho(h[i]) == "gap" {
			run.inBracket = rcv >= 0 && cmp >= 0 && i > rcv && i < cmp
			break
		}
	}
	return run
}

func TestTypeScriptAWaitForEventStartedInADrainGapKeepsThePollNext(t *testing.T) {
	wasm, rt, wt := tsSetup(t)
	start := time.Now()
	nF := 0
	var shapes []string
	lastRows := ""
	for ticks := 1; ticks <= 14; ticks++ {
		run := tsGapDrive(t, wasm, rt, wt, ticks, 120_000, true)
		h, virt, w := run.w.hist, run.w.virt, run.w
		shape := "after"
		switch {
		case run.fRow >= 0:
			shape = "F"
		case run.inBracket:
			shape = "in-bracket"
		}
		shapes = append(shapes, fmt.Sprintf("%d:%s", ticks, shape))
		lastRows = run.rows
		t.Logf("ticks=%d shape=%s", ticks, shape)
		if run.inBracket {
			t.Logf("MEASURED in-bracket ticks=%d: r-gap-1 completed at V=%d", ticks, run.completedAt["r-gap-1"])
		}
		if run.fRow < 0 {
			continue
		}
		nF++
		t.Logf("MEASURED ticks=%d claims=%d wakes=%v result=%s rows=%s", ticks, run.claims, run.wakes, run.result, run.rows)
		tolerance := run.maxEps + tsInSliceMargin
		// Kept: no divergence, the echo ran, the gap wait ended by its timeout, every update was answered.
		var got struct {
			Gap []map[string]string `json:"gap"`
		}
		if err := json.Unmarshal([]byte(run.result), &got); err != nil || len(got.Gap) != 2 {
			t.Fatalf("ticks=%d: result %q has no two-part gap outcome: %v", ticks, run.result, err)
		}
		gapWait, gapEcho := got.Gap[0]["gapWait"], got.Gap[1]["gapEcho"]
		if strings.Contains(gapWait, "diverg") || gapEcho != "ok" {
			t.Errorf("ticks=%d: the gap wait diverged on replay: result %s; rows %s", ticks, run.result, run.rows)
		}
		if !strings.Contains(gapWait, "no event for claimplug/claim within") {
			t.Errorf("ticks=%d: the gap wait did not end by its timeout: %q; rows %s", ticks, gapWait, run.rows)
		}
		if want := 4; w.us.resolved() != want {
			t.Errorf("ticks=%d: %d update(s) resolved, want %d (r-gap-0..3); rows %s", ticks, w.us.resolved(), want, run.rows)
		}
		if run.claims > 40 {
			t.Errorf("ticks=%d: %d claims, want a bounded number; wakes %v", ticks, run.claims, run.wakes)
		}
		// (a) r-gap-2 is handled at its own wake, before either wait's next claim.
		c2, ok := run.completedAt["r-gap-2"]
		if !ok || c2 < 2000 || c2 > 2000+run.maxEps {
			t.Errorf("(a) ticks=%d: r-gap-2 (added at V=2000) was completed at V=%d (found=%v), want V in [2000, %d]; rows %s", ticks, c2, ok, 2000+run.maxEps, run.rows)
		}
		if run.mainFirstAfterF >= 0 && ok {
			for i := range h {
				if h[i].EventType == engine.EventTypeUpdateCompleted && strings.Contains(h[i].UpdateRequestID, "r-gap-2") && i > run.mainFirstAfterF {
					t.Errorf("(a) ticks=%d: r-gap-2's update_completed (row %d) comes after the main wait's next claim (row %d); rows %s", ticks, i, run.mainFirstAfterF, run.rows)
				}
			}
		}
		// (b) the main wait ends at its original deadline: its own last claim.
		if run.mainLast < 0 {
			t.Fatalf("ticks=%d: no {w:main} claim row; rows %s", ticks, run.rows)
		}
		if d := virt[run.mainLast] - run.budget; d < 0 || d > tolerance {
			t.Errorf("(b) ticks=%d: the main wait's last claim is at V=%d, its deadline is V=%d (off by %dms, tolerance %dms); rows %s", ticks, virt[run.mainLast], run.budget, d, tolerance, run.rows)
		}
		// (d) the waits take turns: the main wait's last claim comes before the gap wait's first claim after the F shape.
		if run.gapFirstAfterF < 0 {
			t.Errorf("(d) ticks=%d: the gap wait made no claim after the F shape; rows %s", ticks, run.rows)
		} else if run.mainLast > run.gapFirstAfterF {
			t.Errorf("(d) ticks=%d: the gap wait's first resumed claim (row %d, V=%d) comes BEFORE the main wait's last claim (row %d, V=%d); rows %s",
				ticks, run.gapFirstAfterF, virt[run.gapFirstAfterF], run.mainLast, virt[run.mainLast], run.rows)
		}
		// (e) r-gap-3, injected inside a slice of the gap wait's own resumed call.
		if run.inject3At == 0 {
			t.Fatalf("PRECONDITION FAILED: ticks=%d r-gap-3 was never injected (no gap-wait await at or after the main wait's deadline with room for it); wakes %v; rows %s", ticks, run.wakes, run.rows)
		}
		injected0 := false
		for _, u := range run.injected {
			injected0 = injected0 || u.reqID == "r-gap-0"
		}
		if !injected0 {
			t.Fatalf("PRECONDITION FAILED: ticks=%d r-gap-0 was never injected (V=4000 is not inside a slice); wakes %v; rows %s", ticks, run.wakes, run.rows)
		}
		if !run.receivedMarked["r-gap-3"] {
			t.Errorf("(e) ticks=%d: r-gap-3 (added at V=%d) was not delivered as an interrupting update_received; rows %s", ticks, run.inject3At, run.rows)
		}
		if c3, ok := run.completedAt["r-gap-3"]; !ok || c3 < run.inject3At || c3 > run.inject3At+run.maxEps || c3 > virt[run.gapLast] {
			t.Errorf("(e) ticks=%d: r-gap-3 (added at V=%d) completed at V=%d (found=%v), want V in [%d, %d] and before the gap wait's last claim (V=%d); rows %s",
				ticks, run.inject3At, c3, ok, run.inject3At, run.inject3At+run.maxEps, virt[run.gapLast], run.rows)
		}
		// (h) r-gap-0, injected inside the main wait's resumed slice.
		if !run.receivedMarked["r-gap-0"] {
			t.Errorf("(h) ticks=%d: r-gap-0 (added at V=4000) was not delivered as an interrupting update_received; rows %s", ticks, run.rows)
		}
		if c0, ok := run.completedAt["r-gap-0"]; !ok || c0 < 4000 || c0 > 4000+run.maxEps {
			t.Errorf("(h) ticks=%d: r-gap-0 (added at V=4000) completed at V=%d (found=%v), want V in [4000, %d]; rows %s", ticks, c0, ok, 4000+run.maxEps, run.rows)
		}
		// (f) the gap wait ends at its own deadline. Anchored on the row BEFORE the gap wait's first claim: the host computed the deadline at the call.
		if run.fRow < 1 {
			t.Fatalf("PRECONDITION FAILED: ticks=%d the F shape is at row %d, there is no row before it", ticks, run.fRow)
		}
		if d := virt[run.gapLast] - (virt[run.fRow-1] + run.gapTimeoutMs); d < 0 || d > tolerance {
			t.Errorf("(f) ticks=%d: the gap wait's last claim is at V=%d, its deadline is V=%d (off by %dms, tolerance %dms); rows %s", ticks, virt[run.gapLast], virt[run.fRow-1]+run.gapTimeoutMs, d, tolerance, run.rows)
		}
	}
	t.Logf("shapes %s; wall %s", strings.Join(shapes, " "), time.Since(start).Round(time.Millisecond))
	if nF == 0 {
		t.Fatalf("UNMEASURED: no gapTicks in 1..14 produced the check-F shape (a {w:gap} claim followed by an unmarked update_received of r-gap-2); per tick: %s; rows of the last tick: %s", strings.Join(shapes, " "), lastRows)
	}
}

// The late-call guard (README convention 3) for the NEW binding: a segment records nothing past the call that suspended it. The fixture's "late" mode calls the
// RAW global __cleat_wait_for_event_resumable after ctx.sleep(60000), so the call does not pass through dispatchThen's guarded poll.
//
// TWO layers refuse such a call, and which one decided is MEASURED by mutants, not claimed here: the binding's `guarded` (crates/cleat-js-plugin/src/groups/
// plugins.rs), and the engine's step dispatcher, which refuses fresh work once the execution has suspended (engine/step_dispatcher.go, refuseIfSuspendedWith,
// cleat#4285). A mutant that removes one layer alone is therefore expected to stay green; this test goes red only when both are gone.
func TestTypeScriptAWaitForEventResumableCallAfterASuspensionRecordsNothing(t *testing.T) {
	wasm, rt, wt := tsSetup(t)
	w := tsNewWorld(t, wasm, rt, wt, "late")
	_, history, susp, _, _, err := tsEngine(w, time.Now().UnixMilli()).Execute(context.Background(), wasm, tsEntry, json.RawMessage(w.input))
	if err != nil {
		t.Fatalf("running the late mode: %v", err)
	}
	if susp == nil {
		t.Fatal("the workflow did not suspend; ctx.sleep(60000) is supposed to suspend the segment")
	}
	if !strings.Contains(susp.Reason, "cleat_sleep(60000ms)") {
		t.Fatalf("suspended for %q, not at the sleep; the ordering below is then unmeasured", susp.Reason)
	}
	for _, ev := range history {
		if ev.EventType == engine.EventTypePluginCall || ev.EventType == engine.EventTypeAwaitSignals {
			t.Fatalf("the segment recorded %s AFTER the call that suspended it; rows %s", ev.EventType, tsRowTypes(history))
		}
	}
}

// A host failure reads exactly as it did through the old binding: given a claim function whose answer has no boolean `found`, the new and the old binding
// report equal messages. This compares the old binding inside the same module; it is not a guest built before this change.
func TestTypeScriptAWaitForEventHostFailureReadsAsItDidBefore(t *testing.T) {
	wasm, rt, wt := tsSetup(t)
	msg := func(mode string) string {
		w := tsNewWorld(t, wasm, rt, wt, mode)
		w.claimOut = func() string { return `{"payload":"E"}` }
		res, _, susp, _, _, err := tsEngine(w, time.Now().UnixMilli()).Execute(context.Background(), wasm, tsEntry, json.RawMessage(w.input))
		if err != nil {
			t.Fatalf("running mode %q: %v", mode, err)
		}
		var got struct {
			Failed bool   `json:"failed"`
			Error  string `json:"error"`
		}
		if err := json.Unmarshal([]byte(res), &got); err != nil || !got.Failed {
			t.Fatalf("mode %q returned %q (suspended %v), want a failed wait: %v", mode, res, susp != nil, err)
		}
		return got.Error
	}
	newMsg, oldMsg := msg(""), msg("old")
	if !strings.Contains(newMsg, `no boolean "found"`) {
		t.Errorf("the new binding's message is %q, want the host's no-boolean-found failure", newMsg)
	}
	if newMsg != oldMsg {
		t.Errorf("the new binding reports %q, the old one %q: a host failure must read as it did before", newMsg, oldMsg)
	}
}
