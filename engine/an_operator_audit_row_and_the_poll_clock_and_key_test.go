package engine

// cleat#4535, the sites an operator audit row must not disturb besides the plain cursor: the polls (T3), the clock (T4), the idempotency key of a call that
// was in flight when the operator ended the run (T9), and the child awaits whose answer would be written over a pending row an audit row follows (T8).

import (
	"context"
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

// T8: a child await whose own pending row an operator row follows is refused with a named divergence and consumes nothing. await_any_child is not refused.
func TestAPendingChildAwaitFollowedByAnOperatorRowIsRefused(t *testing.T) {
	audit := func(op string) EventRecord { return opAuditRow(op, 0) }
	for _, c := range []struct {
		label string
		call  childAwaitCall
		ids   []string
		rec   EventRecord
		ops   []string
		blank bool
		want  []string
	}{
		{"await_child after force_fail+re_replay", callOfAwaitChild, []string{"c1"}, EventRecord{EventType: EventTypeAwaitChild, RunID: "c1"}, []string{adminActionForceFail, adminActionReReplay}, false, []string{"operation " + adminActionForceFail}},
		{"await_all after resolve-step", callOfAwaitAllChildren, []string{"c1", "c2"}, allRecForTightening(`["c1","c2"]`, ""), []string{adminActionResolveStep}, false, []string{"operation " + adminActionResolveStep}},
		{"await_child with the operation not recorded (a compacted row)", callOfAwaitChild, []string{"c1"}, EventRecord{EventType: EventTypeAwaitChild, RunID: "c1"}, []string{adminActionForceFail}, true, []string{"operation not recorded"}},
	} {
		t.Run(c.label, func(t *testing.T) {
			hist := []EventRecord{c.rec}
			for _, op := range c.ops {
				a := audit(op)
				if c.blank {
					a.Op = ""
				}
				hist = append(hist, a)
			}
			done := func(res string) ChildOutcome { return ChildOutcome{Completed: true, Result: res} }
			out := map[string]ChildOutcome{"c1": done("R"), "c2": done("R2")}
			want := childAwaitWant{errCode: 1, resultHas: "operator's admin_action record (" + c.want[0] + ")", step: 0, replaying: true}
			runChildAwaitRow(t, childAwaitRow{name: c.label, call: c.call, ids: c.ids, hist: hist, outcomes: out, want: want})
		})
	}
}

// T8 (defer segment): a run force-failed while it waits on a child is replayed as a defer segment over [await pending, force_fail]. The refusal does not
// apply there: the step re-suspends (the child-await suspend word), so the host drains the defers. A divergence would leave the guest to run them itself,
// where every call is refused.
func TestAPendingChildAwaitFollowedByForceFailIsNotRefusedInADeferSegment(t *testing.T) {
	hist := []EventRecord{{EventType: EventTypeAwaitChild, RunID: "c1"}, opAuditRow(adminActionForceFail, 0)}
	row := childAwaitRow{
		name: "defer segment", call: callOfAwaitChild, ids: []string{"c1"}, hist: hist,
		outcomes: map[string]ChildOutcome{"c1": {Completed: false}},
		mod:      func(s *execSession) { s.engine.deferPhase = true },
		want:     childAwaitWant{sentinel: true, step: 1, replaying: false, gets: 1, getOrder: []string{"c1"}, reason: "await_child(c1)", recs: []childAwaitRec{{typ: EventTypeAwaitChild, runID: "c1"}}},
	}
	runChildAwaitRow(t, row)
}
