package prometheus

import (
	"context"
	"testing"
)

// cleat#4665: the exporter writes an instrument only after its first measurement, so a gauge that is first recorded from the dispatch loop's first tick has no series
// before it. "No slots in use" would then read the same as "this build does not export the gauge".
func TestTheSlotsInUseGaugeIsInTheExpositionAtStartup(t *testing.T) {
	m, err := New(Config{WorkerID: "w1"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	const name = "cleat_concurrency_slots_in_use"
	series := func(body string) []sample {
		var out []sample
		for _, s := range parseExposition(t, body) {
			if s.name == name {
				out = append(out, s)
			}
		}
		return out
	}

	// Nothing has been recorded: the series is there anyway, and it is 0.
	got := series(scrape(t, m))
	if len(got) != 1 {
		t.Fatalf("%s: %d series in the exposition at startup, want exactly 1 (0 means absent at startup)", name, len(got))
	}
	if got[0].labels["worker_id"] != "w1" || got[0].value != 0 {
		t.Errorf("%s at startup = %v %v, want worker_id=w1 value 0", name, got[0].labels, got[0].value)
	}

	// Positive control: a later value lands on the SAME series, so the startup zero and the dispatch loop's values are not two series.
	m.SetConcurrencySlotsInUse(context.Background(), 5)
	got = series(scrape(t, m))
	if len(got) != 1 || got[0].value != 5 {
		t.Errorf("%s after Set(5) = %v, want exactly one series reading 5 (the startup zero and a later value must be one series)", name, got)
	}
}
