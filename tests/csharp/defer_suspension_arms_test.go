//go:build cgo

package csharp

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// More arms of the defer-suspension rule (ABI.md section 2.10c, cleat#4183) for the C# SDK, beside the shared fixture's arms in
// defer_suspension_rule_test.go. The fixtures are in packages/cleat-csharp/conformance/GroupDefer.cs.
//
//   - TestCSharpDeferSuspensionRuleErrorPath: R1 when the body THREW (EntryHost.Run's generic catch runs the guest drain).
//   - TestCSharpDeferSuspensionRuleAwaitSignals: R1 for a second suspension kind, a signal wait, with the wake's delivery proven.
//   - the O2 test: a defer body that catches its own suspension and calls again (outside the rule; the SDK keeps no latch).
//   - the pending-child test: a pending-child await inside the guest's drain (R1: the await answers err(suspended) and the drain stops,
//     cleat#5185; it was O1, answered with a value, until then).
//
// Every arm logs a bracketed precondition line, then its observation, before any assertion, so a run that measured nothing says so.

const deferThrowMessage = "defer-suspension-rule: the body throws after its call, on purpose"

func runCSDeferArm(t *testing.T, name, pre, entry string, r entryRun) csDeferSuspensionArm {
	t.Helper()
	res := runConformanceEntry(t, entry, r)
	a := csDeferSuspensionArm{Name: name, Pre: pre, Res: res, Ops: opNames(res)}
	if res.Result != "" {
		var v any
		if json.Unmarshal([]byte(res.Result), &v) == nil {
			a.Result = v
		}
	}
	t.Logf("%s err=%v suspended=%t reason=%q result=%s ops=%v history=%d", a.Pre, a.Res.Err, a.Res.Suspended != nil, a.reason(), a.Res.Result, a.Ops, len(res.History))
	return a
}

func hourOn() engine.EngineOption {
	return engine.WithClock(func() int64 { return time.Now().Add(time.Hour).UnixMilli() })
}

func nonNil(h []engine.EventRecord) []engine.EventRecord {
	if h == nil {
		return []engine.EventRecord{}
	}
	return h
}

// R1 on the error path. The body calls work/body and THROWS, so the SDK's generic catch runs the guest drain. That drain must stop at
// NEWER's sleep (G1: ops [body newer_before], suspended, reason cleat_sleep(60000ms)); the wake finishes NEWER, runs OLDER, and returns
// the replayed body's error (G2). G1's error is logged and not asserted: the engine reports a recorded suspension rather than the error
// that came with it (engine/executor.go), so G1 cannot show what the wrapper returned. H is logged and not asserted: in a defer phase
// the body's call is refused before the throw, so H takes the path TestCSharpDeferSuspensionRule asserts.
func TestCSharpDeferSuspensionRuleErrorPath(t *testing.T) {
	const entry = "defer_suspends_in_drain_then_throws"
	const wf = "wf-defer-suspension-rule-threw-g"
	runCSDeferArm(t, "H", "[arm=H sdk=csharp entry="+entry+" wf=wf-defer-suspension-rule-threw-h defer_phase=yes history=0 clock=real]", entry,
		entryRun{WorkflowID: "wf-defer-suspension-rule-threw-h", Options: []engine.EngineOption{engine.WithDeferPhase()}})
	g1 := runCSDeferArm(t, "G1", "[arm=G1 sdk=csharp entry="+entry+" wf="+wf+" defer_phase=no history=0 clock=real]", entry, entryRun{WorkflowID: wf})
	if len(g1.Ops) < 2 || g1.Ops[0] != "body" || g1.Ops[1] != "newer_before" || g1.Res.Suspended == nil {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): G1 ops = %v suspended=%t, want them to start %v and G1 to suspend: the body did not run or NEWER never reached its sleep, so the drain under test was never reached",
			g1.Ops, g1.Res.Suspended != nil, deferSuspensionWantG1)
	}
	hist := nonNil(g1.Res.History)
	g2 := runCSDeferArm(t, "G2", fmt.Sprintf("[arm=G2 sdk=csharp entry=%s wf=%s defer_phase=no history=%d clock=+1h]", entry, wf, len(hist)), entry,
		entryRun{WorkflowID: wf, Replay: hist, Options: []engine.EngineOption{hourOn()}})

	if g1.Res.Err != nil {
		t.Errorf("csharp arm G1 (R1, error path): err = %v, want nil (the engine reports the recorded suspension, not the thrown error)", g1.Res.Err)
	}
	if !slices.Equal(g1.Ops, deferSuspensionWantG1) {
		msg := ""
		if len(g1.Ops) > len(deferSuspensionWantG1) {
			msg = ": the guest drain after a thrown body continued past the suspending body"
		}
		t.Errorf("csharp arm G1 (R1, error path): ops = %v, want %v%s", g1.Ops, deferSuspensionWantG1, msg)
	}
	if g1.reason() != deferSuspensionWantReason {
		t.Errorf("csharp arm G1 (R1, error path): reason = %q, want %q", g1.reason(), deferSuspensionWantReason)
	}
	if g2.Res.Suspended != nil || g2.Res.Err == nil || !strings.Contains(g2.Res.Err.Error(), deferThrowMessage) {
		t.Errorf("csharp arm G2 (R1, error path): suspended=%t err=%v, want no suspension and the body's error", g2.Res.Suspended != nil, g2.Res.Err)
	}
	if !slices.Equal(g2.Ops, deferSuspensionWantG2) {
		t.Errorf("csharp arm G2 (R1, error path): ops = %v, want %v", g2.Ops, deferSuspensionWantG2)
	}
	if all := append(slices.Clone(g1.Ops), g2.Ops...); !slices.Equal(all, deferSuspensionWantAll) {
		t.Errorf("csharp arms G1+G2 (R1, error path): ops = %v, want %v: each call once across the two segments", all, deferSuspensionWantAll)
	}
}

// R1 for a second suspension kind: NEWER waits on a signal (up to an hour) instead of sleeping. G1 must stop at the wait; the wake G2
// runs on the REAL clock with a store that now holds the signal, so a missing delivery re-suspends instead of timing out. Delivery is
// proven three ways (the request newer_after carried, the signal_received row, the drained queue) and G2-neg, the same wake with an
// empty store, must suspend again: if it completed, the G2 checks could not tell a signal from a timeout. H pins the engine's answer to a
// signal wait inside a host drain (the timeout word), which is why R2's trigger does not occur for a signal wait.
func TestCSharpDeferSuspensionRuleAwaitSignals(t *testing.T) {
	const entry = "defer_awaits_signal_in_drain"
	const wf = "wf-defer-suspension-rule-signal-g"
	const wantSignalReason = `await_signals(["approve"], 3600000ms)`
	sigOpts := func(s *fakeSignalStore) []engine.EngineOption {
		return []engine.EngineOption{engine.WithSignalStore(s)}
	}

	h := runCSDeferArm(t, "H", "[arm=H sdk=csharp entry="+entry+" wf=wf-defer-suspension-rule-signal-h defer_phase=yes history=0 clock=real store=empty]", entry,
		entryRun{WorkflowID: "wf-defer-suspension-rule-signal-h", Options: append(sigOpts(newFakeSignalStore()), engine.WithDeferPhase())})
	g1 := runCSDeferArm(t, "G1", "[arm=G1 sdk=csharp entry="+entry+" wf="+wf+" defer_phase=no history=0 clock=real store=empty]", entry,
		entryRun{WorkflowID: wf, Options: sigOpts(newFakeSignalStore())})
	if g1.Res.Suspended == nil || len(g1.Ops) < 2 || g1.Ops[0] != "body" || g1.Ops[1] != "newer_before" {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): G1 suspended=%t ops=%v, want a suspension after [body newer_before]: the signal wait was not reached", g1.Res.Suspended != nil, g1.Ops)
	}
	hist := nonNil(g1.Res.History)

	store := newFakeSignalStore()
	store.pending("approve", `{"ok":true}`)
	g2 := runCSDeferArm(t, "G2", fmt.Sprintf("[arm=G2 sdk=csharp entry=%s wf=%s defer_phase=no history=%d clock=real store=approve-pending]", entry, wf, len(hist)), entry,
		entryRun{WorkflowID: wf, Replay: hist, Options: sigOpts(store)})
	neg := runCSDeferArm(t, "G2-neg", fmt.Sprintf("[arm=G2-neg sdk=csharp entry=%s wf=%s defer_phase=no history=%d clock=real store=empty]", entry, wf, len(hist)), entry,
		entryRun{WorkflowID: wf, Replay: hist, Options: sigOpts(newFakeSignalStore())})

	// H: the host drain continues past the signal wait, which the engine answers with the timeout word, and OLDER still runs. The
	// suspension is the one the wait recorded. This pins the engine's in-drain answer, not R2: no unwinding reaches the drain here.
	var hAfter []recordedCall
	for _, c := range h.Res.Calls {
		if c.Operation == "newer_after" {
			hAfter = append(hAfter, c)
		}
	}
	t.Logf("H newer_after calls: %+v", hAfter)
	if !slices.Equal(h.Ops, []string{"newer_before", "newer_after", "older"}) || h.Res.Err != nil || h.Res.Suspended == nil || !strings.Contains(h.reason(), "await_signals") {
		t.Errorf("csharp arm H (signal wait, in-drain timeout answer): ops=%v err=%v suspended=%t reason=%q, want [newer_before newer_after older], no error and the wait's suspension",
			h.Ops, h.Res.Err, h.Res.Suspended != nil, h.reason())
	}
	if len(hAfter) != 1 || !strings.Contains(hAfter[0].Request, `"timed_out":true`) {
		t.Errorf("csharp arm H (signal wait, in-drain timeout answer): newer_after calls = %+v, want one whose request carries timed_out true (the host drain's answer to a wait)", hAfter)
	}

	// G1 (R1).
	if !slices.Equal(g1.Ops, deferSuspensionWantG1) {
		t.Errorf("csharp arm G1 (R1, signal wait): ops = %v, want %v (a guest drain must stop at the suspending wait)", g1.Ops, deferSuspensionWantG1)
	}
	if g1.Res.Err != nil {
		t.Errorf("csharp arm G1 (R1, signal wait): err = %v, want nil", g1.Res.Err)
	}
	t.Logf("G1 suspension reason for a signal wait: %q", g1.reason())
	if g1.reason() != wantSignalReason {
		t.Errorf("csharp arm G1 (R1, signal wait): reason = %q, want %q", g1.reason(), wantSignalReason)
	}

	// Negative control: with no signal the wake must suspend again at the same wait.
	if neg.Res.Suspended == nil || slices.Contains(neg.Ops, "newer_after") {
		t.Fatalf("CONTROL FAILED: the wake with an EMPTY store suspended=%t ops=%v, want a suspension and no newer_after; if it completes, the delivery checks below cannot tell a signal from a timeout",
			neg.Res.Suspended != nil, neg.Ops)
	}

	// G2: delivery proven three ways.
	var req struct {
		Name     string `json:"name"`
		TimedOut bool   `json:"timed_out"`
	}
	var after []recordedCall
	for _, c := range g2.Res.Calls {
		if c.Operation == "newer_after" {
			after = append(after, c)
		}
	}
	if len(after) != 1 || json.Unmarshal([]byte(after[0].Request), &req) != nil || req.Name != "approve" || req.TimedOut {
		t.Errorf("csharp arm G2 (R1, signal wait): newer_after calls = %+v, want one whose request is {\"name\":\"approve\",\"timed_out\":false}", after)
	}
	received := false
	for _, e := range g2.Res.History {
		if e.EventType == engine.EventTypeSignalReceived && e.SignalName == "approve" {
			received = true
		}
	}
	if !received {
		t.Errorf("csharp arm G2 (R1, signal wait): no signal_received row for approve in the wake's history")
	}
	store.mu.Lock()
	left := len(store.queues["approve"])
	store.mu.Unlock()
	if left != 0 {
		t.Errorf("csharp arm G2 (R1, signal wait): %d approve signal(s) still queued, want the wake to have consumed it", left)
	}
	if g2.Res.Err != nil || g2.Res.Suspended != nil {
		t.Errorf("csharp arm G2 (R1, signal wait): err=%v suspended=%t, want a completed run", g2.Res.Err, g2.Res.Suspended != nil)
	}
	if !slices.Equal(g2.Ops, deferSuspensionWantG2) {
		t.Errorf("csharp arm G2 (R1, signal wait): ops = %v, want %v", g2.Ops, deferSuspensionWantG2)
	}
	if g2.Result == nil || fmt.Sprint(g2.Result) != fmt.Sprint(deferSuspensionWantResult) {
		t.Errorf("csharp arm G2 (R1, signal wait): result = %s, want %v", g2.Res.Result, deferSuspensionWantResult)
	}
}

// O2 (ABI.md section 2.10c, outside the rule): NEWER catches the CleatSuspendException its own sleep raised and calls again. The C# SDK
// keeps no latch (Exceptions.cs), so what is pinned is what the engine does with that later call: it reaches the host in both drains
// (a call inside a drain that began before the suspension is exempt, ABI.md section 2.10), and the drain then carries on. G1 is the
// guest drain, H the host drain. If this changes, the SDK has gained a latch or the engine has changed its exemption: rename the test.
func TestCSharpADeferBodyThatCatchesItsSuspensionCallsAgainAndTheCallReachesTheHost(t *testing.T) {
	const entry = "defer_body_catches_its_suspension"
	h := runCSDeferArm(t, "H", "[arm=H sdk=csharp entry="+entry+" wf=wf-defer-suspension-o2-h defer_phase=yes history=0 clock=real]", entry,
		entryRun{WorkflowID: "wf-defer-suspension-o2-h", Options: []engine.EngineOption{engine.WithDeferPhase()}})
	g1 := runCSDeferArm(t, "G1", "[arm=G1 sdk=csharp entry="+entry+" wf=wf-defer-suspension-o2-g defer_phase=no history=0 clock=real]", entry,
		entryRun{WorkflowID: "wf-defer-suspension-o2-g"})
	if g1.Res.Suspended == nil || !slices.Contains(g1.Ops, "newer_before") {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): G1 suspended=%t ops=%v: NEWER never reached its sleep", g1.Res.Suspended != nil, g1.Ops)
	}
	wantG1 := []string{"body", "newer_before", "after_catch", "newer_after", "older"}
	wantH := []string{"newer_before", "after_catch", "newer_after", "older"}
	if !slices.Equal(g1.Ops, wantG1) || g1.Res.Err != nil || g1.reason() != deferSuspensionWantReason {
		t.Errorf("csharp arm G1 (O2): ops=%v err=%v reason=%q, want %v, no error and %q", g1.Ops, g1.Res.Err, g1.reason(), wantG1, deferSuspensionWantReason)
	}
	if !slices.Equal(h.Ops, wantH) || h.Res.Err != nil || h.reason() != deferSuspensionWantReason {
		t.Errorf("csharp arm H (O2): ops=%v err=%v reason=%q, want %v, no error and %q", h.Ops, h.Res.Err, h.reason(), wantH, deferSuspensionWantReason)
	}
}

// The guest's own drain, whose defer B awaits a child that has not finished (ABI.md section 2.10c; O1 until cleat#5185, when the await began
// answering err(suspended) in a drain). Two segments, as the worker runs a suspended workflow: segment 1 executes with the child running;
// segment 2 replays segment 1's history after the child finished. In-memory history and a fake child store: the database rows and chain
// verification that cleat#4537 measured for Python are NOT measured here.
type csChildRun struct {
	seg1, seg2  csDeferSuspensionArm
	pendingStep int // the empty await_child step after segment 1, or -1
	rowsAfter   int // rows after it
	drainRows   int // of those, how many are in a defer phase
	answered    bool
}

func runCSPendingChild(t *testing.T, entry, wf string) csChildRun {
	t.Helper()
	const pending = "run-pending"
	input := `{"pending":"` + pending + `"}`
	var r csChildRun
	r.seg1 = runCSDeferArm(t, "seg1", "[arm=seg1 sdk=csharp entry="+entry+" wf="+wf+" history=0 child=running store=memory]", entry,
		entryRun{WorkflowID: wf, Input: input, Options: withChildren(newFakeChildStore())})
	r.pendingStep = -1
	for _, e := range r.seg1.Res.History {
		if e.EventType == engine.EventTypeAwaitChild && e.Response == "" && e.Err == "" && r.pendingStep < 0 {
			r.pendingStep = e.Step
		}
	}
	if r.pendingStep >= 0 {
		for _, e := range r.seg1.Res.History {
			if e.Step > r.pendingStep {
				r.rowsAfter++
				if e.InDeferPhase {
					r.drainRows++
				}
			}
		}
	}
	done := newFakeChildStore()
	done.finish(pending, `{"ok":true}`)
	hist := nonNil(r.seg1.Res.History)
	r.seg2 = runCSDeferArm(t, "seg2", fmt.Sprintf("[arm=seg2 sdk=csharp entry=%s wf=%s history=%d child=finished store=memory]", entry, wf, len(hist)), entry,
		entryRun{WorkflowID: wf, Input: input, Replay: hist, Options: withChildren(done)})
	for _, e := range r.seg2.Res.History {
		if e.Step == r.pendingStep && e.EventType == engine.EventTypeAwaitChild && strings.Contains(e.Response, `"ok":true`) {
			r.answered = true
		}
	}
	t.Logf("[entry=%s pendingStep=%d rowsAfter=%d drainRows=%d answered=%t]", entry, r.pendingStep, r.rowsAfter, r.drainRows, r.answered)
	return r
}

// If this test goes red because seg1 ran B's call or A, the pending await no longer stops the drain (the await answered a value, or the SDK
// swallowed CleatSuspendException); if seg2's ops are no longer [B A], the wake no longer runs the drain's defers once each. Rename it after
// the new outcome.
func TestCSharpAGuestDrainStopsAtAPendingChildAwaitAndFinishesOnTheWake(t *testing.T) {
	// Control first: the ordinary wake, the pending row last. It must answer the row and run the side effect, or the drain case below
	// could not show that the finished child was seen.
	ctl := runCSPendingChild(t, "defer_await_child_pending_control", "wf-defer-suspension-o1-control")
	if ctl.seg1.Res.Err != nil || ctl.seg1.Res.Suspended == nil || ctl.pendingStep < 0 || ctl.rowsAfter != 0 {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): the control did not suspend with its empty await_child row last (err=%v suspended=%t pendingStep=%d rowsAfter=%d)",
			ctl.seg1.Res.Err, ctl.seg1.Res.Suspended != nil, ctl.pendingStep, ctl.rowsAfter)
	}
	if ctl.seg2.Res.Err != nil || ctl.seg2.Res.Suspended != nil || !ctl.answered || !slices.Equal(ctl.seg2.Ops, []string{"side_effect"}) {
		t.Fatalf("CONTROL FAILED: the ordinary wake err=%v suspended=%t answered=%t ops=%v, want a completed run that answered the pending row and ran [side_effect], so a result on the drain shape would mean nothing",
			ctl.seg2.Res.Err, ctl.seg2.Res.Suspended != nil, ctl.answered, ctl.seg2.Ops)
	}

	d := runCSPendingChild(t, "defer_drain_awaits_a_pending_child", "wf-defer-suspension-o1-drain")
	if d.pendingStep < 0 || d.rowsAfter != 0 || d.drainRows != 0 {
		t.Fatalf("PRECONDITION FAILED (UNMEASURED): segment 1 left no empty await_child row as its LAST row (pendingStep=%d rowsAfter=%d drainRows=%d, want a row with none after it): "+
			"a drain that ran on would have recorded B's and A's calls behind it", d.pendingStep, d.rowsAfter, d.drainRows)
	}
	if !d.answered {
		t.Fatalf("UNMEASURED: the wake did not answer the pending row over with the finished child's result, so [B A] would not show that the finished child was seen")
	}
	// Segment 1: the drain STOPPED at the pending await (err(suspended), R1): only the body's call ran, and the segment is recorded as
	// suspended on the child.
	if d.seg1.Res.Err != nil || d.seg1.Res.Suspended == nil || d.seg1.reason() != "await_child(run-pending)" || !slices.Equal(d.seg1.Ops, []string{"body"}) {
		t.Errorf("csharp seg1: err=%v suspended=%t reason=%q ops=%v, want a suspension on the child after [body] alone", d.seg1.Res.Err, d.seg1.Res.Suspended != nil, d.seg1.reason(), d.seg1.Ops)
	}
	// Segment 2: the wake replays the body, answers the pending row, runs B's call and then A's (each once), and the replayed body's error
	// comes back.
	if !slices.Equal(d.seg2.Ops, []string{"B", "A"}) {
		t.Errorf("csharp seg2: ops = %v, want [B A]: the wake runs each defer once", d.seg2.Ops)
	}
	if d.seg2.Res.Suspended != nil || d.seg2.Res.Err == nil || !strings.Contains(d.seg2.Res.Err.Error(), deferThrowMessage) {
		t.Errorf("csharp seg2: suspended=%t err=%v, want no suspension and the body's error", d.seg2.Res.Suspended != nil, d.seg2.Res.Err)
	}
}
