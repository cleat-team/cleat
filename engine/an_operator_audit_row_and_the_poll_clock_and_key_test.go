package engine

// cleat#4535, the sites an operator audit row must not disturb besides the plain cursor: the polls (T3), the clock (T4), the idempotency key of a call that
// was in flight when the operator ended the run (T9), and the child awaits whose answer would be written over a pending row an audit row follows (T8).

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// T3 (i): cancel requested, run failed with history [call A], re-replayed ([A, rr]). The first poll answers TRUE and records ONE cancellation_observed; a
// replay of the resulting history answers the same and reads the store zero times.
func TestAPollAfterAReReplayAnswersTheCancelThatWasRequested(t *testing.T) {
	w := &opWorld{cancelFlipAfter: 1}
	base := opHistory(t, "call_random_call_now", &opWorld{}, nil, 1)
	h, _ := opWithAudits(base, []opInsertion{{1, adminActionReReplay}})
	s := opSession(h, w, newRecordingCaller())
	ctx := context.Background()
	if !s.skipOperatorAuditRows(ctx) {
		t.Fatal("quit")
	}
	opCall(ctx, s, "A")
	got := opPoll(ctx, s)
	if !strings.HasSuffix(got, "1") {
		t.Fatalf("the first poll after a re-replay answered %s, want cancelled (true): the poll answered nothing-here at the operator row and the run never heard the cancel", got)
	}
	var obs []EventRecord
	for _, r := range s.history {
		if r.EventType == EventTypeCancellationObserved {
			obs = append(obs, r)
		}
	}
	if len(obs) != 1 || obs[0].Step != 2 {
		t.Fatalf("recorded cancellation_observed rows %+v, want exactly one at Step 2 (after A and the audit row)", obs)
	}
	// a replay of that history: same answer, store not read
	w2 := &opWorld{}
	s2 := opSession(s.history, w2, newRecordingCaller())
	if !s2.skipOperatorAuditRows(ctx) {
		t.Fatal("quit")
	}
	opCall(ctx, s2, "A")
	if again := opPoll(ctx, s2); again != got {
		t.Errorf("a replay answered %s, the execution that wrote the history answered %s", again, got)
	}
	if w2.cancelReads != 0 {
		t.Errorf("the replay read the store %d times, want 0", w2.cancelReads)
	}
}

// T3 (ii): the ordinal case. poll1; poll2 at ONE position (the audit row at the history's end), the cancel appearing between the two polls. A replay of the
// history the first execution wrote must answer both polls as the execution did. If the skip were lazy, poll1 would sit at the audit row's position and
// poll2 at the next, and the replay would answer poll1 TRUE where the execution answered false.
func TestTheOrdinalOfAPollIsTheSameWhenTheAuditRowIsSkippedBeforeIt(t *testing.T) {
	base := opHistory(t, "call_random_call_now", &opWorld{}, nil, 1)
	h, _ := opWithAudits(base, []opInsertion{{1, adminActionReReplay}})
	ctx := context.Background()

	w := &opWorld{cancelFlipAfter: 2} // the store answers false to the first read and true to the second
	s := opSession(h, w, newRecordingCaller())
	if !s.skipOperatorAuditRows(ctx) {
		t.Fatal("quit")
	}
	opCall(ctx, s, "A")
	first := []string{opPoll(ctx, s), opPoll(ctx, s)}
	if first[0] == first[1] {
		t.Fatalf("control: the store flipped between the polls, so the answers must differ, got %v", first)
	}
	s2 := opSession(s.history, &opWorld{}, newRecordingCaller())
	if !s2.skipOperatorAuditRows(ctx) {
		t.Fatal("quit")
	}
	opCall(ctx, s2, "A")
	second := []string{opPoll(ctx, s2), opPoll(ctx, s2)}
	if first[0] != second[0] || first[1] != second[1] {
		t.Errorf("poll answers of the execution %v, of its replay %v: a poll's ordinal is counted per step position, and a skip taken inside the poll moved it", first, second)
	}
}

// T3 (iii): an update is pending and the run was re-replayed while suspended in a wait: [wait, re_replay]. The poll in front of the wait must deliver it (the
// wait row is still the last real row), and the delivery is recorded marked.
func TestAnUpdateIsDeliveredOverAWaitThatAnOperatorRowFollows(t *testing.T) {
	for _, w := range intWaits() {
		t.Run(w.name, func(t *testing.T) {
			clock := intT
			store := &fakeUpdateStore{pending: []UpdateRequestInfo{intUpdate}}
			h, _ := opWithAudits([]EventRecord{w.row}, []opInsertion{{1, adminActionReReplay}})
			s := intSession(t, h, store, &clock, w.opts()...)
			if !s.skipOperatorAuditRows(context.Background()) {
				t.Fatal("quit")
			}
			d, found := intPoll(t, s)
			if !found || d.Name != "bump" {
				t.Fatalf("the update was not delivered over the re-replayed %s wait (found=%v): the wait row was not read as the last row because an operator row follows it", w.name, found)
			}
			if n := len(s.history); n != 3 || s.history[2].EventType != EventTypeUpdateReceived || !s.history[2].UpdateInterruptsWait {
				t.Errorf("history %v, want [wait, admin_action, marked update_received]", evTypesOf(s.history))
			}
		})
	}
}

// T4 (a): call A; sleep 4s; call B, history [A@t0, re_replay@t0+10h], the clock 1 s after t0+10h. The sleep is anchored on A's timestamp, so it has
// completed (t0+4s is long past); anchored on the audit row it would wait 3 s more.
func TestASleepAfterAReReplayIsAnchoredOnTheCallBeforeTheAuditRow(t *testing.T) {
	base := opHistory(t, "call_random_call_now", &opWorld{}, nil, 1)
	base[0].TimestampMs = opT
	h, _ := opWithAudits(base, []opInsertion{{1, adminActionReReplay}})
	auditTs := h[1].TimestampMs
	eng := NewEngine(nil, newRecordingCaller(), WithClock(func() int64 { return auditTs + 1000 }), WithWorkflowID("wf-4535"))
	s := &execSession{engine: eng, workflowID: "wf-4535", nowMs: opT, deferrals: map[string]string{}, queryState: map[string]string{}, isReplay: true, history: h}
	ctx := context.Background()
	if !s.skipOperatorAuditRows(ctx) {
		t.Fatal("quit")
	}
	opCall(ctx, s, "A") // consuming A moves the cursor over the audit row behind it
	if got := s.Now(ctx); got != opT {
		t.Errorf("Now() after the skipped audit row is %d, want A's timestamp %d: the operator's clock leaked into the guest's", got, opT)
	}
	res := s.DurableSleep(ctx, nil, 4000)
	if res != packSleepResult(sleepStatusCompleted, 0) {
		t.Errorf("the sleep answered %#x, want completed: it waited from the audit row's clock (%d) and not from A's (%d)", res, auditTs, opT)
	}
	t.Logf("sleep deadline %d (A's timestamp %d + 4000), clock %d: measured delay %d ms", s.nowMs, opT, auditTs+1000, max(0, s.nowMs-(auditTs+1000)))
}

// T4 (b), a characterization and labelled as one: Random after a skip is keyed on the GUEST step, so it equals the value the same call got in the execution
// that wrote the history, and two replays agree. (The task text expected the re-replay's values to differ; this is what the code does, and why: cleat#4535 D7.)
func TestRandomAfterAnOperatorRowIsKeyedOnTheGuestStep(t *testing.T) {
	ctx := context.Background()
	base := opHistory(t, "call_random_call_now", &opWorld{}, nil, 1)
	s0 := opSession(base, &opWorld{}, newRecordingCaller())
	opCall(ctx, s0, "A")
	want := s0.Random(ctx)
	h, _ := opWithAudits(base, []opInsertion{{1, adminActionReReplay}})
	for i := 0; i < 2; i++ {
		s := opSession(h, &opWorld{}, newRecordingCaller())
		if !s.skipOperatorAuditRows(ctx) {
			t.Fatal("quit")
		}
		opCall(ctx, s, "A")
		if got := s.Random(ctx); got != want {
			t.Errorf("replay %d: Random() = %d, want %d (the value at the same guest step without the operator row)", i, got, want)
		}
	}
}

// T9: the reviewer's scenario. A call is in flight at raw step 1 (key(1)) when the operator ends the run: the history is [A, ff, rr]. The re-replayed call B
// runs at raw step 3 and must carry key(1), so a service that dedupes on it collapses the duplicate, as after a crash.
func TestACallInFlightWhenAnOperatorEndedTheRunKeepsItsKey(t *testing.T) {
	ctx := context.Background()
	base := opHistory(t, "call_random_call_now", &opWorld{}, nil, 1)
	h, _ := opWithAudits(base, []opInsertion{{1, adminActionForceFail}, {1, adminActionReReplay}})
	caller := newRecordingCaller()
	s := opSession(h, &opWorld{}, caller)
	if !s.skipOperatorAuditRows(ctx) {
		t.Fatal("quit")
	}
	opCall(ctx, s, "A")
	opCall(ctx, s, "B")
	if len(caller.keys) != 1 || caller.keys[0] != DurableCallIdempotencyKey("wf-4535", "", 1) {
		t.Errorf("B carried keys %v, want [%s]: the key of step 1, the step B had before the operator acted", caller.keys, DurableCallIdempotencyKey("wf-4535", "", 1))
	}
	if last := s.history[len(s.history)-1]; last.Step != 3 || last.Op != "B" {
		t.Errorf("B was recorded as %s at Step %d, want Step 3 (positions stay raw)", last.Op, last.Step)
	}
}

// T8 (cleat#4535, rewritten by cleat#4728): an await's own pending row followed by operator rows is READ PAST when nothing else but this call's own records
// follows (the next test), and REFUSED, with a named divergence that consumes nothing, when something else does. These are the rows that must stay refused.
// Each asserts the new text (the operator's row, the blocker's type and step, and the clause the predicate picks), stepCount 0, and that replay is still on.
func TestAPendingChildAwaitFollowedByAnOperatorRowAndSomethingElseIsRefused(t *testing.T) {
	const (
		wouldRunAgain = "the call it records would run again"
		cannotPlace   = "replay does not resume past a record it cannot place"
	)
	pend := func(id string) EventRecord { return EventRecord{EventType: EventTypeAwaitChild, RunID: id} }
	ans := func(id string) EventRecord {
		return EventRecord{EventType: EventTypeAwaitChild, RunID: id, Response: "R"}
	}
	ff := func() EventRecord { return opAuditRow(adminActionForceFail, 0) }
	rr := func() EventRecord { return opAuditRow(adminActionReReplay, 0) }
	call := EventRecord{EventType: EventTypeCall, Service: "svc", Op: "X", Response: "{}"}
	unmarked := EventRecord{EventType: EventTypeUpdateReceived, Response: "{}"}
	other := EventRecord{EventType: EventTypeSideEffect, Response: "x"}
	allPend := func(req string) EventRecord { return allRecForTightening(req, "") }
	allAns := func(req string) EventRecord {
		return allRecForTightening(req, `[{"run_id":"c1","result":"R"},{"run_id":"c2","result":"R2"}]`)
	}
	done := func(res string) ChildOutcome { return ChildOutcome{Completed: true, Result: res} }
	for _, c := range []struct {
		label   string
		call    childAwaitCall
		ids     []string
		hist    []EventRecord
		op      string // the operation the message names
		blocker EventType
		at      int
		clause  string
	}{
		{"[p, ff, X]: a body call", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), ff(), call}, adminActionForceFail, EventTypeCall, 2, wouldRunAgain},
		{"[p, X, ff]: the call comes first", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), call, ff()}, adminActionForceFail, EventTypeCall, 1, wouldRunAgain},
		{"[p, U, ff]: an unmarked update comes first", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), unmarked, ff()}, adminActionForceFail, EventTypeUpdateReceived, 1, cannotPlace},
		{"[p(c1), ff, a(c2)]: another child's answer", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), ff(), ans("c2")}, adminActionForceFail, EventTypeAwaitChild, 2, cannotPlace},
		{"[p(c1), ff, p(c2)]: another child's pending record", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), ff(), pend("c2")}, adminActionForceFail, EventTypeAwaitChild, 2, cannotPlace},
		{"[p, ff, S]: a side effect is a call's effect", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), ff(), other}, adminActionForceFail, EventTypeSideEffect, 2, wouldRunAgain},
		{"await_all [p(c1,c2), ff, a(c2,c1)]: the same ids in another order", callOfAwaitAllChildren, []string{"c1", "c2"}, []EventRecord{allPend(`["c1","c2"]`), ff(), allAns(`["c2","c1"]`)}, adminActionForceFail, EventTypeAwaitAllChildren, 2, cannotPlace},
		{"[p, ff, p, ff, X]: the call is behind two pending records", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), ff(), pend("c1"), ff(), call}, adminActionForceFail, EventTypeCall, 4, wouldRunAgain},
		// THE ROUND-2 ROW: the scan has to refuse BEFORE it consumes the first pending record, or stepCount would be 2 and the message #4285's.
		{"[p, ff, p, X]: a call behind the LIVE pending record, nothing consumed", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), ff(), pend("c1"), call}, adminActionForceFail, EventTypeCall, 3, wouldRunAgain},
		{"[p, ff, rr, X]: a call behind two operator rows", callOfAwaitChild, []string{"c1"}, []EventRecord{pend("c1"), ff(), rr(), call}, adminActionForceFail, EventTypeCall, 3, wouldRunAgain},
	} {
		t.Run(c.label, func(t *testing.T) {
			out := map[string]ChildOutcome{"c1": done("R"), "c2": done("R2")}
			want := childAwaitWant{errCode: 1, resultHas: "operator's admin_action record (operation " + c.op + ")", step: 0, replaying: true}
			runChildAwaitRow(t, childAwaitRow{name: c.label, call: c.call, ids: c.ids, hist: c.hist, outcomes: out, want: want})
			// The message names the blocker and the clause. Asserted by a second run that keeps the text.
			text := refusalTextFor(t, c.call, c.ids, c.hist, out)
			for _, need := range []string{fmt.Sprintf("the %s record at step %d", c.blocker, c.at), c.clause, "not an operator's record or one of this call's own that replay can place"} {
				if !strings.Contains(text, need) {
					t.Errorf("the refusal does not contain %q:\n  %s", need, text)
				}
			}
		})
	}
	// An operator's row expanded from a compaction carries no operation.
	t.Run("a compacted audit row names no operation", func(t *testing.T) {
		a := ff()
		a.Op = ""
		hist := []EventRecord{pend("c1"), a, call}
		text := refusalTextFor(t, callOfAwaitChild, []string{"c1"}, hist, map[string]ChildOutcome{"c1": done("R")})
		if !strings.Contains(text, "operation not recorded") {
			t.Errorf("the refusal does not say the operation was not recorded: %s", text)
		}
	})
}

// refusalTextFor replays one await over a history and returns the text the guest was given.
func refusalTextFor(t *testing.T, call childAwaitCall, ids []string, hist []EventRecord, out map[string]ChildOutcome) string {
	t.Helper()
	eng := NewEngine(nil, &mockCaller{}, WithWorkflowID("wf-child"))
	eng.childWfStore = &mockChildStore{getChildResultFn: func(_ context.Context, id string) (ChildOutcome, error) { return out[id], nil }}
	h := append([]EventRecord(nil), hist...)
	for i := range h {
		h[i].Step = i
	}
	s := &execSession{engine: eng, workflowID: "wf-child", nowMs: 1_800_000_000_000, deferrals: map[string]string{}, queryState: map[string]string{}, isReplay: true, history: h}
	buf := make([]byte, 800)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	var res int64
	if call == callOfAwaitAllChildren {
		b, _ := json.Marshal(ids)
		res = s.AwaitAllChildren(ctx, nil, string(b), 0, 700)
	} else {
		res = s.AwaitChild(ctx, nil, ids[0], 0, 700)
	}
	n := int(uint64(res) >> 32)
	if n > len(buf) {
		t.Fatalf("result %#x is past the buffer", res)
	}
	return string(buf[:n])
}

// T8 (defer segment), SYNTHETIC: a defer segment over [await pending, force_fail] with no defer row. A real run reaches this history only through a
// compacted row (without a defer row a force-fail takes the plain failed path and no segment runs: adminForceMark), and the real-store test for the segment
// is TestADeferSegmentPastAForceResolveStoresItsDrainRecord. The segment does not refuse (a divergence would leave the guest to run its defers itself, where
// every call is refused): it reads past the pending record and the audit row and re-suspends AFTER them, so no record targets the audit row's step
// (cleat#4728; before it the re-suspend was written over the pending row at step 0 and the drain's first record landed on the audit row's step).
func TestADeferSegmentPastAForceFailReSuspendsPastTheAuditRow(t *testing.T) {
	hist := []EventRecord{{EventType: EventTypeAwaitChild, RunID: "c1"}, opAuditRow(adminActionForceFail, 0)}
	for _, c := range []struct {
		label   string
		outcome ChildOutcome
		want    childAwaitWant
	}{
		{"the child is running", ChildOutcome{Completed: false},
			childAwaitWant{sentinel: true, step: 3, replaying: false, gets: 1, getOrder: []string{"c1"}, reason: "await_child(c1)", recs: []childAwaitRec{{typ: EventTypeAwaitChild, runID: "c1"}}}},
		{"the child is done", ChildOutcome{Completed: true, Result: "R"},
			childAwaitWant{result: "R", step: 3, replaying: false, gets: 1, getOrder: []string{"c1"}, recs: []childAwaitRec{{typ: EventTypeAwaitChild, runID: "c1", resp: "R"}}}},
	} {
		t.Run(c.label, func(t *testing.T) {
			runChildAwaitRow(t, childAwaitRow{
				name: "defer segment", call: callOfAwaitChild, ids: []string{"c1"}, hist: hist,
				outcomes: map[string]ChildOutcome{"c1": c.outcome},
				mod:      func(s *execSession) { s.engine.deferPhase = true },
				want:     c.want,
			})
		})
	}
}

// THE DISCLOSED RESIDUAL (cleat#4728, overlaps cleat#4537), pinned so it is measured rather than described. A defer segment over [p@0, X@1, ff@2], where X is
// a record staleCallAfterPending exempts (an unmarked update_received here), is a shape the scan does NOT read past (pastRefused), so the segment keeps the
// pass-through it had before this change: it re-suspends ON the pending record at step 0 and does not move the step count past X and the audit row. The
// part-2 defect (a drain record aimed at a step the store declines) is therefore still live for it. This test asserts the PRESENT behaviour (no refusal text,
// the await re-suspends in place at step 1); when cleat#4537 closes it, this is the row to flip.
func TestADeferSegmentOverAnExemptRecordBeforeAnAuditRowKeepsTheOldPassThrough(t *testing.T) {
	hist := []EventRecord{
		{EventType: EventTypeAwaitChild, RunID: "c1"},
		{EventType: EventTypeUpdateReceived, Response: "{}"},
		opAuditRow(adminActionForceFail, 0),
	}
	eng := NewEngine(nil, &mockCaller{}, WithWorkflowID("wf-child"))
	eng.deferPhase = true
	eng.childWfStore = &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) { return ChildOutcome{Completed: false}, nil }}
	h := append([]EventRecord(nil), hist...)
	for i := range h {
		h[i].Step = i
	}
	s := &execSession{engine: eng, workflowID: "wf-child", nowMs: 1_800_000_000_000, deferrals: map[string]string{}, queryState: map[string]string{}, isReplay: true, history: h}
	buf := make([]byte, 800)
	ctx := contextWithRawMemBuf(context.Background(), buf)
	// No recover: a panic here must fail the test, not skip the assertions below.
	res := s.AwaitChild(ctx, nil, "c1", 0, 700)
	text := ""
	if n := int(uint64(res) >> 32); n <= len(buf) {
		text = string(buf[:n])
	}
	t.Logf("res=%#x stepCount=%d history=%d text=%q", res, s.stepCount, len(s.history), text)
	if strings.Contains(text, "replay divergence") {
		t.Errorf("the segment now refuses (%s): the residual is closed, so flip this row", text)
	}
	if res != packAwaitChildResultSuspend() {
		t.Errorf("result %#x is not the child-await suspend word %#x: the behaviour moved; flip this row", res, packAwaitChildResultSuspend())
	}
	if s.stepCount != 1 {
		t.Errorf("stepCount is %d, want 1 (re-suspended in place on the pending record): the behaviour moved; flip this row", s.stepCount)
	}
	if len(s.history) != len(hist)+1 {
		t.Errorf("history length %d, want %d (one re-suspension appended): the behaviour moved; flip this row", len(s.history), len(hist)+1)
	} else if last := s.history[len(s.history)-1]; last.EventType != EventTypeAwaitChild || last.RunID != "c1" || last.Response != "" {
		t.Errorf("the appended record is %+v, want an empty await_child for c1: the behaviour moved; flip this row", last)
	}
}

// The shapes that resume (cleat#4728). p is the call's own pending record, a its own answer, ff and rr are force_fail and re_replay rows.
func TestAPendingChildAwaitFollowedOnlyByOperatorRowsAndItsOwnRecordsResumes(t *testing.T) {
	pend := EventRecord{EventType: EventTypeAwaitChild, RunID: "c1"}
	ans := EventRecord{EventType: EventTypeAwaitChild, RunID: "c1", Response: "R"}
	ff := func() EventRecord { return opAuditRow(adminActionForceFail, 0) }
	rr := func() EventRecord { return opAuditRow(adminActionReReplay, 0) }
	rs := func() EventRecord { return opAuditRow(adminActionResolveStep, 0) }
	unmarked := EventRecord{EventType: EventTypeUpdateReceived, Response: "{}"}
	done := func(res string) ChildOutcome { return ChildOutcome{Completed: true, Result: res} }
	running := ChildOutcome{}
	rec := func(resp string) []childAwaitRec {
		return []childAwaitRec{{typ: EventTypeAwaitChild, runID: "c1", resp: resp}}
	}
	blank := func() EventRecord { a := ff(); a.Op = ""; return a }
	rows := []childAwaitRow{
		{name: "[p, ff, rr] and the child is done: the answer is recorded at the tail", call: callOfAwaitChild, ids: []string{"c1"}, hist: []EventRecord{pend, ff(), rr()},
			outcomes: map[string]ChildOutcome{"c1": done("R")},
			want:     childAwaitWant{result: "R", recs: rec("R"), step: 4, gets: 1, getOrder: []string{"c1"}}},
		{name: "[p, ff, rr] and the child is running: the pending record is re-recorded at the tail", call: callOfAwaitChild, ids: []string{"c1"}, hist: []EventRecord{pend, ff(), rr()},
			outcomes: map[string]ChildOutcome{"c1": running},
			want:     childAwaitWant{sentinel: true, recs: rec(""), reason: "await_child(c1)", step: 4, gets: 1, getOrder: []string{"c1"}}},
		{name: "[p, ff(Op unrecorded)]: a compacted audit row", call: callOfAwaitChild, ids: []string{"c1"}, hist: []EventRecord{pend, blank()},
			outcomes: map[string]ChildOutcome{"c1": done("R")},
			want:     childAwaitWant{result: "R", recs: rec("R"), step: 3, gets: 1, getOrder: []string{"c1"}}},
		{name: "[p, ff, rr, a(R)]: the answer is in the history, so the child store is not asked", call: callOfAwaitChild, ids: []string{"c1"}, hist: []EventRecord{pend, ff(), rr(), ans},
			want: childAwaitWant{result: "R", step: 4, replaying: true}},
		{name: "[p, ff, rr, p]: a re-suspension is answered over, in place", call: callOfAwaitChild, ids: []string{"c1"}, hist: []EventRecord{pend, ff(), rr(), pend},
			outcomes: map[string]ChildOutcome{"c1": done("R")},
			want:     childAwaitWant{result: "R", recs: rec("R"), step: 4, gets: 1, getOrder: []string{"c1"}}},
		{name: "[p, ff, p, ff]: two pending records and two operator rows", call: callOfAwaitChild, ids: []string{"c1"}, hist: []EventRecord{pend, ff(), pend, ff()},
			outcomes: map[string]ChildOutcome{"c1": done("R")},
			want:     childAwaitWant{result: "R", recs: rec("R"), step: 5, gets: 1, getOrder: []string{"c1"}}},
		// The live pending record is followed by an unmarked update: the same path an untouched [p, U] takes (the update is left unread).
		{name: "[p, ff, p, U]: the update behind the live pending record is left where an untouched history leaves it", call: callOfAwaitChild, ids: []string{"c1"}, hist: []EventRecord{pend, ff(), pend, unmarked},
			outcomes: map[string]ChildOutcome{"c1": done("R")},
			want:     childAwaitWant{result: "R", recs: rec("R"), step: 3, gets: 1, getOrder: []string{"c1"}}},
		{name: "await_all [p, rs]: a resolve-step row", call: callOfAwaitAllChildren, ids: []string{"c1"}, hist: []EventRecord{allRecForTightening(`["c1"]`, ""), rs()},
			outcomes: map[string]ChildOutcome{"c1": done("R")},
			want:     childAwaitWant{resultHas: `"R"`, recs: []childAwaitRec{{typ: EventTypeAwaitAllChildren, req: `["c1"]`, resp: `[{"run_id":"c1","result":"R"}]`}}, step: 3, gets: 1, getOrder: []string{"c1"}}},
	}
	for _, r := range rows {
		r := r
		t.Run(r.name, func(t *testing.T) { runChildAwaitRow(t, r) })
	}
}

// The guest step of a call made after a resumed await is the step it had before the operator acted (cleat#4535, cleat#4728): the superseded pending record and
// the operator's rows are not guest steps. [p@0, ff@1, rr@2] resumes with the child done, the answer is recorded at raw Step 3, and the next call B is at raw
// Step 4 and carries the key of guest step 1, the step it would have had in the run no operator touched ([a@0, B@1]).
func TestACallAfterAResumedAwaitKeepsTheKeyItHadBeforeTheOperatorActed(t *testing.T) {
	ctx := context.Background()
	hist := []EventRecord{{EventType: EventTypeAwaitChild, RunID: "c1"}, opAuditRow(adminActionForceFail, 0), opAuditRow(adminActionReReplay, 0)}
	for i := range hist {
		hist[i].Step = i
	}
	caller := newRecordingCaller()
	s := opSession(hist, &opWorld{}, caller)
	s.engine.childWfStore = &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
		return ChildOutcome{Completed: true, Result: "R"}, nil
	}}
	buf := make([]byte, 64)
	if res := s.AwaitChild(contextWithRawMemBuf(ctx, buf), nil, "c1", 0, 64); res>>32 != 1 || buf[0] != 'R' {
		t.Fatalf("the await answered %#x %q, want R", res, buf[:4])
	}
	opCall(ctx, s, "B")
	want := DurableCallIdempotencyKey("wf-4535", "", 1)
	if len(caller.keys) != 1 || caller.keys[0] != want {
		t.Errorf("B carried keys %v, want [%s]: the key of guest step 1", caller.keys, want)
	}
	if last := s.history[len(s.history)-1]; last.Step != 4 || last.Op != "B" {
		t.Errorf("B was recorded as %s at Step %d, want Step 4 (positions stay raw)", last.Op, last.Step)
	}
	if got := s.guestStepAt(3); got != 0 {
		t.Errorf("guestStepAt(3) = %d, want 0: the answer takes the step the pending record had", got)
	}
}
