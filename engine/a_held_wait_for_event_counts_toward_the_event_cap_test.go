package engine

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// cleat#5108. A WaitForEvent that is HELD (its await slice parks and the run keeps its worker, so nothing suspends and nothing is appended to
// event_count) wrote plugin_call, await_signals and signal_received rows that no counter saw, so --max-quota-events could not stop a run that grew
// its wait state without bound. The loop's claims, slices and deliveries now count toward the cap, and the cap refuses the NEXT claim or slice.
//
// These rows need no database: a scripted wake source stands in for the park, and every held row asserts that nothing suspended between holds, so a
// row whose wait suspended (where the cap never applies, because the segment ended) fails instead of passing for the wrong reason.

// quotaSignals is a signal store a wake can add deliveries to. PollSignal does not consume and ConsumeSignal does, as the real store does.
type quotaSignals struct {
	mu    sync.Mutex
	q     []SignalDelivery
	next  int64
	names string
}

func (h *quotaSignals) add(name, payload string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	h.q = append(h.q, SignalDelivery{ID: h.next, Payload: payload})
	h.names = name
}
func (h *quotaSignals) DeliverSignal(context.Context, string, string, string) error { return nil }
func (h *quotaSignals) PollSignal(_ context.Context, _, name string) (SignalDelivery, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.q) > 0 && name == h.names {
		return h.q[0], true, nil
	}
	return SignalDelivery{}, false, nil
}
func (h *quotaSignals) ConsumeSignal(_ context.Context, _ string, id int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i := range h.q {
		if h.q[i].ID == id {
			h.q = append(h.q[:i], h.q[i+1:]...)
			break
		}
	}
	return nil
}
func (h *quotaSignals) PollCancellation(context.Context, string) (bool, string, error) {
	return false, "", nil
}

type quotaHeldRun struct {
	s       *execSession
	counter *eventClaimCounter
	ws      *scriptedWake
	signals *quotaSignals
	clock   int64
	start   int64
	// holds counts the wakes the source answered with a hold (parkDeadline or parkWoke), and heldSuspended is set if the run had suspended at any of them.
	holds         int
	heldSuspended bool
}

// newQuotaHeldRun is a session at its frontier (or replaying hist) whose await slices PARK. onWake decides each wake; a nil one answers parkDeadline for the
// first maxHolds wakes (the clock moved to the slice's deadline, so the slice reports the timeout the loop re-claims on) and parkRefused after, so a
// mutant that stops the cap cannot hang the package: the run then parks and suspends.
func newQuotaHeldRun(t *testing.T, capN int, hist []EventRecord, seed int, outputs []string, onWake func(r *quotaHeldRun, i int, req parkRequest) parkOutcome, opts ...EngineOption) *quotaHeldRun {
	t.Helper()
	r := &quotaHeldRun{counter: &eventClaimCounter{outputs: outputs}, signals: &quotaSignals{}, clock: idleWaitStartMs}
	r.s = waitForEventSession(t, r.counter, hist, len(hist) > 0)
	r.s.nowMs = r.clock
	r.s.eventCount = seed
	r.s.originalInput = `{"order":"o-1"}`
	r.start = r.clock
	engOpts := []EngineOption{WithClock(func() int64 { return r.clock }), WithSignalStore(r.signals)}
	if capN > 0 {
		engOpts = append(engOpts, WithMaxQuotaEvents(capN))
	}
	for _, o := range append(engOpts, opts...) {
		o(r.s.engine)
	}
	const maxHolds = 12
	r.ws = &scriptedWake{answer: func(i int, req parkRequest) parkOutcome {
		if onWake != nil {
			out := onWake(r, i, req)
			if out != parkRefused {
				r.holds++
				r.heldSuspended = r.heldSuspended || r.s.suspendErr != nil
			}
			return out
		}
		if i >= maxHolds {
			return parkRefused
		}
		r.holds++
		r.heldSuspended = r.heldSuspended || r.s.suspendErr != nil
		r.clock = req.DeadlineMs
		return parkDeadline
	}}
	r.s.engine.wakeSource = r.ws
	return r
}

// wait runs one WaitForEvent of timeoutMs and returns its packed word and the message it left in the guest's buffer.
func (r *quotaHeldRun) wait(timeoutMs int64) (word int64, msg string) {
	buf := make([]byte, 512)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	word = r.s.WaitForEvent(ctx, nil, "webhook-ingest", "await_webhook", "{}", `["__evt:payment"]`, timeoutMs, 0, 400)
	return word, string(buf[:uint32(uint64(word)>>40)])
}

func quotaTypes(h []EventRecord) string {
	parts := make([]string, len(h))
	for i, r := range h {
		switch r.EventType {
		case EventTypePluginCall:
			parts[i] = "pc"
		case EventTypeAwaitSignals:
			parts[i] = "aw"
		case EventTypeSignalReceived:
			parts[i] = "sr"
		case EventTypeContinueAsNew:
			parts[i] = "can"
		default:
			parts[i] = string(r.EventType)
		}
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// quotaOwedDeadline is the deadline the continue_as_new at the end of h owes the successor, or an error if it owes none.
func quotaOwedDeadline(h []EventRecord) (int64, error) {
	if len(h) == 0 || h[len(h)-1].EventType != EventTypeContinueAsNew {
		return 0, fmt.Errorf("the history does not end in a continue_as_new: %s", quotaTypes(h))
	}
	owed, ok := parseWaitDeadlineCarry(h[len(h)-1].WaitDeadlinesOwed)
	if !ok || len(owed) != 1 {
		return 0, fmt.Errorf("WaitDeadlinesOwed = %q, want exactly one entry", h[len(h)-1].WaitDeadlinesOwed)
	}
	return owed[0].DeadlineMs, nil
}

func (r *quotaHeldRun) mustBeCleanStop(t *testing.T, wantHistory string) {
	t.Helper()
	if got := quotaTypes(r.s.history); got != wantHistory {
		t.Fatalf("history = %s, want %s", got, wantHistory)
	}
	if !r.s.autoContinueAsNewTriggered || r.s.suspendErr == nil {
		t.Fatalf("the cap did not continue the run as new: triggered=%v suspendErr=%v", r.s.autoContinueAsNewTriggered, r.s.suspendErr)
	}
	if r.heldSuspended {
		t.Fatal("the run had already suspended at a hold: the cap is not what ended it")
	}
	if len(r.s.stepViolations) != 0 {
		t.Fatalf("step spec violations: %v", r.s.stepViolations)
	}
	if d, err := quotaOwedDeadline(r.s.history); err != nil || d != r.start+7_200_000 {
		t.Fatalf("owed deadline = %d (%v), want the ORIGINAL %d", d, err, r.start+7_200_000)
	}
}

// H1: a held wait that reaches the cap at a SLICE. Cap 5: claim, slice, claim, slice, claim (5 counted), and the next slice is refused.
func TestAHeldWaitForEventIsRefusedAtTheCapAtItsNextSlice(t *testing.T) {
	r := newQuotaHeldRun(t, 5, nil, 0, nil, nil)
	word, _ := r.wait(7_200_000)
	if word != callSuspendSentinel {
		t.Fatalf("word = %#x, want the stop %#x", word, callSuspendSentinel)
	}
	if r.counter.calls != 3 || r.holds != 2 {
		t.Fatalf("claims = %d, holds = %d, want 3 and 2", r.counter.calls, r.holds)
	}
	r.mustBeCleanStop(t, "[pc,aw,pc,aw,pc,can]")
	if r.s.eventCount != 5 {
		t.Fatalf("eventCount = %d, want 5 (the continue_as_new is not a counted record)", r.s.eventCount)
	}

	// CONTROL: no cap configured. The same wait runs to its hold limit and PARKS (suspends); nothing continues as new.
	c := newQuotaHeldRun(t, 0, nil, 0, nil, nil)
	c.wait(7_200_000)
	if c.s.autoContinueAsNewTriggered || c.counter.calls <= 3 || c.s.suspendErr == nil {
		t.Fatalf("control (no cap): triggered=%v claims=%d suspendErr=%v, want no continue-as-new, more than 3 claims, and a park at the end", c.s.autoContinueAsNewTriggered, c.counter.calls, c.s.suspendErr)
	}
	for _, rec := range c.s.history {
		if rec.EventType == EventTypeContinueAsNew {
			t.Fatalf("control: a continue_as_new was recorded with no cap: %s", quotaTypes(c.s.history))
		}
	}
}

// H2: a held wait that reaches the cap at a CLAIM. Cap 4: claim, slice, claim, slice (4 counted), and the next CLAIM is refused before the function runs.
func TestAHeldWaitForEventIsRefusedAtTheCapAtItsNextClaimAndTheFunctionIsNotCalled(t *testing.T) {
	r := newQuotaHeldRun(t, 4, nil, 0, nil, nil)
	word, msg := r.wait(7_200_000)
	if byte(word>>8) != callErrorUnknown || byte(word) != 1 || msg != eventCapCallError {
		t.Fatalf("word = %#x msg = %q, want the durable-call error word and %q", word, msg, eventCapCallError)
	}
	if r.counter.calls != 2 {
		t.Fatalf("the claim function ran %d times, want 2: it must NOT be called at the cap (its event would be consumed and its record refused)", r.counter.calls)
	}
	r.mustBeCleanStop(t, "[pc,aw,pc,aw,can]")
}

// H4: wakes that bring a delivery but whose claim finds nothing. The delivery is a signal_received row, and it counts.
func TestAHeldWaitForEventCountsEachDeliveryItConsumes(t *testing.T) {
	r := newQuotaHeldRun(t, 6, nil, 0, nil, func(r *quotaHeldRun, i int, req parkRequest) parkOutcome {
		if i > 6 {
			return parkRefused
		}
		r.signals.add(`__evt:payment`, "p")
		return parkWoke
	})
	r.wait(7_200_000)
	if r.counter.calls != 2 {
		t.Fatalf("claims = %d, want 2", r.counter.calls)
	}
	r.mustBeCleanStop(t, "[pc,aw,sr,pc,aw,sr,can]")
}

// P1: a run whose count already IS the cap, with no wake source at all (it would park). The claim is refused before the function runs, so the event a
// successor will wait for is not taken by a predecessor that can no longer record it.
func TestAWaitForEventAtTheCapDoesNotCallTheClaimFunction(t *testing.T) {
	r := newQuotaHeldRun(t, 3, nil, 3, []string{`{"found":true,"payload":"X"}`}, nil)
	r.s.engine.wakeSource = nil
	word, msg := r.wait(60_000)
	if r.counter.calls != 0 {
		t.Fatalf("the claim function ran %d times at the cap, want 0", r.counter.calls)
	}
	if byte(word>>8) != callErrorUnknown || msg != eventCapCallError || strings.Contains(msg, "X") {
		t.Fatalf("word = %#x msg = %q: the scripted output reached the guest, or the answer is not the cap's", word, msg)
	}
	if got := quotaTypes(r.s.history); got != "[can]" || !r.s.autoContinueAsNewTriggered || len(r.s.stepViolations) != 0 {
		t.Fatalf("history = %s triggered=%v violations=%v, want [can] and a continue-as-new", got, r.s.autoContinueAsNewTriggered, r.s.stepViolations)
	}
}

// R1: replay adds nothing. The history [claim(nothing), slice] is two counted rows that the seed (2) already holds. Had replay counted them again the
// count would be 4 and the frontier claim would be refused at cap 3.
func TestAReplayedWaitForEventAddsNothingToTheCount(t *testing.T) {
	old := idleWaitStartMs - 10_000
	hist := []EventRecord{
		pluginClaimRecord(0, `{"found":false}`),
		{Step: 1, EventType: EventTypeAwaitSignals, SignalNames: `["__evt:payment"]`, TimeoutMs: 6000, TimestampMs: old},
	}
	r := newQuotaHeldRun(t, 3, hist, 2, nil, nil)
	r.s.nowMs = old
	r.start = r.s.nowMs
	r.wait(7_200_000)
	if r.counter.calls != 1 {
		t.Fatalf("the frontier claim ran %d times, want 1: replay counted rows it did not write (count would be 4 at cap 3)", r.counter.calls)
	}
	r.mustBeCleanStop(t, "[pc,aw,pc,can]")
}

// R2: a re-invoked claim. A function that may be re-invoked on replay is called again at the frontier, its record is already in history, and it is
// neither refused at the cap nor counted a second time: the count already holds it.
func TestAReinvokedWaitForEventClaimIsNeitherRefusedNorCountedAgain(t *testing.T) {
	counter := &eventClaimCounter{}
	pr := NewPluginRegistry()
	if err := pr.RegisterWithPolicy("webhook-ingest", "await_webhook", counter.call, ReplayPolicy{Idempotent: true, SameValueOnReplay: true}, nil); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(nil, &mockCaller{}, WithPluginRegistry(pr), WithWorkflowID("wf-1"), WithMaxQuotaEvents(1))
	s := &execSession{
		engine: eng, workflowID: "wf-1", nowMs: idleWaitStartMs, originalInput: `{}`,
		deferrals: map[string]string{}, queryState: map[string]string{},
		isReplay: true, history: []EventRecord{pluginClaimRecord(0, `{"found":false}`)}, eventCount: 1,
	}
	buf := make([]byte, 512)
	word := s.WaitForEvent(contextWithRawMemBuf(context.Background(), buf), nil, "webhook-ingest", "await_webhook", "{}", `["__evt:payment"]`, 60_000, 0, 400)
	if counter.calls != 1 {
		t.Fatalf("the re-invoked claim ran %d times, want 1 (word %#x)", counter.calls, word)
	}
	if got := quotaTypes(s.history); got != "[pc,can]" || s.eventCount != 1 {
		t.Fatalf("history = %s eventCount = %d, want [pc,can] and 1: a second plugin_call row or a second count means the re-invoked claim was treated as new", got, s.eventCount)
	}
}

// R3: a stale seed. event_count is written when a segment ends, so a segment whose worker was lost leaves it short of rows that ARE in history. The count
// is raised to the history's length when replay ends; without that, this claim would see 0 of 5 used and write five more records.
func TestAWaitForEventResumedFromAStaleSeedCountsTheRowsItReplayed(t *testing.T) {
	old := idleWaitStartMs - 100_000
	hist := []EventRecord{
		pluginClaimRecord(0, `{"found":false}`),
		{Step: 1, EventType: EventTypeAwaitSignals, SignalNames: `["__evt:payment"]`, TimeoutMs: 6000, TimestampMs: old},
		pluginClaimRecord(2, `{"found":false}`),
		{Step: 3, EventType: EventTypeAwaitSignals, SignalNames: `["__evt:payment"]`, TimeoutMs: 12000, TimestampMs: old + 6000},
	}
	r := newQuotaHeldRun(t, 5, hist, 0, nil, nil)
	r.s.nowMs = old + 18_000
	r.start = r.s.nowMs
	r.wait(7_200_000)
	if r.counter.calls != 1 {
		t.Fatalf("the frontier claim ran %d times, want 1: the stale seed (0) let the run write past the cap", r.counter.calls)
	}
	r.mustBeCleanStop(t, "[pc,aw,pc,aw,pc,can]")
}

// C1: scope. The flag is the loop's alone. After a wait, a plain plugin_call and a plain timed await are neither refused nor counted at a count that is
// at the cap: counting every call is deferred (docs/design/replay-step-dispatcher.md), and a flag left set would widen it by accident.
func TestAPlainPluginCallAndTimedAwaitAfterAWaitAreNotCounted(t *testing.T) {
	r := newQuotaHeldRun(t, 1, nil, 0, []string{`{"found":true,"payload":"P"}`}, nil)
	if word, msg := r.wait(60_000); byte(word) != 0 || byte(word>>8) != 0 || !strings.Contains(msg, "P") {
		t.Fatalf("the claim that found its event answered %#x %q", word, msg)
	}
	if r.s.eventCount != 1 || r.s.waitForEventCall {
		t.Fatalf("after the wait: eventCount = %d waitForEventCall = %v, want 1 (its claim) and the flag cleared", r.s.eventCount, r.s.waitForEventCall)
	}
	buf := make([]byte, 512)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	if res := r.s.PluginCall(ctx, nil, "webhook-ingest", "await_webhook", "{}", 0, 400); byte(res) != 0 || byte(res>>8) != 0 {
		t.Fatalf("a plain plugin_call at the cap answered %#x, want it served", res)
	}
	r.s.engine.wakeSource = nil
	r.s.DurableAwaitSignals(ctx, nil, `["other"]`, 5000, 0, 100, 200, 100)
	if r.s.eventCount != 1 || r.s.autoContinueAsNewTriggered {
		t.Fatalf("eventCount = %d triggered = %v after a plain call and a plain timed await: neither is counted or refused", r.s.eventCount, r.s.autoContinueAsNewTriggered)
	}
	if got := quotaTypes(r.s.history); got != "[pc,pc,aw]" {
		t.Fatalf("history = %s, want [pc,pc,aw]", got)
	}
}
