package guest

import (
	"encoding/json"
	"testing"

	"github.com/cleat-team/cleat/cleat"
)

func TestWakeLoopMarksOnlyAFinalReplay(t *testing.T) {
	for _, replayFinal := range []bool{false, true} {
		var calls int
		var now int64
		h := cleat.NewHostCalls(cleat.HostCallsOptions{
			Now: func() int64 { return now },
			DurableAwaitSignals: func([]string, int64) (string, string, bool, error) {
				return "wake", "", false, nil
			},
			SideEffectRecorded: func() (string, bool, error) {
				calls++
				switch {
				case calls == 2:
					now += 100
					return "w:1", true, nil
				case calls == 4 && replayFinal:
					now += 100
					return "w:2", true, nil
				default:
					return "", false, nil
				}
			},
			SideEffect: func(value string) (string, error) {
				now += 100
				return value, nil
			},
		})
		raw, err := WakeLoop(h, `{"mode":"signal","cycles":2,"wait_ms":12000}`)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Cycles []sample `json:"cycles"`
		}
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatal(err)
		}
		got := result.Cycles
		if len(got) != 2 || got[0].Replayed || got[1].Replayed != replayFinal || got[1].Wake != 400 {
			t.Fatalf("final replay=%v produced %#v", replayFinal, got)
		}
	}
}
