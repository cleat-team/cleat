package prometheus

import (
	"context"
	"strings"
	"testing"
	"time"
)

// cleat#5049: the three series added so a real-worker metrics window can be collected are registered with a description and the type the window's queries assume, and a histogram
// carries the bucket the documented ceiling names. The names and labels of the older residency series are not touched.
func TestTheResidentWindowSeriesAreDescribedAndScraped(t *testing.T) {
	m, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m.RecordResidentHoldDuration(ctx, "sleep", "deadline", 90*time.Second)
	m.RecordResidentRefusedHistoryEvents(ctx, "sleep", "memory", 42)
	m.RecordResidentEvictedHistoryEvents(ctx, "pressure", 7)
	body := scrape(t, m)

	for _, want := range []string{
		"# TYPE cleat_resident_hold_duration_seconds histogram",
		"# TYPE cleat_resident_refused_history_events_total counter",
		"# TYPE cleat_resident_evicted_history_events_total counter",
		`cleat_resident_hold_duration_seconds_bucket{kind="sleep",outcome="deadline"`,
		`le="3600"`,
		`cleat_resident_refused_history_events_total{kind="sleep",reason="memory"`,
		`cleat_resident_evicted_history_events_total{reason="pressure"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the scrape does not contain %q:\n%s", want, grep(body, "cleat_resident_"))
		}
	}
	for _, name := range []string{"cleat_resident_hold_duration_seconds", "cleat_resident_refused_history_events_total", "cleat_resident_evicted_history_events_total"} {
		if !strings.Contains(body, "# HELP "+name+" ") {
			t.Errorf("no # HELP line for %s", name)
		}
	}
	var sum float64
	for _, s := range parseExposition(t, body) {
		if s.name == "cleat_resident_hold_duration_seconds_sum" {
			sum = s.value
		}
		switch s.name {
		case "cleat_resident_refused_history_events_total":
			if s.value != 42 {
				t.Errorf("refused history events = %v, want 42", s.value)
			}
		case "cleat_resident_evicted_history_events_total":
			if s.value != 7 {
				t.Errorf("evicted history events = %v, want 7", s.value)
			}
		}
	}
	if sum != 90 {
		t.Errorf("hold duration sum = %v, want 90", sum)
	}
}

// StartResidentSeriesAtZero starts the two counters on exactly the pairs it is given, and not the histogram.
func TestStartResidentSeriesAtZeroStartsTheHistoryCountersAndNotTheHistogram(t *testing.T) {
	m, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	m.StartResidentSeriesAtZero(context.Background(), ResidentSeries{
		Refusals:  [][2]string{{"sleep", "memory"}},
		Evictions: []string{"pressure"},
	})
	body := scrape(t, m)
	for _, want := range []string{
		`cleat_resident_refused_history_events_total{kind="sleep",reason="memory"`,
		`cleat_resident_evicted_history_events_total{reason="pressure"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the scrape does not carry %q at start-up", want)
		}
	}
	if strings.Contains(body, "cleat_resident_hold_duration_seconds") {
		t.Error("the hold-duration histogram is in the scrape before any hold: it cannot be zero-started")
	}
}
