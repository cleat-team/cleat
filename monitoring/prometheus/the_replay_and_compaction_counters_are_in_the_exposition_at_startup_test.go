package prometheus

import (
	"context"
	"testing"
)

// cleat#4664: the exporter writes an instrument only after its first measurement, so counters first recorded on a replay divergence, a checksum failure, a replayed step or a
// compaction have no series before it. "None yet" then reads the same as "this build does not export the counter".
func TestTheReplayAndCompactionCountersAreInTheExpositionAtStartup(t *testing.T) {
	ctx := context.Background()
	m, err := New(Config{WorkerID: "w1"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	// A counter keeps its instrument name, "_total" included, as its sample name (see counter_help_matches_total_sample_test.go).
	names := []string{
		"cleat_replay_steps_total",
		"cleat_replay_failures_total",
		"cleat_replay_checksum_failures_total",
		"cleat_compaction_events_deleted_total",
	}
	series := func(name string) []sample {
		var out []sample
		for _, s := range parseExposition(t, scrape(t, m)) {
			if s.name == name {
				out = append(out, s)
			}
		}
		return out
	}

	// Control: New alone does not export them. This is the defect as it stood, and it is why a green below is the method's doing and not something else's.
	for _, name := range names {
		if got := series(name); len(got) != 0 {
			t.Fatalf("%s: %d series after New and before the startup zero, want 0 (the premise of cleat#4664 no longer holds): %v", name, len(got), got)
		}
	}

	m.StartReplayAndCompactionCountersAtZero(ctx)

	for _, name := range names {
		got := series(name)
		if len(got) != 1 {
			t.Errorf("%s: %d series at startup, want exactly 1 (0 means absent at startup)", name, len(got))
			continue
		}
		if got[0].labels["worker_id"] != "w1" || got[0].value != 0 {
			t.Errorf("%s at startup = %v %v, want worker_id=w1 value 0", name, got[0].labels, got[0].value)
		}
		if _, has := got[0].labels["def_name"]; has {
			t.Errorf("%s at startup carries def_name %q, want none: no startup knows a definition name", name, got[0].labels["def_name"])
		}
		t.Logf("at startup: %s{worker_id=%q} %v", name, got[0].labels["worker_id"], got[0].value)
	}

	// Positive control: a real event lands on the SAME series as the startup zero, for the three counters whose recorders add no attribute beyond worker_id.
	m.RecordReplayFailure(ctx)
	m.RecordReplayChecksumFailure(ctx)
	m.AddCompactionEventsDeleted(ctx, 3)
	for name, want := range map[string]float64{
		"cleat_replay_failures_total":           1,
		"cleat_replay_checksum_failures_total":  1,
		"cleat_compaction_events_deleted_total": 3,
	} {
		got := series(name)
		if len(got) != 1 || got[0].value != want {
			t.Errorf("%s after one event = %v, want exactly one series reading %v (the startup zero and the first event must be one series)", name, got, want)
		}
	}

	// replay_steps is the exception, on purpose: its real series always carry def_name, so the startup zero (worker_id only) stays beside them at 0.
	m.RecordReplayStep(ctx, "d")
	got := series("cleat_replay_steps_total")
	if len(got) != 2 {
		t.Fatalf("cleat_replay_steps_total after one step = %v, want 2 series: the worker_id-only zero and the def_name=d series", got)
	}
	for _, s := range got {
		switch s.labels["def_name"] {
		case "":
			if s.value != 0 {
				t.Errorf("the worker_id-only replay_steps series reads %v, want it to stay 0", s.value)
			}
		case "d":
			if s.value != 1 {
				t.Errorf("replay_steps{def_name=d} reads %v, want 1", s.value)
			}
		default:
			t.Errorf("unexpected replay_steps series %v", s.labels)
		}
	}
}
