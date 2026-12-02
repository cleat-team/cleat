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
