//go:build cgo

package engine

// cleat#4747: what does a WaitForEvent that the resident set HOLDS do with an update? Part 1 (check I) and part 2 (check F) of cleat#4539 were measured only on
// runs the worker PARKS (suspends and replays). This file measures the same real guest (testdata/updatewaitforevent) with a real resident set, no database.
//
// WHAT THE CODE SAYS, READ at f799b384 and MEASURED by the rows below:
//   - A held signal wait is woken by a recheck that reads the signal store: ResidentRun.Wait admits the timer and the store-driven kinds (signal and promise; resident.go), and holdForRecheck runs
//     req.Recheck — signalRecheckFor (signaller.go), a PollSignal per awaited name. Since cleat#4750 a wait that is a SLICE of a resumable WaitForEvent also runs
//     req.RecheckUpdate on the same ticks, after the signal read finds nothing, and that read is a GetPendingUpdateRequests of the update store (updateRecheckFor). A plain
//     await_signals and a wait that is not a resumable WaitForEvent's slice never read it at all.
//   - One slice of a WaitForEvent is one await_signals (wait_for_event.go), so a slice IS a held signal wait. Check I (checkIAt, wait_for_event_interrupt.go) is reached
//     only from the step's Peek, which runs on a REPLAYED await row; a held run does not replay, so check I cannot fire in it. Check F (freshWaitInterrupt) is the
//     step's Fresh arm, which runs at the loop's next claim: after the slice's expiry, and since cleat#4750 also after a hold that its update read ended early.
//   - At the defaults the hold window is max(10 s, 10 x 500 ms) = 10 s (ResidencyConfig.window), so slice 0 (eventRecheckDelayMs(0) = 6000 ms) is held and slice 1
//     (12000 ms) is REFUSED for the window and the run suspends there. Everything after the first Execute is therefore a PARKED replay (the tail), and the tables say so.
//     That stays true when an update ends slice 0 early: the loop's next slice is still eventRecheckDelayMs(1), so at the defaults a held wait takes at most ONE
//     update-ended hold.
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
// the row says), and the placement assertions, which are preconditions about the HOLD, are skipped. It is false in every commit. Its meaning is unchanged by
// cleat#4750 and its evidence still holds: a delayed add lands AFTER the hold that would have taken it at its arrival, so the row still distinguishes
// arrival-handling from handling a slice later.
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
	return startHeldUwfeWith(t, wasm, rt, wt, resident, nil)
}

// startHeldUwfeWith is startHeldUwfe with one knob: tune may override any part of the residency policy before the set is built. Only row e uses it (a sparse
// RecheckInterval, so no recheck can fall between its update's placement and the slice's deadline); every other row gets the defaults above.
func startHeldUwfeWith(t *testing.T, wasm []byte, rt *Runtime, wt *wasmtimeBackend, resident bool, tune func(*ResidencyConfig)) *heldUwfeRun {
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
	if tune != nil {
		tune(&cfg)
	}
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
	// cleat#4426: the size travels from cleat_wait_for_event too (a slice of it is an await_signals), so this real Go guest is charged its measured memory and not the table's figure.
	if c := chargedBytes(r.set); c <= residentStoreAllowance || c >= defaultResidentInstanceBytes["go"] {
		t.Fatalf("a held real Go guest is charged %d bytes, want more than the allowance (%d) and less than the table's %d (cleat#4426)", c, residentStoreAllowance, defaultResidentInstanceBytes["go"])
	}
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
// Rows b and c: an update during a held slice, and one placed late in it. Since cleat#4750 a held resumable WaitForEvent slice's recheck also reads the update store,
// so both are handled at the update's ARRIVAL (within one recheck of it), not at the slice's end: these are ONE mechanism and differ only in arrival time. Row e, below,
// is the placement that no recheck can reach, where check F still handles the update at the expiry.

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
		r.waitDone(t, "the held execute to return")
	} else {
		r.waitDone(t, "the held execute to return")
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
		// 2. CLEAT#4750, INVERTED: the hold read the update store between the add and the next claim. On unchanged code this reads 0 (the hold rechecked the signal
		// store only) and the row fails here -- that is the red the fix has to turn green.
		if reads < 1 {
			t.Errorf("between the add and the next claim the log has %d read(s) of the update store, want at least 1: a held resumable WaitForEvent slice's recheck reads the update store (cleat#4750)", reads)
		}
		// 3. INVERTED: the update ENDED the hold (not a signal, not the deadline). woke==0 and deadline==0 beside update==1 is what says the hold ended on the
		// UPDATE read and not on a spurious signal or the slice's expiry.
		if u, w, d := r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="update"`),
			r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="woke"`),
			r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="deadline"`); u != 1 || w != 0 || d != 0 {
			t.Errorf("parks{update}=%d parks{woke}=%d parks{deadline}=%d, want 1, 0 and 0: the update must have ended the hold, with no signal and no expiry", u, w, d)
		}
		// And the read is recorded under its own kind: exactly one found. It reads 0 on unchanged code, which is part of the red.
		if got := r.counter(t, "cleat_resident_rechecks_total", `kind="update"`, `result="found"`); got != 1 {
			t.Errorf("rechecks{kind=\"update\",result=\"found\"}=%d, want 1: the recheck's update read found the request exactly once", got)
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

// TestAnUpdateDuringAHeldWaitForEventSliceIsHandledAtArrival is row b, MEASURED (cleat#4750, option 1). It was
// TestKnownLimitCleat4747AnUpdateDuringAHeldWaitForEventSliceIsHandledOnlyAtTheSliceEnd, and the known limit it recorded is what this inverts: on unchanged code a held
// run's hold recheck reads ONLY the signal store, so an update placed 1000 ms into slice 0 is handled at the slice's own deadline by check F, unmarked, up to one slice
// late (6000 ms). Since cleat#4750 the recheck of a held RESUMABLE WaitForEvent slice also reads the update store, so the update ends the hold within one recheck of its
// arrival (50 ms here), the await returns, and the loop's next claim runs check F — UNCHANGED — which takes the update: still unmarked (a held run cannot take check I)
// and still inside the same held execution. The wait ends at its original deadline, the update is applied once, and slice 1 is refused for the window.
//
// WHICH ASSERTIONS CARRY THE INVERSION, because assertion 4's clip does not: it is the same five rows on both sides of the fix, one slice earlier. The inversion is
// assertion 2 (update-store reads between the add and the next claim: 0 -> >=1), assertion 3 (parks deadline -> update, with woke and deadline both 0), and the new
// rechecks{kind="update",result="found"}==1.
func TestAnUpdateDuringAHeldWaitForEventSliceIsHandledAtArrival(t *testing.T) {
	r, tl, placedAt, rc := heldUpdateRow(t, "b", func(r *heldUwfeRun) int64 { return r.heldObservedMs + 1000 })
	heldAssertUpdateRow(t, r, tl, placedAt, rc)
}

// TestAnUpdatePlacedLateInAHeldWaitForEventSliceIsHandledAtArrival is row c: the same mechanism as row b, placed 500 ms before the slice's end. It was
// TestAnUpdatePendingWhenAHeldWaitForEventSliceExpiresIsHandledAtThatExpiry, whose name asserted check F's expiry — which this placement no longer exercises, because
// the recheck's next tick (50 ms here) still lands before the deadline and finds it. Row e is what keeps check F's held case pinned.
func TestAnUpdatePlacedLateInAHeldWaitForEventSliceIsHandledAtArrival(t *testing.T) {
	r, tl, placedAt, rc := heldUpdateRow(t, "c", func(r *heldUwfeRun) int64 { return r.heldObservedMs + eventRecheckDelayMs(0) - 500 })
	heldAssertUpdateRow(t, r, tl, placedAt, rc)
}

// ---------------------------------------------------------------------------------------------------------------------------------------------------------------
// Row e: an update placed after the hold's LAST recheck, before the slice's deadline. No recheck can reach it, so check F handles it at the expiry exactly as it did
// before cleat#4750: this row is what keeps check F's HELD case pinned.

// heldWaitForPollAfter returns the log instant of the first signal poll at or after afterMs, waiting for it. Used to anchor row e on an OBSERVED recheck rather than on
// a computed one: the hold's first interval poll is a "poll" in the log on BOTH sides of cleat#4750 (the read the fix adds is a "read", which unchanged code does not
// log at all, so it cannot be the anchor).
func heldWaitForPollAfter(t *testing.T, r *heldUwfeRun, afterMs int64) int64 {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, e := range r.log.snapshot() {
			if e.what == "poll" && e.atMs >= afterMs {
				return e.atMs
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("PRECONDITION FAILED: no signal poll at or after +%dms within 10 s, so the hold never reached that recheck; log %v", afterMs, r.log.snapshot())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestAnUpdatePlacedAfterTheLastRecheckOfAHeldWaitIsHandledAtTheSliceExpiry is row e, MEASURED: an update placed after the hold's last recheck and before the slice's
// deadline. No recheck runs between the two (the next tick falls after the deadline), so the hold ends on the DEADLINE and check F takes the update at the claim that
// follows — unmarked, inside the held execute, exactly as row b did before cleat#4750.
//
// DETERMINISM. A 6 s slice at the harness's 50 ms rechecks leaves no gap: a tick always falls in the last 50 ms. So this row runs its OWN held execute with a sparse
// RecheckInterval (3500 ms: ticks at ~+0 and ~+3500, the next at ~+7000, past the ~+6000 deadline) and places the update 600 ms after the OBSERVED first interval tick
// (~+4100), leaving more than a second either side. No assertion is a wall-clock window: the pass/fail decisions are the log's read/claim ORDER, the parks outcome and
// the row types; the times are printed.
//
// This row is GREEN on unchanged code by design (nothing read the update store in a hold then, so nothing could find it), so its falsification comes from the test-(a)
// arm-1 mutant: make the recheck read the update store for every signal wait, and that read lands in this row's add-to-next-claim window and reds it.
func TestAnUpdatePlacedAfterTheLastRecheckOfAHeldWaitIsHandledAtTheSliceExpiry(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	r := startHeldUwfeWith(t, wasm, rt, wt, true, func(c *ResidencyConfig) { c.RecheckInterval = 3500 * time.Millisecond })
	r.waitHeld(t)
	// The hold's first INTERVAL poll, not its admission recheck: both are "poll"s, and the admission one is at ~+0. The interval tick is the last recheck this
	// placement has to clear.
	tickAt := heldWaitForPollAfter(t, r, 3000)
	time.Sleep(time.Until(r.t0.Add(time.Duration(tickAt+600) * time.Millisecond)))
	// The add must land while the run is still held: after the deadline the hold is gone and the update is pending at the next claim instead, which is a
	// different row (and would make the "no read in between" assertion true for the wrong reason).
	if r.set.Len() != 1 {
		t.Fatalf("PRECONDITION FAILED: the run is not held at the placement (+%dms after the observed recheck at +%dms); set.Len()=%d",
			time.Since(r.t0).Milliseconds(), tickAt, r.set.Len())
	}
	r.us.add(heldUpdateInfo())
	placedAt := time.Since(r.t0).Milliseconds()
	if r.set.Len() != 1 {
		t.Fatalf("PRECONDITION FAILED: the run left the hold at the placement (+%dms): a recheck found the update, so this is not the expiry case", placedAt)
	}
	r.waitDone(t, "the held slice to reach its deadline")
	tl := r.tail(t, nil)

	ai := r.awaitIdx(t)
	vo := r.virtOut()
	slice0 := vo[ai] + r.out[ai].TimeoutMs
	idx, inHeld, hv := handledAt(tl.w.hist, tl.w.virt, len(r.out))
	last := tl.wakes[len(tl.wakes)-1]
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
	readsTotal := 0
	for _, e := range snap {
		if e.what == "read" {
			readsTotal++
		}
	}
	t.Logf("row e (HELD, update after the last recheck): observed first interval recheck +%dms, update placed +%dms, slice-0 deadline +%dms, handled at row %d (heldSegment=%v) virt +%dms, wait returned (last wake) +%dms vs budget +%dms; "+
		"update-store reads: %d in the add-to-next-claim window, %d over the whole run; parks{update}=%d parks{deadline}=%d; rows %s",
		tickAt, placedAt, slice0, idx, inHeld, hv, last.V, tl.budgetMs, reads, readsTotal,
		r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="update"`),
		r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="deadline"`), uwfeRowTypes(tl.w.hist))
	where := heldWhere(r, tl, slice0, last.V)

	// 1. The placement was inside the hold, exactly one claim before it, and a claim follows it.
	if claimsBefore != 1 || nextClaim < 0 {
		t.Fatalf("PRECONDITION FAILED: %d claim(s) before the add (want exactly 1), next claim at log index %d; log %v", claimsBefore, nextClaim, snap)
	}
	// 2. THE MECHANISM: no recheck read the update store between the add and the next claim, so check F is what found it.
	if reads != 0 {
		t.Errorf("between the add and the next claim the log has %d read(s) of the update store, want 0: the update was placed after the hold's last recheck, so no recheck may have found it", reads)
	}
	// 3. The hold ended on the DEADLINE, not on the update read.
	if u, d := r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="update"`), r.counter(t, "cleat_resident_parks_total", `kind="signals"`, `outcome="deadline"`); u != 0 || d != 1 {
		t.Errorf("parks{update}=%d parks{deadline}=%d, want 0 and 1: the slice must have ended at its deadline, with check F taking the update", u, d)
	}
	if got := r.counter(t, "cleat_resident_rechecks_total", `kind="update"`, `result="found"`); got != 0 {
		t.Errorf("rechecks{kind=\"update\",result=\"found\"}=%d, want 0: no recheck may have found this update", got)
	}
	// 4. Handled at the expiry by check F: the same clip row b wrote before cleat#4750, unmarked, once, in the held execute.
	want := []EventType{EventTypePluginCall, EventTypeUpdateReceived, EventTypeUpdateCompleted, EventTypePluginCall, EventTypeAwaitSignals}
	if idx < 0 || !inHeld || fmt.Sprint(evTypesOf(r.out[ai+1:])) != fmt.Sprint(want) {
		t.Errorf("the update was not handled at the held slice's own end by the held execute: %s; rows the held execute wrote after the slice-0 await: %v, want %v", where, evTypesOf(r.out[ai+1:]), want)
	}
	if n := heldCountType(tl.w.hist, EventTypeUpdateReceived); n != 1 {
		t.Errorf("%d update_received rows, want exactly 1; %s", n, where)
	} else if tl.w.hist[idx].UpdateInterruptsWait {
		t.Errorf("the update_received row is marked as check I's: a held run cannot take check I; %s", where)
	}
	// 5. Slice 1 is refused for the window, and the wait ends at its original deadline with the update applied once.
	if !r.suspended {
		t.Errorf("the first Execute completed: slice 1 should have been refused for the window and suspended")
	}
	if last5 := r.out[len(r.out)-1]; last5.EventType != EventTypeAwaitSignals || last5.TimeoutMs != eventRecheckDelayMs(1) {
		t.Errorf("the held execute's last row is %v with TimeoutMs %d, want await_signals of the next slice (%d)", last5.EventType, last5.TimeoutMs, eventRecheckDelayMs(1))
	}
	if n := r.counter(t, "cleat_resident_refusals_total", `kind="signals"`, `reason="window"`); n != 1 {
		t.Errorf("refusals{window}=%d, want 1 (slice 1 is longer than the 10 s window)", n)
	}
	heldAssertHeldEnd(t, tl, where)
}

// heldAssertHeldEnd: the held execute's wait ends at its original deadline and the update was applied once (rows b, c and e share it).
func heldAssertHeldEnd(t *testing.T, tl heldTail, where string) {
	t.Helper()
	last := tl.wakes[len(tl.wakes)-1]
	if d := last.V - tl.budgetMs; d < 0 || d > last.Eps+uwfeInSliceMargin+uwfeEpsLimitMs {
		t.Errorf("the wait returned at V=%d, the original deadline is +%d (off by %d): an update must not move the wait's end; %s", last.V, tl.budgetMs, d, where)
	}
	if !strings.Contains(tl.w.result, `"failed":true`) || !strings.Contains(tl.w.result, `"n":1`) {
		t.Errorf("the result is %q, want a timed-out wait with the update applied once", tl.w.result)
	}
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

// TestTheHeldRunsHistoryReplaysToTheParkedControlsResult is (d): the history a HELD run writes, replayed by the harness's tail, reaches the same result as the
// PARKED control that took the same update, and the update is delivered once. cleat#4750 moves WHEN the held run takes the update, not the rows it writes, so this
// is the property that says a history recorded before the fix and one recorded after replay the same way — and it is the reason mechanism (A) was chosen over a
// refusal-plus-replay, which would have written a MARKED delivery the parked path does not.
//
// MUTANT: make the held path write check I's MARKED update_received (the refusal mechanism's shape) -> the replay's pollOverWait/Decode no longer matches, and the
// unmarked-or-once assertions below are red.
func TestTheHeldRunsHistoryReplaysToTheParkedControlsResult(t *testing.T) {
	wasm, rt, wt := uwfeSetup(t)
	held := startHeldUwfe(t, wasm, rt, wt, true)
	held.waitHeld(t)
	at := held.heldObservedMs + 1000
	time.Sleep(time.Until(held.t0.Add(time.Duration(at) * time.Millisecond)))
	held.us.add(heldUpdateInfo())
	held.waitDone(t, "the held execute to take the update")
	heldTailRun := held.tail(t, nil)

	parked := startHeldUwfe(t, wasm, rt, wt, false)
	parked.waitDone(t, "the parked first Execute")
	parkedTail := parked.tail(t, []heldEv{{2000, uwfeKindUpdate, true}})

	for _, r := range []struct {
		name       string
		tl         heldTail
		wantMarked bool // the parked control's update interrupts the slice it is waiting in (check I's mark); a held run's is check F's, unmarked
	}{
		{"held", heldTailRun, false},
		{"parked", parkedTail, true},
	} {
		if n := heldCountType(r.tl.w.hist, EventTypeUpdateReceived); n != 1 {
			t.Errorf("%s: %d update_received rows after the replay, want 1: the update must be delivered once", r.name, n)
		} else if i := uwfeIndexOf(r.tl.w.hist, EventTypeUpdateReceived); r.tl.w.hist[i].UpdateInterruptsWait != r.wantMarked {
			t.Errorf("%s: the update_received row is marked=%v, want %v (each path's own mechanism, replayed unchanged)", r.name, r.tl.w.hist[i].UpdateInterruptsWait, r.wantMarked)
		}
		if !strings.Contains(r.tl.w.result, `"n":1`) {
			t.Errorf("%s: the result is %q, want the update applied once", r.name, r.tl.w.result)
		}
	}
	if heldTailRun.w.result != parkedTail.w.result {
		t.Errorf("the held run's replayed history ended %q and the parked control's ended %q, want the same result", heldTailRun.w.result, parkedTail.w.result)
	}
	t.Logf("held replayed result %q; parked result %q; held tail wakes %d, parked tail wakes %d", heldTailRun.w.result, parkedTail.w.result, len(heldTailRun.wakes), len(parkedTail.wakes))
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
