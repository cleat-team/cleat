package engine

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

// cleat#4535, T5: a history with an operator's audit rows inside a compacted region, expanded, replays as the uncompacted one does. Compaction keeps only an
// admin_action row's Request and Response (compaction.go), so an EXPANDED audit row has EventType admin_action and Op == "": the rule must key on the type.
func TestAnOperatorAuditRowInACompactedRegionIsStillInvisibleAfterExpansion(t *testing.T) {
	ctx := context.Background()
	// The engine writes [call A, call B, cancellation_observed]; operator rows go between A and B and after the cancellation, as after failures and re-replays.
	w := &opWorld{cancelFlipAfter: 3}
	s := opSession(nil, w, newRecordingCaller())
	opCall(ctx, s, "A")
	opCall(ctx, s, "B")
	if got := opPoll(ctx, s); !strings.HasSuffix(got, "1") {
		t.Fatalf("PRECONDITION FAILED: the poll answered %s, want cancelled", got)
	}
	base := s.history
	if len(base) != 3 || base[2].EventType != EventTypeCancellationObserved {
		t.Fatalf("PRECONDITION FAILED: history %v, want [call, call, cancellation_observed]", evTypesOf(base))
	}
	hist, inserted := opWithAudits(base, []opInsertion{{1, adminActionForceFail}, {1, adminActionReReplay}, {3, adminActionReReplay}})

	cs, err := extractCompactionStateFrom(nil, hist)
	if err != nil {
		t.Fatalf("extractCompactionStateFrom: %v", err)
	}
	rebuilt := buildFullHistoryFromCompaction(nil, cs)
	if len(rebuilt) != len(hist) {
		t.Fatalf("PRECONDITION FAILED: compaction rebuilt %d records, want %d", len(rebuilt), len(hist))
	}
	for i := range inserted {
		if rebuilt[i].EventType != EventTypeAdminAction {
			t.Errorf("expanded row %d is %s, want admin_action", i, rebuilt[i].EventType)
		}
		if rebuilt[i].Op != "" {
			t.Errorf("expanded audit row %d carries Op %q: this pins that compaction drops the operation, which is why the rule matches the event type", i, rebuilt[i].Op)
		}
	}
	script := func(ctx context.Context, s *execSession) []string {
		return []string{opCall(ctx, s, "A"), opCall(ctx, s, "B"), opPoll(ctx, s), "rand/now", strconv.FormatInt(s.Random(ctx), 10), strconv.FormatInt(s.Now(ctx), 10)}
	}
	want := opTranscript(t, "uncompacted", hist, inserted, &opWorld{}, script)
	if got := opTranscript(t, "expanded", rebuilt, inserted, &opWorld{}, script); got != want {
		t.Errorf("the expanded history replays differently from the uncompacted one.\nuncompacted:\n%s\nexpanded:\n%s", want, got)
	}
	if !strings.Contains(want, "poll -> ") || !strings.Contains(want, "1\n") {
		t.Errorf("control: the transcript does not carry the observed cancellation:\n%s", want)
	}
}

// cleat#4728: a resumed parent's history, [p, ff, rr, a, call], compacted and expanded, replays the same result, the same key and the same clock. The expanded
// audit rows carry no operation, and the superseded pending record is an ordinary await_child record with no answer: neither is a thing compaction could lose.
func TestAResumedParentsHistoryReplaysTheSameAfterCompactionAndExpansion(t *testing.T) {
	ctx := context.Background()
	pend := EventRecord{EventType: EventTypeAwaitChild, RunID: "c1", TimestampMs: opT}
	// What a run no operator touched writes: [await_child answered, call B].
	w := &opWorld{}
	s0 := opSession(nil, w, newRecordingCaller())
	s0.engine.childWfStore = &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
		return ChildOutcome{Completed: true, Result: "R"}, nil
	}}
	buf := make([]byte, 64)
	s0.AwaitChild(contextWithRawMemBuf(ctx, buf), nil, "c1", 0, 64)
	opCall(ctx, s0, "B")
	base := s0.history
	if len(base) != 2 || base[0].EventType != EventTypeAwaitChild || base[0].Response == "" {
		t.Fatalf("PRECONDITION FAILED: history %v, want [await_child (answered), call]", evTypesOf(base))
	}
	// The same run after an operator force-failed and re-replayed it while the await was pending: [p, ff, rr, a, B].
	hist, _ := opWithAudits(append([]EventRecord{pend}, base[1:]...), []opInsertion{{1, adminActionForceFail}, {1, adminActionReReplay}})
	ans := base[0]
	ans.Step = 3
	hist = append(hist[:3], append([]EventRecord{ans}, hist[3:]...)...)
	for i := range hist {
		hist[i].Step = i
	}
	cs, err := extractCompactionStateFrom(nil, hist)
	if err != nil {
		t.Fatalf("extractCompactionStateFrom: %v", err)
	}
	rebuilt := buildFullHistoryFromCompaction(nil, cs)
	if len(rebuilt) != len(hist) {
		t.Fatalf("PRECONDITION FAILED: compaction rebuilt %d records, want %d", len(rebuilt), len(hist))
	}
	run := func(h []EventRecord) string {
		caller := newRecordingCaller()
		s := opSession(h, &opWorld{}, caller)
		s.engine.childWfStore = &mockChildStore{getChildResultFn: func(context.Context, string) (ChildOutcome, error) {
			t.Error("the child store was asked: the answer is in the history")
			return ChildOutcome{}, nil
		}}
		b := make([]byte, 64)
		res := s.AwaitChild(contextWithRawMemBuf(ctx, b), nil, "c1", 0, 64)
		out := opCall(ctx, s, "B")
		return strings.Join([]string{strconv.FormatInt(res, 16), string(b[:1]), out, strconv.FormatInt(s.Random(ctx), 10), strconv.FormatInt(s.Now(ctx), 10),
			strings.Join(caller.keys, ","), strconv.Itoa(s.stepCount), strconv.Itoa(s.guestStepAt(4))}, "|")
	}
	want, got := run(hist), run(rebuilt)
	if want != got {
		t.Errorf("the expanded history replays differently.\nuncompacted: %s\nexpanded:    %s", want, got)
	}
	if !strings.HasPrefix(want, "100000000|R|") {
		t.Errorf("control: the uncompacted replay did not answer R: %s", want)
	}
}
