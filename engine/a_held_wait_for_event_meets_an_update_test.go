//go:build cgo

package engine

// cleat#4747: what does a WaitForEvent that the resident set HOLDS do with an update? Part 1 (check I) and part 2 (check F) of cleat#4539 were measured only on
// runs the worker PARKS (suspends and replays). This file measures the same real guest (testdata/updatewaitforevent) with a real resident set, no database.
//
// WHAT THE CODE SAYS, READ at f799b384 and MEASURED by the rows below:
//   - A held signal wait is woken by a recheck that reads ONLY the signal store: ResidentRun.Wait admits only the timer and signal kinds (resident.go), holdForSignal runs
//     only req.Recheck, and for an await that is signalRecheckFor (signaller.go), a PollSignal per awaited name. Nothing in the hold reads the update store.
//   - One slice of a WaitForEvent is one await_signals (wait_for_event.go), so a slice IS a held signal wait. Check I (checkIAt, wait_for_event_interrupt.go) is reached
//     only from the step's Peek, which runs on a REPLAYED await row; a held run does not replay, so check I cannot fire in it. Check F (freshWaitInterrupt) is the
//     step's Fresh arm, which runs at the loop's next claim after the slice's expiry.
//   - At the defaults the hold window is max(10 s, 10 x 500 ms) = 10 s (ResidencyConfig.window), so slice 0 (eventRecheckDelayMs(0) = 6000 ms) is held and slice 1
//     (12000 ms) is REFUSED for the window and the run suspends there. Everything after the first Execute is therefore a PARKED replay (the tail), and the tables say so.
//
// HARNESS. Real wasmtime, the real guest, the real resident set (the worker's own wiring, as runSignalGuest builds it), real time for the first segment, and
// fakes for the stores. Real time and not a virtual clock, because recordEvent stamps fresh rows with time.Now() (lifecycle.go, callintent.go) and no seam moves
// that: a virtual hold clock beside a real durable clock would put two frames into one execution. The cost is one real 6 s slice per held row. The tail is the
// existing, unedited uwfeWorld.segment, which re-anchors each wake on the first segment's real frame (virt[i] = TimestampMs - t0).
//
// WHAT "HELD" MEANS HERE, OBSERVED and not assumed (waitHeld, and the counters asserted per row): ResidentSet.Len()==1 while the first Execute has not returned;
// cleat_resident_parks_total{kind="signals"} by outcome; cleat_resident_rechecks_total{kind="signals",result="none"} grows while the hold is live. Row d turns
// residency OFF in the same harness and asserts the same counters read zero.
//
// NO ASSERTION IS A WALL-CLOCK WINDOW. Pass and fail are decided by row order, the sequence log (add / poll / read / claim), counters and the exact clip of the
// last slice; times are printed as the measurement.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// heldDelayMutant is the M-delay toggle of the PR (cleat#4747): when true the update is placed after the held execute has ended, in the tail (one slice later than
// the row says), and the placement assertions, which are preconditions about the HOLD, are skipped. It is false in every commit.
const heldDelayMutant = false

type heldEntry struct {
	what string
	atMs int64
}

// heldLog is ONE mutex-guarded sequence log every wrapper appends to, so a row asserts on ORDER and not on clocks.
type heldLog struct {
	mu sync.Mutex
	t0 time.Time
	ev []heldEntry
}

func (l *heldLog) add(what string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ev = append(l.ev, heldEntry{what, time.Since(l.t0).Milliseconds()})
}

func (l *heldLog) snapshot() []heldEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]heldEntry(nil), l.ev...)
}

// heldUpdateStore wraps a fakeUpdateStore under one lock: the test goroutine adds while the run's goroutine reads and completes.
type heldUpdateStore struct {
	mu    sync.Mutex
	inner *fakeUpdateStore
	log   *heldLog
}

func (s *heldUpdateStore) GetPendingUpdateRequests(ctx context.Context, wf string) ([]UpdateRequestInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.add("read")
	p, err := s.inner.GetPendingUpdateRequests(ctx, wf)
	return append([]UpdateRequestInfo(nil), p...), err
}
func (s *heldUpdateStore) CompleteUpdateRequest(ctx context.Context, wf, id, res, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inner.CompleteUpdateRequest(ctx, wf, id, res, errMsg)
}
func (s *heldUpdateStore) ResolvePromise(ctx context.Context, id, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inner.ResolvePromise(ctx, id, v)
}
func (s *heldUpdateStore) RejectPromise(ctx context.Context, id, e string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inner.RejectPromise(ctx, id, e)
}
func (s *heldUpdateStore) add(info UpdateRequestInfo) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.add("add")
	s.inner.pending = append(s.inner.pending, info)
}

// heldSignalStore wraps an awaitWorld under one lock: PollSignal (the hold's recheck) appends to its polls while deliver writes its deliveries.
type heldSignalStore struct {
	mu    sync.Mutex
	inner *awaitWorld
	log   *heldLog
}

func (s *heldSignalStore) DeliverSignal(ctx context.Context, wf, name, payload string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inner.DeliverSignal(ctx, wf, name, payload)
}
func (s *heldSignalStore) PollSignal(ctx context.Context, wf, name string) (SignalDelivery, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.add("poll")
	return s.inner.PollSignal(ctx, wf, name)
}
func (s *heldSignalStore) ConsumeSignal(ctx context.Context, wf string, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inner.ConsumeSignal(ctx, wf, id)
}
func (s *heldSignalStore) PollCancellation(ctx context.Context, wf string) (bool, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inner.PollCancellation(ctx, wf)
}
func (s *heldSignalStore) deliver(name string, d SignalDelivery) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.log.add("deliver")
	s.inner.deliveries[name] = []SignalDelivery{d}
}

// heldClaimRegistry is uwfeClaimRegistry with the sequence log (that one is not edited).
func heldClaimRegistry(w *uwfeWorld, log *heldLog) *PluginRegistry {
	pr := NewPluginRegistry()
	if err := pr.Register("claimplug", "claim", func(ctx context.Context, input string) (string, error) {
		log.add("claim")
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

type heldUwfeRun struct {
	w              *uwfeWorld // the INNER fakes live here and go to the tail only after done
	us             *heldUpdateStore
	sig            *heldSignalStore
	log            *heldLog
	set            *ResidentSet // always built, so Len() is readable with residency off
	m              *prometheus.Metrics
	t0             time.Time
	heldObservedMs int64 // ms since t0 at which waitHeld saw Len()==1; the test goroutine only
	done           chan struct{}
	out            []EventRecord // written by the execute goroutine, read ONLY after <-done
	res            string
	suspended      bool
	err            error
}

func startHeldUwfe(t *testing.T, wasm []byte, rt *Runtime, wt *wasmtimeBackend, resident bool) *heldUwfeRun {
	t.Helper()
	w := uwfeNewWorld(t, wasm, rt, wt, "") // warms the backend up: a compile is not a slice
	r := &heldUwfeRun{w: w, done: make(chan struct{}), m: newReplayMetrics(t)}
	r.t0 = time.Now()
	r.log = &heldLog{t0: r.t0}
	r.us = &heldUpdateStore{inner: w.us, log: r.log}
	r.sig = &heldSignalStore{inner: w.aw, log: r.log}
	cfg := DefaultResidencyConfig() // the window stays at its default
	cfg.MaxRuns = 2
	cfg.RecheckInterval = 50 * time.Millisecond
	cfg.Metrics = r.m
	set, err := NewResidentSet(cfg)
	if err != nil {
		t.Fatalf("NewResidentSet: %v", err)
	}
	if !set.AttachToCodeCache(wt) {
		t.Fatal("PRECONDITION FAILED: the backend has no code cache to attach to")
	}
	r.set = set
	opts := []EngineOption{WithBackends(WasmtimeLanguages, wt), WithWorkflowID("uwfe-wf"), WithWorkflowStartTime(r.t0.UnixMilli()),
		WithUpdateStore(r.us), WithSignalStore(r.sig), WithPluginRegistry(heldClaimRegistry(w, r.log))}
	if resident {
		opts = append(opts, WithResidency(set.ForRun(ResidentRunInfo{WorkflowID: "uwfe-wf", Language: "go", CodeKey: CodeID(wasm), ClaimCheck: claimStillHeld})))
	}
	eng := NewEngine(rt, &mockCaller{}, opts...)
	eng.Metrics = r.m
	go func() {
		defer close(r.done)
		res, out, susp, _, _, err := eng.Execute(context.Background(), wasm, "UpdateDuringWaitForEvent", json.RawMessage(w.input))
		r.res, r.out, r.suspended, r.err = res, out, susp != nil, err
	}()
	return r
}

func (r *heldUwfeRun) counter(t *testing.T, name string, frags ...string) int {
	t.Helper()
	return residentCounter(t, r.m, name, frags...)
}

// waitHeld returns once the resident set holds the run, and fails the moment the first Execute returns without it having been held.
func (r *heldUwfeRun) waitHeld(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for r.set.Len() == 0 {
		select {
		case <-r.done:
			t.Fatalf("PRECONDITION FAILED: the run was never held: Execute returned (suspended=%v, err=%v) with set.Len()==0, parks_total=%d, refusals_total=%d",
				r.suspended, r.err, r.counter(t, "cleat_resident_parks_total"), r.counter(t, "cleat_resident_refusals_total"))
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("PRECONDITION FAILED: the run was not held within 15 s (waiting for set.Len()==1)")
		}
		time.Sleep(5 * time.Millisecond)
	}
	r.heldObservedMs = time.Since(r.t0).Milliseconds()
}

func (r *heldUwfeRun) waitDone(t *testing.T, what string) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(20 * time.Second):
		t.Fatalf("PRECONDITION FAILED: the first Execute had not returned within 20 s (waiting for %s)", what)
	}
	if r.err != nil {
		t.Fatalf("PRECONDITION FAILED: the first Execute failed: %v", r.err)
	}
}

func (r *heldUwfeRun) awaitIdx(t *testing.T) int {
	t.Helper()
	i := uwfeIndexOf(r.out, EventTypeAwaitSignals)
	if i < 0 {
		t.Fatalf("PRECONDITION FAILED: no await_signals row in %s", uwfeRowTypes(r.out))
	}
	return i
}

// virtOut is the first segment's rows in the t0 frame.
func (r *heldUwfeRun) virtOut() []int64 {
	v := make([]int64, len(r.out))
	for i := range r.out {
		v[i] = r.out[i].TimestampMs - r.t0.UnixMilli()
	}
	return v
}

type heldEv struct {
	atMs int64
	kind uwfeKind
	wake bool // true: the run is woken at atMs; false: the event waits in the store for the next wake
}

type heldTail struct {
	w        *uwfeWorld
	wakes    []uwfeWake
	budgetMs int64
	maxEps   int64
}

func heldUpdateInfo() UpdateRequestInfo {
	return UpdateRequestInfo{RequestID: "r-4747", UpdateName: "bump", Payload: `{}`, PromiseID: "p-4747"}
}

// tail hands the first segment's history to the existing uwfeWorld and drives it to completion with its own segment(v), waking at each frontier await's deadline
// (or earlier, for an event with wake=true). A tail segment is a PARKED replay. The tail keeps no residency and does not inherit uwfeScenario's in-slice margin.
func (r *heldUwfeRun) tail(t *testing.T, sched []heldEv) heldTail {
	t.Helper()
	w := r.w
	w.hist = append([]EventRecord(nil), r.out...)
	w.virt = r.virtOut()
	i := uwfeIndexOf(w.hist, EventTypeUpdateHandler)
	if i < 0 {
		t.Fatalf("PRECONDITION FAILED: no update_handler row in %s", uwfeRowTypes(w.hist))
	}
	tl := heldTail{w: w, budgetMs: w.virt[i] + uwfeBudgetMs}
	pending := append([]heldEv(nil), sched...)
	lastEnd := time.Since(r.t0).Milliseconds()
	var v int64
	for k := 0; k < uwfeMaxWakes; k++ {
		dl, ok := uwfeFrontierDeadline(w.hist, w.virt)
		if !ok {
			t.Fatalf("PRECONDITION FAILED: the tail is suspended with no frontier await; rows %s", uwfeRowTypes(w.hist))
		}
		next := dl
		for _, e := range pending {
			if e.wake && e.atMs < next {
				next = e.atMs
				break
			}
		}
		if next < lastEnd {
			next = lastEnd
		}
		v = next
		for len(pending) > 0 && pending[0].atMs <= v {
			e := pending[0]
			pending = pending[1:]
			switch e.kind {
			case uwfeKindUpdate:
				r.us.add(heldUpdateInfo())
			case uwfeKindEvent:
				w.flag.Store(true)
				w.nextSig++
				r.sig.deliver(uwfeEventSignal, SignalDelivery{ID: w.nextSig, Payload: `{}`})
			}
		}
		wk, done := w.segment(v)
		if wk.Eps >= uwfeEpsLimitMs {
			t.Fatalf("PRECONDITION FAILED: tail segment %d at V=%d took %dms", k, v, wk.Eps)
		}
		if wk.Eps > tl.maxEps {
			tl.maxEps = wk.Eps
		}
		tl.wakes = append(tl.wakes, wk)
		lastEnd = v + wk.Eps
		if done {
			return tl
		}
	}
	t.Fatalf("PRECONDITION FAILED: the tail had not completed after %d wakes; rows %s", uwfeMaxWakes, uwfeRowTypes(w.hist))
	return tl
}

// handledAt is THE definition of "handled": the update_received row in the JOINED history (first segment, then tail), its virtual instant in the t0 frame, and
// whether it was written by the first, HELD, execute (idx < nHeld).
func handledAt(hist []EventRecord, virt []int64, nHeld int) (idx int, inHeld bool, v int64) {
	idx = uwfeIndexOf(hist, EventTypeUpdateReceived)
	if idx < 0 {
		return -1, false, 0
	}
	return idx, idx < nHeld, virt[idx]
}

func heldWhere(r *heldUwfeRun, tl heldTail, slice0DeadlineMs, returnedMs int64) string {
	idx, inHeld, v := handledAt(tl.w.hist, tl.w.virt, len(r.out))
	if idx < 0 {
		return fmt.Sprintf("no update_received row in %s; slice-0 deadline +%d; wait returned +%d", uwfeRowTypes(tl.w.hist), slice0DeadlineMs, returnedMs)
	}
	seg := "tail"
	if inHeld {
		seg = "held"
	}
	lo := idx - 3
	if lo < 0 {
		lo = 0
	}
	return fmt.Sprintf("update_received at row %d (%s segment, virt +%d), preceded by %v; slice-0 deadline +%d; wait returned +%d",
		idx, seg, v, evTypesOf(tl.w.hist[lo:idx]), slice0DeadlineMs, returnedMs)
}

func heldCountType(h []EventRecord, typ EventType) int {
	n := 0
	for _, e := range h {
		if e.EventType == typ {
			n++
		}
	}
	return n
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------------
// Row a: held, no update.

// TestAHeldWaitForEventIsWokenInPlaceByItsEvent: the harness holds a WaitForEvent at all, the awaited event wakes the hold in place and the guest carries on in the
// SAME execution. Len()==1 precedes the hold's first (admission) recheck, so the delivery may land on either side of it; rechecks{found} is exactly 1 either way,
// because the hold returns at the first recheck that finds the event.
func TestAHeldWaitForEventIsWokenInPlaceByItsEvent(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	r := startHeldUwfe(t, wasm, rt, wt, true)
	r.waitHeld(t)
	if n := r.counter(t, "cleat_resident_refusals_total", `kind="signals"`); n != 0 {
		t.Fatalf("PRECONDITION FAILED: the hold's admission was refused (%d refusal(s)) while Len()==1", n)
	}
	r.w.flag.Store(true)
	deliveredAt := time.Since(r.t0).Milliseconds()
	r.sig.deliver(uwfeEventSignal, SignalDelivery{ID: 1, Payload: `{}`})
	r.waitDone(t, "the held wait to be woken by its event")
	doneAt := time.Since(r.t0).Milliseconds()
	ai := r.awaitIdx(t)
	slice0 := r.virtOut()[ai] + r.out[ai].TimeoutMs
	t.Logf("row a (HELD, no update): held observed +%dms, delivered +%dms, Execute returned +%dms, slice-0 deadline +%dms; rows %s; result %q",
		r.heldObservedMs, deliveredAt, doneAt, slice0, uwfeRowTypes(r.out), r.res)
	if r.suspended {
		t.Fatalf("the run suspended: it was not woken in place; rows %s", uwfeRowTypes(r.out))
	}
	if ai+2 >= len(r.out) || r.out[ai+1].EventType != EventTypeSignalReceived || r.out[ai+2].EventType != EventTypePluginCall {
		t.Errorf("the rows after the slice-0 await are not [signal_received plugin_call ...]; rows %s", uwfeRowTypes(r.out))
	}
	if n := heldCountType(r.out, EventTypeAwaitSignals); n != 1 {
		t.Errorf("%d await_signals rows, want 1: the wait must not have started a second slice; rows %s", n, uwfeRowTypes(r.out))
	}
	if n := heldCountType(r.out, EventTypeUpdateReceived); n != 0 {
		t.Errorf("%d update_received rows, want 0 (no update was sent)", n)
	}
	if got := r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="woke"`); got != 1 {
		t.Errorf("parks{woke}=%d, want 1", got)
	}
	if got := r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="deadline"`); got != 0 {
		t.Errorf("parks{deadline}=%d, want 0", got)
	}
	if got := r.counter(t, "cleat_resident_rechecks_total", `kind="signals"`, `result="found"`); got != 1 {
		t.Errorf("rechecks{found}=%d, want 1", got)
	}
	if strings.Contains(r.res, `"failed":true`) || !strings.Contains(r.res, `"event"`) {
		t.Errorf("the guest's result is %q, want the claimed event and no failure", r.res)
	}
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------------
// Rows b and c: an update during a held slice, and one pending when it expires. In a held run no wake exists for an update, so these are ONE mechanism and differ
// only in arrival time.

// heldUpdateRow runs one held row. place gives the instant (ms since t0) the update is put in the store.
func heldUpdateRow(t *testing.T, name string, place func(r *heldUwfeRun) int64) (*heldUwfeRun, heldTail, int64, int64) {
	t.Helper()
	wasm, rt, wt := uwfeSetup(t)
	r := startHeldUwfe(t, wasm, rt, wt, true)
	r.waitHeld(t)
	var recheckAtAdd, placedAt int64
	if !heldDelayMutant {
		at := place(r)
		if c := r.log.snapshot(); len(c) > 0 {
			// The first claim precedes the slice's await row, so held-observed minus it over-estimates the lag of the admission behind the await's stamp.
			for _, e := range c {
				if e.what == "claim" {
					if lag := r.heldObservedMs - e.atMs; lag >= 400 {
						t.Fatalf("PRECONDITION FAILED: the hold was observed %d ms after the slice's claim (5 ms poll; a lag of 500 ms would put the update after the slice's end)", lag)
					}
					break
				}
			}
		}
		time.Sleep(time.Until(r.t0.Add(time.Duration(at) * time.Millisecond)))
		// Read the hold's own recheck counter BEFORE the add: a recheck between a read and the add is not counted as growth afterwards.
		recheckAtAdd = int64(r.counter(t, "cleat_resident_rechecks_total", `kind="signals"`, `result="none"`))
		r.us.add(heldUpdateInfo())
		placedAt = time.Since(r.t0).Milliseconds()
		r.waitDone(t, "the held slice to expire")
	} else {
		r.waitDone(t, "the held slice to expire")
		r.us.inner.pending = append(r.us.inner.pending, heldUpdateInfo()) // M-delay: one slice later, in the tail
		placedAt = time.Since(r.t0).Milliseconds()
	}
	t.Logf("row %s: update placed at +%dms", name, placedAt)
	return r, r.tail(t, nil), placedAt, recheckAtAdd
}

func heldAssertUpdateRow(t *testing.T, r *heldUwfeRun, tl heldTail, placedAt, recheckAtAdd int64) {
	t.Helper()
	ai := r.awaitIdx(t)
	vo := r.virtOut()
	slice0 := vo[ai] + r.out[ai].TimeoutMs
	last := tl.wakes[len(tl.wakes)-1]
	idx, inHeld, hv := handledAt(tl.w.hist, tl.w.virt, len(r.out))
	t.Logf("held observed +%dms, update placed +%dms, slice-0 deadline +%dms (await stamped +%dms), handled at row %d (heldSegment=%v) virt +%dms (handled - slice-0 deadline = %dms), "+
		"wait returned (last wake) +%dms vs budget +%dms, tail wakes %d; rows %s",
		r.heldObservedMs, placedAt, slice0, vo[ai], idx, inHeld, hv, hv-slice0, last.V, tl.budgetMs, len(tl.wakes), uwfeRowTypes(tl.w.hist))
	where := heldWhere(r, tl, slice0, last.V)

	if !heldDelayMutant {
		snap := r.log.snapshot()
		addAt := -1
		for i, e := range snap {
			if e.what == "add" {
				addAt = i
				break
			}
		}
		if addAt < 0 {
			t.Fatalf("PRECONDITION FAILED: no add in the sequence log %v", snap)
		}
		claimsBefore, reads, nextClaim := 0, 0, -1
		for i, e := range snap {
			switch {
			case i < addAt && e.what == "claim":
				claimsBefore++
			case i > addAt && nextClaim < 0 && e.what == "claim":
				nextClaim = i
			case i > addAt && nextClaim < 0 && e.what == "read":
				reads++
			}
		}
		// 1. Placed during the hold: exactly one claim (the loop's first) precedes the add, and the next claim, the one after the slice, follows it.
		if claimsBefore != 1 || nextClaim < 0 {
			t.Fatalf("PRECONDITION FAILED: placed after the hold ended: %d claim(s) before the add (want exactly 1), next claim at log index %d; log %v", claimsBefore, nextClaim, snap)
		}
		// 1b. The add must have been early enough for the hold to recheck the signal store at least once after it. Only the hold increments rechecks{none}; the
		// signal-store poll after the hold returns (deliverIfWaiting) is NOT evidence, since every add placed before the deadline has one.
		if after := int64(r.counter(t, "cleat_resident_rechecks_total", `kind="signals"`, `result="none"`)); after <= recheckAtAdd {
			t.Fatalf("PRECONDITION FAILED: rechecks{none} did not grow after the add (%d before, %d after; placed +%dms, slice-0 deadline +%dms): the add landed after the hold's last recheck, so this run cannot say whether the hold kept looking; log %v", recheckAtAdd, after, placedAt, slice0, snap)
		}
		// 2. The hold did not read the update store, and kept rechecking the signal store while the update sat there.
		if reads != 0 {
			t.Errorf("between the add and the next claim the log has %d read(s) of the update store, want 0: the hold must have rechecked the SIGNAL store only", reads)
		}
		// 3. The update did not end the hold.
		if w, d := r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="woke"`), r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="deadline"`); w != 0 || d != 1 {
			t.Errorf("parks{woke}=%d parks{deadline}=%d, want 0 and 1: the update must not have woken the hold", w, d)
		}
	}

	// 4. WHEN the update was handled: THE MEASUREMENT. Intended = at the wake that follows its arrival (as parked rows d-b and d-c); measured = see the test's doc.
	want := []EventType{EventTypePluginCall, EventTypeUpdateReceived, EventTypeUpdateCompleted, EventTypePluginCall, EventTypeAwaitSignals}
	if idx < 0 || !inHeld || fmt.Sprint(evTypesOf(r.out[ai+1:])) != fmt.Sprint(want) {
		t.Errorf("the update was not handled at the held slice's own end by the held execute: %s; rows the held execute wrote after the slice-0 await: %v, want %v", where, evTypesOf(r.out[ai+1:]), want)
	}
	if n := heldCountType(tl.w.hist, EventTypeUpdateReceived); n != 1 {
		t.Errorf("%d update_received rows, want exactly 1; %s", n, where)
	} else if tl.w.hist[idx].UpdateInterruptsWait {
		t.Errorf("the update_received row is marked as check I's: a held run cannot take check I; %s", where)
	}
	// 5. Slice 1 is not held: the window refused it and the first Execute ended suspended.
	if !r.suspended {
		t.Errorf("the first Execute completed: slice 1 should have been refused for the window and suspended")
	}
	if last5 := r.out[len(r.out)-1]; last5.EventType != EventTypeAwaitSignals || last5.TimeoutMs != eventRecheckDelayMs(1) {
		t.Errorf("the held execute's last row is %v with TimeoutMs %d, want await_signals of the next slice (%d)", last5.EventType, last5.TimeoutMs, eventRecheckDelayMs(1))
	}
	if n := r.counter(t, "cleat_resident_refusals_total", `kind="signals"`, `reason="window"`); n != 1 {
		t.Errorf("refusals{window}=%d, want 1 (slice 1 is longer than the 10 s window)", n)
	}
	// 6. The wait ends at its original deadline (the exact clip of the last slice is what puts the last wake there), and the update was applied once.
	if d := last.V - tl.budgetMs; d < 0 || d > last.Eps+uwfeInSliceMargin+uwfeEpsLimitMs {
		t.Errorf("the wait returned at V=%d, the original deadline is +%d (off by %d): an update must not move the wait's end; %s", last.V, tl.budgetMs, d, where)
	}
	if !strings.Contains(tl.w.result, `"failed":true`) || !strings.Contains(tl.w.result, `"n":1`) {
		t.Errorf("the result is %q, want a timed-out wait with the update applied once", tl.w.result)
	}
}

// TestKnownLimitCleat4747AnUpdateDuringAHeldWaitForEventSliceIsHandledOnlyAtTheSliceEnd is row b, MEASURED. INTENDED (cleat#4539, as the parked row d-b): the update
// is handled at the wake that follows its arrival, by check I, marked, with the wait still ending at its original deadline. MEASURED: a run the resident set holds
// does NOT take that wake: nothing wakes a held signal wait for an update (the hold's recheck reads only the signal store), check I is Peek-only and a held run does
// not replay, so the update is handled at the slice's own deadline by check F, unmarked, up to one slice late (slice 0: 6000 ms). The wait still ends at its
// original deadline, and the update is applied once. Slice 1 is refused for the window, so the run suspends there. cleat#4747 tracks the gap; a fix (a wake source
// for updates, or a hold whose recheck also reads the update store for a resumable wait) must INVERT assertion 4.
func TestKnownLimitCleat4747AnUpdateDuringAHeldWaitForEventSliceIsHandledOnlyAtTheSliceEnd(t *testing.T) {
	r, tl, placedAt, rc := heldUpdateRow(t, "b", func(r *heldUwfeRun) int64 { return r.heldObservedMs + 1000 })
	heldAssertUpdateRow(t, r, tl, placedAt, rc)
}

// TestAnUpdatePendingWhenAHeldWaitForEventSliceExpiresIsHandledAtThatExpiry is row c, check F's own case on a held run: INTENDED = MEASURED, the update is handled at
// the expiry by check F. It is the SAME mechanism as row b (no wake source exists for an update in a held run, so any update placed in a held slice is "pending when it
// expires"); the two differ only in arrival time (here 500 ms before the slice's end). The placement is anchored on the hold's admission, never on r.out.
func TestAnUpdatePendingWhenAHeldWaitForEventSliceExpiresIsHandledAtThatExpiry(t *testing.T) {
	r, tl, placedAt, rc := heldUpdateRow(t, "c", func(r *heldUwfeRun) int64 { return r.heldObservedMs + eventRecheckDelayMs(0) - 500 })
	heldAssertUpdateRow(t, r, tl, placedAt, rc)
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------------
// Row d: the PARKED control, in the same harness with residency off.

func TestAParkedWaitForEventInTheHeldHarnessMatchesParts1And2(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	notHeld := func(t *testing.T, r *heldUwfeRun) {
		t.Helper()
		r.waitDone(t, "the parked first Execute")
		if !r.suspended || r.set.Len() != 0 || r.counter(t, "cleat_resident_parks_total") != 0 || r.counter(t, "cleat_resident_refusals_total") != 0 {
			t.Fatalf("PRECONDITION FAILED: the control was held or did not suspend: suspended=%v Len=%d parks_total=%d refusals_total=%d",
				r.suspended, r.set.Len(), r.counter(t, "cleat_resident_parks_total"), r.counter(t, "cleat_resident_refusals_total"))
		}
	}
	report := func(t *testing.T, name string, r *heldUwfeRun, tl heldTail) {
		t.Helper()
		idx, inHeld, hv := handledAt(tl.w.hist, tl.w.virt, len(r.out))
		var ws []string
		for _, wk := range tl.wakes {
			ws = append(ws, fmt.Sprintf("%d(eps %d, +%v, claims %d)", wk.V, wk.Eps, wk.Rows, wk.Claims))
		}
		t.Logf("row d-%s (PARKED, residency off): handled row %d (first segment=%v) virt +%dms; wait returned +%dms vs budget +%dms; wakes: %s",
			name, idx, inHeld, hv, tl.wakes[len(tl.wakes)-1].V, tl.budgetMs, strings.Join(ws, "; "))
	}
	t.Run("a", func(t *testing.T) {
		r := startHeldUwfe(t, wasm, rt, wt, false)
		notHeld(t, r)
		tl := r.tail(t, []heldEv{{2000, uwfeKindEvent, true}})
		report(t, "a", r, tl)
		wk := tl.wakes[0]
		if len(wk.Rows) < 2 || wk.Rows[0] != EventTypeSignalReceived || wk.Rows[1] != EventTypePluginCall || !wk.Done || len(tl.wakes) != 1 {
			t.Errorf("the wake at +2000 appended %v (done=%v, %d wakes), want [signal_received plugin_call ...] and the guest complete", wk.Rows, wk.Done, len(tl.wakes))
		}
		if strings.Contains(tl.w.result, `"failed":true`) || !strings.Contains(tl.w.result, `"event"`) || uwfeIndexOf(tl.w.hist, EventTypeUpdateReceived) >= 0 {
			t.Errorf("the result is %q, want the claimed event and no update", tl.w.result)
		}
	})
	t.Run("b", func(t *testing.T) {
		r := startHeldUwfe(t, wasm, rt, wt, false)
		notHeld(t, r)
		tl := r.tail(t, []heldEv{{2000, uwfeKindUpdate, true}})
		report(t, "b", r, tl)
		if msg := uwfeInterruptedUpdateWake(tl.wakes[0]); msg != "" || tl.wakes[0].V < 2000 {
			t.Errorf("the update's own wake at +2000: %s (appended %v)", msg, tl.wakes[0].Rows)
		}
		if _, inHeld, hv := handledAt(tl.w.hist, tl.w.virt, len(r.out)); inHeld || hv < 2000 || hv > 2000+tl.wakes[0].Eps+uwfeEpsLimitMs {
			t.Errorf("handled at +%d (first segment=%v), want the wake at +2000; %s", hv, inHeld, heldWhere(r, tl, 0, tl.wakes[len(tl.wakes)-1].V))
		}
		uwfeCheckInterruption(t, uwfeMeasure{hist: tl.w.hist, virt: tl.w.virt, maxEps: tl.maxEps})
		heldAssertParkedEnd(t, tl)
	})
	t.Run("c", func(t *testing.T) {
		r := startHeldUwfe(t, wasm, rt, wt, false)
		notHeld(t, r)
		tl := r.tail(t, []heldEv{{5900, uwfeKindUpdate, false}})
		report(t, "c", r, tl)
		wk := tl.wakes[0]
		want := []EventType{EventTypePluginCall, EventTypeUpdateReceived, EventTypeUpdateCompleted, EventTypePluginCall, EventTypeAwaitSignals}
		if fmt.Sprint(wk.Rows) != fmt.Sprint(want) || wk.Claims != 2 || wk.Resolved != 1 {
			t.Errorf("the slice-0 expiry wake appended %v with %d claim calls and %d resolved, want %v, 2 and 1 (check F)", wk.Rows, wk.Claims, wk.Resolved, want)
		}
		if wk.V < eventRecheckDelayMs(0)-uwfeInSliceMargin || wk.V > eventRecheckDelayMs(0)+uwfeEpsLimitMs {
			t.Errorf("the first wake is at V=%d, want the first slice's expiry (about +%d)", wk.V, eventRecheckDelayMs(0))
		}
		if j := uwfeIndexOf(tl.w.hist, EventTypeUpdateReceived); j < 0 || tl.w.hist[j].UpdateInterruptsWait {
			t.Errorf("the update_received row is missing or marked as check I's; rows %s", uwfeRowTypes(tl.w.hist))
		}
		heldAssertParkedEnd(t, tl)
	})
}

// heldAssertParkedEnd: the wait ends at its original deadline and the update was applied once.
func heldAssertParkedEnd(t *testing.T, tl heldTail) {
	t.Helper()
	last := tl.wakes[len(tl.wakes)-1]
	if d := last.V - tl.budgetMs; d < 0 || d > last.Eps+uwfeInSliceMargin+uwfeEpsLimitMs {
		t.Errorf("the wait returned at V=%d, the original deadline is +%d (off by %d)", last.V, tl.budgetMs, d)
	}
	if !strings.Contains(tl.w.result, `"failed":true`) || !strings.Contains(tl.w.result, `"n":1`) {
		t.Errorf("the result is %q, want a timed-out wait with the update applied once", tl.w.result)
	}
}
