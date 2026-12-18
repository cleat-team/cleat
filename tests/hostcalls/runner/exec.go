//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/bytecodealliance/wasmtime-go/v48"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
)

// S0 is the pinned start instant of every run, in Unix milliseconds. It is the workflow's start time and the engine clock (plus the run's wake
// offset), so two runs of one script write the same timestamps into the history and replay compares byte for byte. A future instant is deliberate: a
// history floor in the past would pull worker timestamps off the pinned clock. It is the instant engine's own host-trace tests pin.
const S0 = int64(4102444800000)

// Input is one execution.
type Input struct {
	// Entry is the exported function to run; the script guests export `run`.
	Entry string
	// Args is the JSON input; Nonce is the one the guest's brackets carry.
	Args  json.RawMessage
	Nonce string
	// History is replayed; nil starts fresh.
	History []engine.EventRecord
	// WakeMs moves the engine clock past S0, for a wake.
	WakeMs int64
	// ReturnsWord and FlagSources describe component identities to the trace (core identities need neither).
	ReturnsWord map[string]bool
	FlagSources map[string]engine.HostCallFlagSources
	// Boundaries; a nil one is replaced by an empty fake, so a run never reaches a real store.
	Caller   *RecordingCaller
	Promises *PromiseStore
	Children *ChildStore
	// Extra options (WithDeferPhase, WithStopAtLastStoppable) come last.
	Extra []engine.EngineOption
}

// Observed is what one execution left behind.
type Observed struct {
	Result  string
	History []engine.EventRecord
	Suspend *engine.SuspendResult
	// Err is the engine's own error (a replay divergence, for one); it is an observation and not a failure of the runner.
	Err string
	// Raw is every trace event in entry order, as the result file records it.
	Raw []guard.Dispatch
	// Clock counts the reads of the engine clock.
	Clock int
}

// Run executes the module once. The Wasmtime backend is created and closed per run, so no state leaks between a fresh run and its replay.
func Run(ctx context.Context, wasm []byte, in Input) (Observed, error) {
	backend, err := engine.NewWasmtimeBackend(ctx)
	if err != nil {
		return Observed{}, fmt.Errorf("wasmtime backend: %w", err)
	}
	defer backend.Close(ctx)
	if in.Caller == nil {
		in.Caller = &RecordingCaller{}
	}
	if in.Promises == nil {
		in.Promises = NewPromiseStore("w")
	}
	if in.Children == nil {
		in.Children = NewChildStore()
	}
	if in.Entry == "" {
		in.Entry = "run"
	}
	if in.Args == nil {
		in.Args = json.RawMessage(`{}`)
	}
	var (
		mu    sync.Mutex
		raw   []guard.Dispatch
		clock int
	)
	trace := engine.HostCallTraceOptions{
		Nonce: in.Nonce, ReturnsWord: in.ReturnsWord, FlagSources: in.FlagSources,
		Callback: func(e engine.HostCallTraceEvent) {
			mu.Lock()
			defer mu.Unlock()
			raw = append(raw, dispatch(e))
		},
	}
	opts := []engine.EngineOption{
		engine.WithBackends(engine.WasmtimeLanguages, backend),
		engine.WithWorkflowID(in.Promises.Workflow()),
		engine.WithWorkflowStartTime(S0),
		engine.WithClock(func() int64 {
			mu.Lock()
			clock++
			mu.Unlock()
			return S0 + in.WakeMs
		}),
		engine.WithPromiseStore(in.Promises),
		engine.WithChildWorkflowStore(in.Children),
	}
	opts = append(opts, in.Extra...)
	opts = append(opts, trace.AsEngineOption())
	e := engine.NewEngine(nil, in.Caller, opts...)
	result, history, suspend, _, _, runErr := e.Replay(ctx, wasm, in.Entry, in.Args, slices.Clone(in.History))
	out := Observed{Result: result, History: history, Suspend: suspend}
	mu.Lock()
	out.Raw, out.Clock = slices.Clone(raw), clock
	mu.Unlock()
	if runErr != nil {
		out.Err = runErr.Error()
	}
	return out, nil
}

func dispatch(e engine.HostCallTraceEvent) guard.Dispatch {
	d := guard.Dispatch{
		Seq: e.Seq, Kind: e.Kind, Identity: e.Identity, Bracket: e.Bracket, Refused: e.Refused, Stop: e.Stop, Suspends: e.Suspends,
		ABICode: e.ABICode, HandleIn: e.HandleIn, Answer: e.Answer, Status: e.Status, Reason: e.Reason,
	}
	if e.PairIn != nil {
		d.PairIn = &guard.Pair{Deadline: e.PairIn.Deadline, Attempt: e.PairIn.Attempt}
	}
	if e.PairOut != nil {
		d.PairOut = &guard.Pair{Deadline: e.PairOut.Deadline, Attempt: e.PairOut.Attempt}
	}
	return d
}

// Wat compiles a hand-built text module. The runner's own controls are written in it so that they exercise the real engine without a guest toolchain.
func Wat(text string) ([]byte, error) { return wasmtime.Wat2Wasm(text) }
