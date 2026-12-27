package engine

import (
	"context"
	"testing"
)

// cleat#5049: a refused wait suspends and its run is replayed from its history on the next claim; an evicted one is sent back and replayed the same way. The history length at claim
// is what that replay least re-reads, and it is recorded once per decision under the same labels as the refusal or eviction it belongs to, so an operator can divide the two.

const (
	refusedEvents = "cleat_resident_refused_history_events_total"
	evictedEvents = "cleat_resident_evicted_history_events_total"
)

func TestARefusalRecordsTheHistoryOfItsRunOncePerDecisionUnderItsOwnReason(t *testing.T) {
	m := newReplayMetrics(t)

	// A set whose budget is below any charge: a window refusal (a wait due in an hour) and a memory refusal.
	clock := newFakeResidentClock(residentT)
	small := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m; c.MemoryBudgetBytes = 1 << 20 }))
	mustOutcome(t, park(small.ForRun(ResidentRunInfo{Language: "go", EventCount: 10}), cancelledCtx(), timerReq(residentT+3_600_000)), parkRefused, "a window refusal")
	mustOutcome(t, park(small.ForRun(ResidentRunInfo{Language: "go", EventCount: 30}), cancelledCtx(), timerReq(residentT+5000)), parkRefused, "a memory refusal")

	// A set with room for one run: the second wait is refused on count.
	one := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m; c.MaxRuns = 1 }))
	first := park(one.ForRun(ResidentRunInfo{Language: "go"}), context.Background(), timerReq(residentT+5000))
	awaitArmed(t, clock)
	mustOutcome(t, park(one.ForRun(ResidentRunInfo{Language: "go", EventCount: 20}), cancelledCtx(), timerReq(residentT+5000)), parkRefused, "a count refusal")
	clock.fireAll()
	mustOutcome(t, first, parkDeadline, "the run that held the one place")

	for _, c := range []struct {
		reason string
		events int
	}{{"window", 10}, {"memory", 30}, {"count", 20}} {
		if got := residentCounter(t, m, "cleat_resident_refusals_total", `reason="`+c.reason+`"`); got != 1 {
			t.Fatalf("%s: %d refusals, want 1 (the test's own precondition)", c.reason, got)
		}
		if got := residentCounter(t, m, refusedEvents, `kind="sleep"`, `reason="`+c.reason+`"`); got != c.events {
			t.Errorf("%s: the refused-history counter reads %d, want exactly %d (one run's history, once)", c.reason, got, c.events)
		}
	}
	if got := residentCounter(t, m, refusedEvents); got != 60 {
		t.Errorf("the refused-history counter totals %d, want 60 = 10 + 30 + 20: a decision counted twice or under another reason", got)
	}
	if got := residentCounter(t, m, evictedEvents); got != 0 {
		t.Errorf("the evicted-history counter reads %d after refusals only, want 0", got)
	}
}

func TestARefusalOfARunWithNoHistoryAddsNothing(t *testing.T) {
	m := newReplayMetrics(t)
	clock := newFakeResidentClock(residentT)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m; c.MemoryBudgetBytes = 1 << 20 }))
	mustOutcome(t, park(set.ForRun(ResidentRunInfo{Language: "go"}), cancelledCtx(), timerReq(residentT+5000)), parkRefused, "a memory refusal")

	if got := residentCounter(t, m, "cleat_resident_refusals_total", `reason="memory"`); got != 1 {
		t.Fatalf("%d memory refusals, want 1", got)
	}
	lines := seriesLines(t, scrapeResident(t, m), refusedEvents+`{kind="sleep",reason="memory"`)
	if len(lines) != 1 || sampleValue(t, lines[0]) != 0 {
		t.Errorf("the memory series for a run with no history is %v, want present (from start-up) and 0", lines)
	}
}

func TestAnEvictionRecordsTheHistoryOfTheEvictedRunUnderItsReason(t *testing.T) {
	m := newReplayMetrics(t)
	clock := newFakeResidentClock(residentT)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m }))
	held := park(set.ForRun(ResidentRunInfo{Language: "go", EventCount: 5}), context.Background(), timerReq(residentT+5000))
	awaitArmed(t, clock)
	set.EvictAll(ResidentEvictedPressure)
	mustOutcome(t, held, parkRefused, "the evicted run")

	if got := residentCounter(t, m, evictedEvents, `reason="pressure"`); got != 5 {
		t.Errorf("the evicted-history counter reads %d for pressure, want 5", got)
	}
	if got := residentCounter(t, m, evictedEvents); got != 5 {
		t.Errorf("the evicted-history counter totals %d, want 5 (no other reason)", got)
	}
	if got := residentCounter(t, m, "cleat_resident_evictions_total", `reason="pressure"`); got != 1 {
		t.Errorf("%d pressure evictions, want 1", got)
	}
	if got := residentCounter(t, m, refusedEvents); got != 0 {
		t.Errorf("an eviction moved the refused-history counter to %d, want 0", got)
	}
}

// A hold that ends by its deadline or cancel is not an eviction and records no history.
func TestAHoldThatIsNotEvictedRecordsNoEvictedHistory(t *testing.T) {
	m := newReplayMetrics(t)
	clock := newFakeResidentClock(residentT)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m }))
	held := park(set.ForRun(ResidentRunInfo{Language: "go", EventCount: 8}), context.Background(), timerReq(residentT+5000))
	awaitArmed(t, clock)
	clock.fireAll()
	mustOutcome(t, held, parkDeadline, "the timer")
	if got := residentCounter(t, m, evictedEvents); got != 0 {
		t.Errorf("a hold that ended at its deadline moved the evicted-history counter to %d, want 0", got)
	}
}
