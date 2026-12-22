//go:build cgo

package runner

import (
	"encoding/json"
	"testing"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// TestWakeOutcomesAreTheWakesNotTheFreshHalfs pins where a wake case's want.outcomes is compared. The fresh half of a wake pair is the STOPPED run: it
// ends suspended and writes no outcomes, so comparing the case's outcomes there reports "0 outcomes, the case states N" on every wake case and a case
// cannot state the resumed wait's answer at all. The comparison belongs to the wake tuple, whose primary run is the replay that answered.
func TestWakeOutcomesAreTheWakesNotTheFreshHalfs(t *testing.T) {
	e := &Env{Tree: loadTree(t), SDK: "go"}
	c := guard.Case{
		ID:     "wake/outcomes",
		Steps:  []guard.Step{{Op: "sleep"}},
		Replay: &guard.Replay{Expect: "wake"},
		Want:   guard.Want{Outcomes: []guard.Outcome{{Kind: guard.OK, Value: json.RawMessage(`"v1"`)}}},
	}
	stopped := observation{obs: Observed{Suspension: &engine.SuspendResult{Reason: "cleat_sleep(1ms)"}}, steps: flatten(c.Steps)}
	resumed := func(value string) observation {
		return observation{
			steps:    flatten(c.Steps),
			outcomes: []GuestOutcome{{Path: "0", Op: "sleep", Kind: guard.OK, Value: json.RawMessage(value)}},
		}
	}
	outcomes := func(tuple string, fresh, primary observation) []guard.Departure {
		var out []guard.Departure
		for _, d := range e.checkWant(guard.Tuple{SDK: "go", Mode: guard.Mode(tuple)}, c, c.Steps, fresh, primary, guard.Effects{}, nil) {
			if d.Assertion == "result" || len(d.Assertion) > 7 && d.Assertion[:7] == "outcome" {
				out = append(out, d)
			}
		}
		return out
	}

	if got := outcomes("fresh", stopped, stopped); len(got) != 0 {
		t.Errorf("the stopped fresh half compared the wake's outcomes: %v", got)
	}
	if got := outcomes("wake", stopped, resumed(`"v1"`)); len(got) != 0 {
		t.Errorf("a wake that answered the stated value departed: %v", got)
	}
	got := outcomes("wake", stopped, resumed(`"v2"`))
	if len(got) != 1 || got[0].Assertion != "outcome@0.value" {
		t.Errorf("a wake that answered the wrong value gave %v, want one outcome@0.value departure", got)
	}
	// The skip is the stopped run's alone: a fresh half that COMPLETED is a case with no wake in it, and its outcomes are compared as before.
	whole := c
	whole.Replay = &guard.Replay{Expect: "recorded"}
	if got := e.checkWant(guard.Tuple{SDK: "go", Mode: "fresh"}, whole, whole.Steps, stopped, stopped, guard.Effects{}, nil); len(got) == 0 {
		t.Errorf("a recorded-replay case's fresh tuple skipped its outcomes")
	}
}
