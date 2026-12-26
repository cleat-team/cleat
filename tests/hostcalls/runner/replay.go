//go:build cgo

package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/cleat-team/cleat/engine"
)

// ReplayMode says what a replay is run against (section 3.5).
type ReplayMode string

const (
	// Recorded replays the history the fresh run wrote and expects the same observations.
	Recorded ReplayMode = "recorded"
	// Reenter replays the history a replay wrote, so a re-entry leaves history and tokens as they were.
	Reenter ReplayMode = "reenter"
	// Diverge replays an altered history and expects the engine to report the divergence.
	Diverge ReplayMode = "diverge"
	// Wake replays the history of a run that suspended, after the case's wake block has settled the objects it waited on. It is the replay of a
	// fresh run whose suspension is what the case is about, so the settlement is applied to the stores the fresh run used (wake.go).
	Wake ReplayMode = "wake"
)

// ReplayRun is a fresh run and what its replay did. Again is set only for Reenter.
type ReplayRun struct {
	Fresh, Replay Observed
	Again         *Observed
}

// RunReplay runs the module fresh and then replays it in the given mode. `fresh` and `replay` build the Input for each half, because the two halves
// run different scripts when a case states a replay variant (section 3.5), and because the boundary fakes carry state (their write logs, a settled
// promise) so a replay against a used fake would measure the fake. alter is applied to the history for Diverge.
func RunReplay(ctx context.Context, wasm []byte, fresh, replay func() Input, mode ReplayMode, alter func([]engine.EventRecord) []engine.EventRecord) (ReplayRun, error) {
	var out ReplayRun
	var err error
	if out.Fresh, err = Run(ctx, wasm, fresh()); err != nil {
		return out, err
	}
	history := out.Fresh.History
	if mode == Diverge {
		if alter == nil {
			return out, fmt.Errorf("replay mode %s needs an altered history", mode)
		}
		history = alter(cloneHistory(history))
	}
	in := replay()
	in.History = history
	if out.Replay, err = Run(ctx, wasm, in); err != nil {
		return out, err
	}
	if mode == Reenter {
		in = replay()
		in.History = out.Replay.History
		again, err := Run(ctx, wasm, in)
		if err != nil {
			return out, err
		}
		out.Again = &again
	}
	return out, nil
}

func cloneHistory(h []engine.EventRecord) []engine.EventRecord {
	return append([]engine.EventRecord(nil), h...)
}

// Same compares two observations byte for byte over everything a result file records: the guest's result, the history rows, the suspension, the engine
// error and the raw trace. It returns the name of the first field that differs, or "" when none does. S0 pins every timestamp, so two replays of one
// history are equal and an unpinned clock would show here.
func Same(a, b Observed) string {
	for _, f := range []struct {
		name string
		a, b any
	}{{"result", a.Result, b.Result}, {"history", a.History, b.History}, {"suspension", a.Suspension, b.Suspension}, {"engine error", a.Err, b.Err}, {"raw trace", a.Raw, b.Raw}} {
		x, _ := json.Marshal(f.a)
		y, _ := json.Marshal(f.b)
		if !bytes.Equal(x, y) {
			return f.name
		}
	}
	return ""
}
