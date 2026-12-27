package main

// cleat#4318: a run whose compaction is refused for its own data is parked for
// compactionSkipWindow, exactly as a run whose sealed state cannot be opened is
// (cleat#3853), so ten of them cannot hold every candidate slot on every tick.
//
// The refusal comes from the real engine path (engine.CompactWorkflowHistory over
// the probe), not from a mocked error, so these tests also pin that the sentinel
// survives the engine's own wrapping.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cleat-team/cleat/engine"
)

// newRefusingProbe makes every "poison-*" run refused by the engine itself.
//
//	mismatch: the stored state says the history starts at step 1, the rows start at 0
//	unmapped: the first row is an event type compaction has no code for
//	atcap:    the stored state holds the whole event cap untruncated (cleat#5059)
func newRefusingProbe(cands []string, how string) *boundedProbe {
	p := newBoundedProbe(cands, func(string) error { return nil })
	okState := p.mockStore.loadCompactionStateFn
	okEvents := p.mockStore.loadEventHistoryFn
	switch how {
	case "mismatch":
		p.mockStore.loadCompactionStateFn = func(ctx context.Context, id string) (*engine.CompactionState, error) {
			st, err := okState(ctx, id) // records the attempt
			if err != nil || !strings.HasPrefix(id, "poison-") {
				return st, err
			}
			return &engine.CompactionState{CompactedStep: 1}, nil
		}
	case "unmapped":
		p.mockStore.loadEventHistoryFn = func(ctx context.Context, id string) ([]engine.EventRecord, error) {
			ev, err := okEvents(ctx, id)
			if err == nil && strings.HasPrefix(id, "poison-") {
				ev[0].EventType = "cleat-4318-unmapped"
			}
			return ev, err
		}
	case "atcap":
		p.mockStore.loadCompactionStateFn = func(ctx context.Context, id string) (*engine.CompactionState, error) {
			st, err := okState(ctx, id) // records the attempt
			if err != nil || !strings.HasPrefix(id, "poison-") {
				return st, err
			}
			return &engine.CompactionState{CompactedStep: engine.DefaultMaxCompactedEvents, Events: make([]engine.CompactedEvent, engine.DefaultMaxCompactedEvents)}, nil
		}
	default:
		panic("newRefusingProbe: unknown refusal " + how)
	}
	return p
}

var refusalKinds = []string{"mismatch", "unmapped", "atcap"}

func TestARefusedCompactionIsLeftOutOfTheBatch(t *testing.T) {
	for _, how := range refusalKinds {
		t.Run(how, func(t *testing.T) {
			p := newRefusingProbe(append(poisonIDs(compactionCandidatesPerTick), "fresh"), how)
			w := newSkipTestWorker(p)
			defer w.cancel()

			w.compactOnce()
			if p.wasCompacted("fresh") {
				t.Fatal("fresh was compacted on tick 1, behind ten runs not yet known to be refused")
			}
			for _, id := range poisonIDs(compactionCandidatesPerTick) {
				if !w.compactionSkipSetFor().skipped(tenantSelf, id) {
					t.Fatalf("%s was refused with the sentinel and was not parked", id)
				}
			}
			body := scrapeMetrics(t, w)
			if got := metricValue(t, body, `cleat_background_loops_total`, `status="refused_skipped"`); got != int64(compactionCandidatesPerTick) {
				t.Errorf("refused_skipped = %d after tick 1, want %d", got, compactionCandidatesPerTick)
			}
			// strings.Contains, not metricValue: a counter never Add()ed emits no
			// series, so there is no line for metricValue to read (it would Fatal).
			if strings.Contains(body, `status="sealed_skipped"`) {
				t.Error("a refusal was counted as a decryption skip (sealed_skipped)")
			}
			w.compactOnce()
			if !p.wasCompacted("fresh") {
				t.Fatal("fresh was never compacted: ten refused runs still fill the batch on every tick")
			}
			limits, _ := p.snapshot()
			if len(limits) != 2 || limits[1] != 2*compactionCandidatesPerTick {
				t.Errorf("limits = %v, want [10 20]", limits)
			}
		})
	}
}

// The bound: with k refused runs ranked above a healthy one, and k <= 29, the
// healthy run is compacted on tick floor(k/10)+1. Past k = 29 every fetched row
// can be a parked one (the skip_cap_hit residue), so this is reduced starvation,
// not eliminated starvation. It also needs the park to outlive the ticks it
// bridges: floor(k/10) x --compaction-interval must be shorter than
// compactionSkipWindow (always true at the default 5m); with an interval of 30m
// or more a park expires before the next tick and nothing is bounded.
func TestTenRefusedRunsCannotStarveAHealthyOne(t *testing.T) {
	for _, how := range refusalKinds {
		for _, tc := range []struct{ k, tick int }{{10, 2}, {25, 3}} {
			t.Run(fmt.Sprintf("%s/k=%d", how, tc.k), func(t *testing.T) {
				p := newRefusingProbe(append(poisonIDs(tc.k), "fresh"), how)
				w := newSkipTestWorker(p)
				defer w.cancel()
				for tick := 1; tick <= tc.tick+1; tick++ {
					w.compactOnce()
					got := p.wasCompacted("fresh")
					if want := tick >= tc.tick; got != want {
						t.Fatalf("after tick %d fresh compacted = %v, want %v (bound: tick %d)", tick, got, want, tc.tick)
					}
				}
				for _, id := range poisonIDs(tc.k) {
					if n := p.attemptCount(id); n != 1 {
						t.Errorf("%s attempted %d times over %d ticks, want 1: it should stay parked", id, n, tc.tick+1)
					}
				}
			})
		}
	}
}

func TestARefusedRunIsTriedAgainAfterTheWindowAndParkedAgain(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	p := newRefusingProbe([]string{"poison-0"}, "mismatch")
	w := newSkipTestWorker(p)
	w.nowFunc = func() time.Time { return now }
	defer w.cancel()

	w.compactOnce()
	w.compactOnce()
	if got := p.attemptCount("poison-0"); got != 1 {
		t.Fatalf("attempts inside the window = %d, want 1", got)
	}
	now = now.Add(compactionSkipWindow + time.Minute)
	w.compactOnce()
	if got := p.attemptCount("poison-0"); got != 2 {
		t.Fatalf("attempts after the window = %d, want 2", got)
	}
	if !w.compactionSkipSetFor().skipped(tenantSelf, "poison-0") {
		t.Fatal("a run still refused after the window was not parked again")
	}
	if got := metricValue(t, scrapeMetrics(t, w), `cleat_background_loops_total`, `status="refused_skipped"`); got != 2 {
		t.Errorf("refused_skipped = %d, want 2 (once per park)", got)
	}
}

// A transient failure is never parked: it would park a healthy run for 30 minutes.
func TestATransientCompactionFailureIsNotParked(t *testing.T) {
	cases := []struct {
		name string
		set  func(p *boundedProbe, calls *int)
	}{
		{"load-state", func(p *boundedProbe, calls *int) {
			p.mockStore.loadCompactionStateFn = func(context.Context, string) (*engine.CompactionState, error) {
				*calls++
				return nil, errors.New("dial tcp: connection refused")
			}
		}},
		{"compact-history", func(p *boundedProbe, calls *int) {
			p.mockStore.compactHistoryFn = func(context.Context, string, []byte, int, int) error {
				*calls++
				return errors.New("compact history: update: driver: bad connection")
			}
		}},
		{"load-events", func(p *boundedProbe, calls *int) {
			p.mockStore.loadEventHistoryFn = func(context.Context, string) ([]engine.EventRecord, error) {
				*calls++
				return nil, errors.New("connection reset")
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newBoundedProbe(append(poisonIDs(compactionCandidatesPerTick), "fresh"), func(string) error { return nil })
			calls := 0
			tc.set(p, &calls)
			w := newSkipTestWorker(p)
			defer w.cancel()
			w.compactOnce()
			w.compactOnce()
			if calls == 0 {
				t.Fatal("the failing hook was never reached, so this proved nothing")
			}
			for _, id := range poisonIDs(compactionCandidatesPerTick) {
				if w.compactionSkipSetFor().skipped(tenantSelf, id) {
					t.Fatalf("%s failed transiently and was parked", id)
				}
			}
			limits, _ := p.snapshot()
			if len(limits) != 2 || limits[0] != 10 || limits[1] != 10 {
				t.Errorf("limits = %v, want [10 10]", limits)
			}
			if p.wasCompacted("fresh") {
				t.Error("fresh was compacted, so something was parked")
			}
		})
	}
}

// Refused and transient runs in one batch: only the refused ones are parked.
// Limits come from want = 10 + skips.size(tenant): tick 1 asks for 10, tick 2
// for 10+5.
func TestATransientFailureBesideRefusedRunsIsNotParked(t *testing.T) {
	var cands []string
	for i := 0; i < 5; i++ {
		cands = append(cands, fmt.Sprintf("refused-%d", i))
	}
	for i := 0; i < 15; i++ {
		cands = append(cands, fmt.Sprintf("transient-%d", i))
	}
	cands = append(cands, "fresh")
	p := newBoundedProbe(cands, func(string) error { return nil })
	okEvents := p.mockStore.loadEventHistoryFn
	p.mockStore.loadEventHistoryFn = func(ctx context.Context, id string) ([]engine.EventRecord, error) {
		switch {
		case strings.HasPrefix(id, "transient-"):
			return nil, errors.New("connection reset")
		case strings.HasPrefix(id, "refused-"):
			ev, err := okEvents(ctx, id)
			if err == nil {
				ev[0].EventType = "cleat-4318-unmapped"
			}
			return ev, err
		}
		return okEvents(ctx, id)
	}
	w := newSkipTestWorker(p)
	defer w.cancel()

	w.compactOnce()
	w.compactOnce()

	limits, _ := p.snapshot()
	if len(limits) != 2 || limits[0] != 10 || limits[1] != 15 {
		t.Errorf("limits = %v, want [10 15]", limits)
	}
	for i := 0; i < 5; i++ {
		if id := fmt.Sprintf("refused-%d", i); !w.compactionSkipSetFor().skipped(tenantSelf, id) {
			t.Errorf("%s was refused and not parked", id)
		}
	}
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("transient-%d", i)
		if w.compactionSkipSetFor().skipped(tenantSelf, id) {
			t.Errorf("%s failed transiently and was parked", id)
		}
		want := 0
		switch {
		case i < 5:
			want = 2 // tried on both ticks: not parked
		case i < 10:
			want = 1
		}
		if got := p.attemptCount(id); got != want {
			t.Errorf("%s attempted %d times, want %d", id, got, want)
		}
	}
	if p.wasCompacted("fresh") {
		t.Error("fresh was compacted, so a transient run was parked")
	}
}

// cleat#5059: a run at the compaction cap is refused on every window for the rest of its life, which is correct behaviour and not a fault, so the worker says so
// at Info. Any other refusal stays at Error.
func TestARunAtTheCompactionCapIsRefusedAtInfoAndOtherRefusalsAtError(t *testing.T) {
	for _, tc := range []struct{ how, level string }{{"atcap", "level=INFO"}, {"mismatch", "level=ERROR"}, {"unmapped", "level=ERROR"}} {
		t.Run(tc.how, func(t *testing.T) {
			p := newRefusingProbe([]string{"poison-0"}, tc.how)
			w := newSkipTestWorker(p)
			defer w.cancel()
			var buf bytes.Buffer
			w.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

			w.compactOnce()
			var line string
			for _, l := range strings.Split(buf.String(), "\n") {
				if strings.Contains(l, "was refused for compaction") {
					line = l
				}
			}
			if line == "" {
				t.Fatalf("no refusal was logged: %q", buf.String())
			}
			if !strings.Contains(line, tc.level+" ") {
				t.Errorf("the %s refusal was logged as %q, want %s", tc.how, line, tc.level)
			}
			if !w.compactionSkipSetFor().skipped(tenantSelf, "poison-0") {
				t.Error("the refused run was not parked")
			}
		})
	}
}
