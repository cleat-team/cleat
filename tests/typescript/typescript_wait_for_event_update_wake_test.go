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
// READ, not measured here: an update that is pending when a slice EXPIRES, or already pending when the wait starts, is handled at that wake too (the engine's
// part 2, check F: ABI.md 2.61). It is not tested for this SDK; nothing in the SDK is specific to it, and both halves of the loop act on any code 9.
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

// A waitForEvent STARTED IN THE GAP of a running drain, with a durable call in the same tick (cleat#4539 review round 2). Two updates are pending at once, so the
// resume's drain runs the first handler; the handler starts, `gapTicks` microtask hops after it returns, a second wait and an echo call. ABI.md 2.61 requires the
// poll to be the next host call after the second wait's interruption, so the SDK polls synchronously and hands the delivery to the drain; waiting for the drain's
// own poll instead lets the echo take that step, and the next replay then finds a plugin_call where check F expects an update_received.
//
// MEASURED as a mutant, not claimed: on fc2a98f0 (the resume waits for the drain) this test fails; see the PR body for the red line.
func TestTypeScriptAWaitForEventStartedInADrainGapKeepsThePollNext(t *testing.T) {
	wasm, rt, wt := tsSetup(t)
	var found bool
	for ticks := 1; ticks <= 14 && !found; ticks++ {
		w := tsNewWorld(t, wasm, rt, wt, "gap")
		w.input = fmt.Sprintf(`{"mode":"gap","gapTicks":%d}`, ticks)
		var v int64
		for k := 0; k < tsMaxWakes; k++ {
			if k == 1 {
				w.us.addUpdate("r-gap-1", "p-gap-1", "bump", `{}`)
				w.us.addUpdate("r-gap-2", "p-gap-2", "bump", `{}`)
				v = 2000
			}
			wk, done := w.segment(v)
			if done {
				break
			}
			next := int64(-1)
			if dl, ok := tsFrontierDeadline(w.hist, w.virt); ok {
				next = dl
			}
			if next < 0 {
				t.Fatalf("PRECONDITION FAILED: ticks=%d the guest is suspended and nothing wakes it; rows %s", ticks, tsRowTypes(w.hist))
			}
			if next < v+wk.Eps {
				next = v + wk.Eps
			}
			v = next
		}
		// The window is found, not assumed: a second plugin_call to claimplug recorded right after an update_completed marks "started in the gap".
		inGap := false
		for i := 1; i+1 < len(w.hist); i++ {
			if w.hist[i].EventType == engine.EventTypePluginCall && w.hist[i].PluginName == "claimplug" && w.hist[i-1].EventType == engine.EventTypeUpdateCompleted {
				inGap = true
			}
		}
		if !inGap {
			continue
		}
		found = true
		if w.us.resolved() != 2 {
			t.Errorf("ticks=%d: %d update(s) resolved, want 2; rows %s", ticks, w.us.resolved(), tsRowTypes(w.hist))
		}
		var got struct {
			Gap []map[string]string `json:"gap"`
		}
		if err := json.Unmarshal([]byte(w.result), &got); err != nil {
			t.Fatalf("ticks=%d: result %q: %v", ticks, w.result, err)
		}
		if len(got.Gap) != 2 {
			t.Fatalf("ticks=%d: result %q has no two-part gap outcome", ticks, w.result)
		}
		gapWait, gapEcho := got.Gap[0]["gapWait"], got.Gap[1]["gapEcho"]
		if strings.Contains(gapWait, "diverg") || gapEcho != "ok" {
			t.Errorf("ticks=%d: the gap wait diverged on replay: result %s; rows %s", ticks, w.result, tsRowTypes(w.hist))
		}
		if !strings.Contains(gapWait, "no event for claimplug/claim within") {
			t.Errorf("ticks=%d: the gap wait did not end by its timeout: %q; rows %s", ticks, gapWait, tsRowTypes(w.hist))
		}
		if c := int(w.claims.Load()); c > 40 {
			t.Errorf("ticks=%d: %d claims, want a bounded number", ticks, c)
		}
		t.Logf("MEASURED ticks=%d claims=%d result=%s rows=%s", ticks, w.claims.Load(), w.result, tsRowTypes(w.hist))
	}
	if !found {
		t.Fatalf("PRECONDITION FAILED: no gapTicks in 1..14 started the wait in the drain's gap")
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
