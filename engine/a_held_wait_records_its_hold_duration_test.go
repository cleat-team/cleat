package engine

import (
	"context"
	"regexp"
	"strings"
	"testing"
)

// cleat#5049: how long a held wait was held is observed once per hold, under the same (kind, outcome) pair cleat_resident_parks_total counts it under, so an operator can read the
// spread of held-wait durations from the worker's own scrape. A refused wait is never observed, and nothing is recorded with residency off or no Metrics. The clock is the set's own
// fake one, so the recorded figure is the figure the test chose and not a wall-clock reading.

const holdCount = "cleat_resident_hold_duration_seconds_count"
const holdSum = "cleat_resident_hold_duration_seconds_sum"

// holdSumSeconds is the sum of the hold-duration histogram's observations whose labels contain every fragment.
func holdSumSeconds(t *testing.T, body string, fragments ...string) float64 {
	t.Helper()
	total := 0.0
lines:
	for _, line := range seriesLines(t, body, holdSum+"{") {
		for _, f := range fragments {
			if !strings.Contains(line, f) {
				continue lines
			}
		}
		total += sampleValue(t, line)
	}
	return total
}

func TestAHeldTimerRecordsItsHoldDurationUnderTheKindAndOutcomeItIsCountedUnder(t *testing.T) {
	clock := newFakeResidentClock(residentT)
	m := newReplayMetrics(t)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m }))
	run := set.ForRun(ResidentRunInfo{Language: "go"})

	held := park(run, context.Background(), timerReq(residentT+7000))
	awaitArmed(t, clock)
	clock.nowMs.Add(7000)
	clock.fireAll()
	mustOutcome(t, held, parkDeadline, "the held timer")

	body := scrapeResident(t, m)
	if n := residentCounter(t, m, holdCount, `kind="sleep"`, `outcome="deadline"`); n != 1 {
		t.Errorf("%d hold(s) observed as sleep/deadline, want 1", n)
	}
	if n := residentCounter(t, m, holdCount); n != 1 {
		t.Errorf("%d holds observed in all, want exactly the one that was held", n)
	}
	if got := holdSumSeconds(t, body, `kind="sleep"`, `outcome="deadline"`); got != 7 {
		t.Errorf("the hold's duration is %v s, want 7 (the fake clock moved 7 s between admission and the end)", got)
	}
	if got := residentCounter(t, m, "cleat_resident_parks_total", `kind="sleep"`, `outcome="deadline"`); got != 1 {
		t.Errorf("the park counter reads %d: the duration must be observed under a pair that counter also counts", got)
	}
}

func TestAnEvictedHoldRecordsTheTruncatedDurationUnderEvicted(t *testing.T) {
	clock := newFakeResidentClock(residentT)
	m := newReplayMetrics(t)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m }))
	run := set.ForRun(ResidentRunInfo{Language: "go"})

	held := park(run, context.Background(), timerReq(residentT+5000))
	awaitArmed(t, clock)
	clock.nowMs.Add(2000)
	set.EvictAll(ResidentEvictedPressure)
	mustOutcome(t, held, parkRefused, "the evicted hold")

	body := scrapeResident(t, m)
	if n := residentCounter(t, m, holdCount, `kind="sleep"`, `outcome="evicted"`); n != 1 {
		t.Errorf("%d hold(s) observed as sleep/evicted, want 1", n)
	}
	if got := holdSumSeconds(t, body, `outcome="evicted"`); got != 2 {
		t.Errorf("the evicted hold's duration is %v s, want 2 (truncated: it was due in 5 s)", got)
	}
}

func TestAStoreDrivenHoldThatWokeRecordsItsDurationUnderWoke(t *testing.T) {
	m := newReplayMetrics(t)
	set, _ := signalSet(t, func(c *ResidencyConfig) { c.Metrics = m })
	rc := &scriptedRecheck{answers: []recheckAnswer{{found: true}}}
	out := park(set.ForRun(ResidentRunInfo{Language: "go"}), context.Background(), signalReq(5000, rc))
	mustOutcome(t, out, parkWoke, "the signal wait whose first recheck found a delivery")

	if n := residentCounter(t, m, holdCount, `kind="signals"`, `outcome="woke"`); n != 1 {
		t.Errorf("%d hold(s) observed as signals/woke, want 1", n)
	}
}

// Bounded cardinality: whatever ends a hold, every series of the histogram is labelled by a (kind, outcome) pair the engine already starts at zero for the parks counter, and by
// nothing else but the worker's own label and the bucket bound. No run, wait or workflow id can appear.
func TestTheHoldDurationLabelsAreTheParksPairsAndNothingElse(t *testing.T) {
	clock := newFakeResidentClock(residentT)
	m := newReplayMetrics(t)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m }))
	run := set.ForRun(ResidentRunInfo{WorkflowID: "wf-unbounded-id", Language: "go"})

	held := park(run, context.Background(), timerReq(residentT+5000)) // deadline
	awaitArmed(t, clock)
	clock.fireAll()
	mustOutcome(t, held, parkDeadline, "deadline")

	held = park(run, context.Background(), timerReq(residentT+5000)) // evicted
	awaitArmed(t, clock)
	set.EvictAll(ResidentEvictedShutdown)
	mustOutcome(t, held, parkRefused, "evicted")

	ctx, cancel := context.WithCancel(context.Background())
	held = park(run, ctx, timerReq(residentT+5000)) // cancelled
	awaitArmed(t, clock)
	cancel()
	mustOutcome(t, held, parkRefused, "cancelled")

	rc := &scriptedRecheck{answers: []recheckAnswer{{found: true}}}
	mustOutcome(t, park(run, context.Background(), signalReq(5000, rc)), parkWoke, "woke")

	body := scrapeResident(t, m)
	allowed := map[[2]string]bool{}
	for _, p := range residentStartUpSeries().Parks {
		allowed[p] = true
	}
	label := regexp.MustCompile(`(\w+)="([^"]*)"`)
	seen := map[[2]string]bool{}
	for _, line := range seriesLines(t, body, "cleat_resident_hold_duration_seconds") {
		if strings.HasPrefix(line, "# ") {
			continue
		}
		var kind, outcome string
		for _, kv := range label.FindAllStringSubmatch(line[:strings.LastIndex(line, "}")], -1) {
			switch kv[1] {
			case "kind":
				kind = kv[2]
			case "outcome":
				outcome = kv[2]
			case "worker_id", "le":
			default:
				t.Errorf("an unexpected label %q on %q", kv[1], line)
			}
		}
		if !allowed[[2]string{kind, outcome}] {
			t.Errorf("the hold-duration series has the pair (%q, %q), which the parks counter does not start at zero for: %q", kind, outcome, line)
		}
		seen[[2]string{kind, outcome}] = true
	}
	if len(seen) != 4 {
		t.Errorf("%d distinct (kind, outcome) pairs observed, want the 4 the test ended holds with: %v", len(seen), seen)
	}
}

// No hold, no observation: a refusal records no duration, and the family is absent from the scrape (a histogram cannot be started at zero).
func TestARefusedWaitRecordsNoHoldDuration(t *testing.T) {
	clock := newFakeResidentClock(residentT)
	m := newReplayMetrics(t)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.Metrics = m; c.MemoryBudgetBytes = 1 << 20 }))
	run := set.ForRun(ResidentRunInfo{Language: "go"})

	mustOutcome(t, park(run, cancelledCtx(), timerReq(residentT+5000)), parkRefused, "a memory refusal")
	if n := residentCounter(t, m, "cleat_resident_refusals_total", `reason="memory"`); n != 1 {
		t.Fatalf("the wait was refused %d time(s) for memory, want 1 (the test's own precondition)", n)
	}
	if body := scrapeResident(t, m); strings.Contains(body, "cleat_resident_hold_duration_seconds") {
		t.Errorf("a refused wait left a hold-duration series:\n%s", strings.Join(seriesLines(t, body, "cleat_resident_hold_duration_seconds"), "\n"))
	}
}

// Nothing here may depend on a Metrics being attached.
func TestAHoldAndARefusalWithNoMetricsAreUnchanged(t *testing.T) {
	clock := newFakeResidentClock(residentT)
	set := newTestResidentSet(t, residentTestConfig(clock, func(c *ResidencyConfig) { c.MemoryBudgetBytes = 1 << 30 }))
	run := set.ForRun(ResidentRunInfo{Language: "go", EventCount: 9})

	held := park(run, context.Background(), timerReq(residentT+5000))
	awaitArmed(t, clock)
	clock.fireAll()
	mustOutcome(t, held, parkDeadline, "a hold with no Metrics")
	mustOutcome(t, park(run, context.Background(), timerReq(residentT+3_600_000)), parkRefused, "a window refusal with no Metrics")
}
