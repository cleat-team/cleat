//go:build cgo

package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"

	"github.com/bytecodealliance/wasmtime-go/v51"

	"github.com/cleat-team/cleat/engine"
	"github.com/cleat-team/cleat/tests/hostcalls/guard"
	cleatwasm "github.com/cleat-team/cleat/wasm"
)

// S0 is the pinned start instant of every run, in Unix milliseconds. It is the workflow's start time and the engine clock (plus the run's wake
// offset), so two runs of one script write the same timestamps into the history and replay compares byte for byte. A future instant is deliberate: a
// history floor in the past would pull worker timestamps off the pinned clock. It is the instant engine's own host-trace tests pin.
const S0 = int64(4102444800000)

// Input is one execution.
type Input struct {
	// Entry is the exported function to run; the Go and Python script guests export `run`. Empty means defaultEntry(the module): `run`, or the
	// C# guest's `conformance_script`, which is one of several entries in one component and is chosen by name.
	Entry string
	// Args is the JSON input; Nonce is the one the guest's brackets carry.
	Args  json.RawMessage
	Nonce string
	// History is replayed; nil starts fresh.
	History []engine.EventRecord
	// WakeMs moves the engine clock past S0, for a wake.
	WakeMs int64
	// AccessMark is the access-log index this run starts at: Observed.Accesses is the log's entries from there on. A wake pair shares one log
	// between its two runs, so the replay half sets this to the fresh half's length; a run with a log of its own leaves it 0, where Since and All
	// are the same list.
	AccessMark int
	// ReturnsWord and FlagSources describe component identities to the trace (core identities need neither).
	ReturnsWord map[string]bool
	FlagSources map[string]engine.HostCallFlagSources
	// Boundaries; a nil one is replaced by an empty fake, so a run never reaches a real store.
	Caller   *RecordingCaller
	Promises *PromiseStore
	Children *ChildStore
	// NoCaller says the case selected `host.stores: ["no-caller"]`: the caller stays nil, so the engine starts no goroutine for a send or a
	// schedule invoke. It is explicit because a nil Caller means "give me the empty fake" everywhere else.
	NoCaller bool
	// Signals and Updates are selected by the case's host block; nil means the engine has no such store, as the worker without one does.
	Signals *SignalStore
	Updates *UpdateStore
	// WorkflowStore, Fetcher and Plugins are selected the same way, by host.stores. Nil means the engine has no such store, which is the
	// observation a case makes when it asserts the engine's no-store refusal for a cron, fetch or plugin call.
	WorkflowStore *WorkflowStore
	Fetcher       *Fetcher
	Plugins       *Plugins
	// Log is the one access log the fakes and the `log` handler write to; a nil one is replaced by a fresh log.
	Log *AccessLog
	// WorkflowID is the id the engine runs under. It is empty for every run whose promise store supplies one (`Promises.Workflow()`); it is the
	// only source for a run that has no promise store (`NoPromiseStore`), where reading the id off the store would panic.
	WorkflowID string
	// NoPromiseStore leaves the promise store unset, so the engine answers every promise call with its no-store refusal
	// (errNoPromiseStore, engine/promises.go). It is selected by `host.stores: ["no-promise-store"]`.
	NoPromiseStore bool
	// Locks is the concurrency-key store; nil means the engine has none, which answers "acquired" on the scope path and is a no-op on the lock
	// path. It is selected by `host.stores: ["lock"]` or by any `lock:` seed.
	Locks *LockStore
	// Extra options (WithDeferPhase, WithStopAtLastStoppable) come last.
	Extra []engine.EngineOption
}

// Observed is what one execution left behind.
type Observed struct {
	Result     string
	History    []engine.EventRecord
	Suspension *engine.SuspendResult
	// Err is the engine's own error (a replay divergence, for one); it is an observation and not a failure of the runner.
	Err string
	// Raw is every trace event in entry order, as the result file records it.
	Raw []guard.Dispatch
	// Accesses is every access to an effect boundary (service, log, child, promise, signal_store, update, schedule_store, fetch, plugin), in order.
	Accesses []Access
}

// sharedBackend is the one Wasmtime backend every Run in this process executes on. It is created on first use and deliberately never closed: the
// process owns it, and a test binary exiting releases it. Its epoch-ticker goroutine and compiled-module cache therefore live as long as the test
// binary; that is the intended trade, and it is the worker's shape (one root backend for the process), so there is no cleanup hook.
//
// It used to be created and closed per run, and the cost of that is a component compile per run. A Python or C# guest is a ~20 MB component, and the
// compile is about 3.5 s of the 4-9 s a tuple takes (a fresh run and its replay each paid it; a wake tuple three times), so the Python leg's package
// ran 1775 s against its 1800 s `-timeout 30m` on develop and a few more tuples tipped it over (cleat#5164, 2026-12-22, `panic: test timed out after
// 30m0s` in hostcalls (python)). Measured from the CI logs: develop run 51157686561 package elapsed 1775.45 s over 268 python tuples.
//
// What the shared backend carries between runs is compiled code and nothing else. Engine.Replay already runs every execution on a `PerExecution`
// copy (a fresh handler, work data and store), which is the same shape the worker has, one root backend serving every workflow; the case's stores,
// clock, logger and trace callback are per Engine and are built per Run below. So a fresh run and its replay still share no state a guest can
// observe. The backend takes no per-run options here, so there is nothing a run could configure that the next would inherit.
var (
	sharedBackendMu sync.Mutex
	sharedBackend   engine.WasmBackend
)

func backendForRun(ctx context.Context) (engine.WasmBackend, error) {
	sharedBackendMu.Lock()
	defer sharedBackendMu.Unlock()
	if sharedBackend != nil {
		return sharedBackend, nil
	}
	b, err := engine.NewWasmtimeBackend(ctx)
	if err != nil {
		return nil, err
	}
	sharedBackend = b
	return sharedBackend, nil
}

// Run executes the module once, on the process's shared Wasmtime backend (see sharedBackend for what is and is not carried between runs).
func Run(ctx context.Context, wasm []byte, in Input) (Observed, error) {
	backend, err := backendForRun(ctx)
	if err != nil {
		return Observed{}, fmt.Errorf("wasmtime backend: %w", err)
	}
	// A nil caller is the empty fake unless the case asked for none: `no-caller` is the only way to run an engine whose `caller` is nil, which is
	// what makes a send or a schedule invoke start no goroutine.
	if in.Caller == nil && !in.NoCaller {
		in.Caller = &RecordingCaller{}
	}
	if in.Promises == nil && !in.NoPromiseStore {
		in.Promises = NewPromiseStore("w")
	}
	if in.Children == nil {
		in.Children = NewChildStore()
	}
	if in.Log == nil {
		in.Log = &AccessLog{}
	}
	// A fake that already has its own log keeps it (a test that shares one log across a fresh run and its replay); the others write to this run's.
	// The caller slot is skipped when the case selected no caller: `&in.Caller.Log` on a nil pointer panics before the engine is ever built. The
	// promise slot is skipped for the same reason under `no-promise-store`, where `&in.Promises.Log` would take a field's address through a nil
	// *PromiseStore.
	if in.Caller != nil {
		if in.Caller.Log == nil {
			in.Caller.Log = in.Log
		}
	}
	for _, slot := range []**AccessLog{&in.Children.Log} {
		if *slot == nil {
			*slot = in.Log
		}
	}
	if in.Promises != nil && in.Promises.Log == nil {
		in.Promises.Log = in.Log
	}
	if in.Locks != nil && in.Locks.Log == nil {
		in.Locks.Log = in.Log
	}
	if in.Signals != nil && in.Signals.Log == nil {
		in.Signals.Log = in.Log
	}
	if in.Updates != nil && in.Updates.Log == nil {
		in.Updates.Log = in.Log
	}
	// The three K1 fakes are nil unless the case selected them, so they are wired one by one rather than through the slot loop above: adding a
	// nil pointer to that loop would nil-deref on every run that selects nothing, which is every existing K3 tuple and both legs.
	if in.WorkflowStore != nil && in.WorkflowStore.Log == nil {
		in.WorkflowStore.Log = in.Log
	}
	if in.Fetcher != nil && in.Fetcher.Log == nil {
		in.Fetcher.Log = in.Log
	}
	if in.Plugins != nil && in.Plugins.Log == nil {
		in.Plugins.Log = in.Log
	}
	if in.Entry == "" {
		in.Entry = defaultEntry(wasm)
	}
	if in.Args == nil {
		in.Args = json.RawMessage(`{}`)
	}
	var (
		mu  sync.Mutex
		raw []guard.Dispatch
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
		engine.WithWorkflowID(workflowID(in)),
		engine.WithWorkflowStartTime(S0),
		engine.WithClock(func() int64 { return S0 + in.WakeMs }),
		engine.WithChildWorkflowStore(in.Children),
		engine.WithLogger(slog.New(NewLogHandler(in.Log, in.Nonce))),
	}
	if in.Promises != nil {
		opts = append(opts, engine.WithPromiseStore(in.Promises))
	}
	if in.Locks != nil {
		opts = append(opts, engine.WithConcurrencyKeyStore(in.Locks))
	}
	if in.Signals != nil {
		opts = append(opts, engine.WithSignalStore(in.Signals))
	}
	if in.Updates != nil {
		opts = append(opts, engine.WithUpdateStore(in.Updates))
	}
	if in.WorkflowStore != nil {
		opts = append(opts, engine.WithWorkflowStore(in.WorkflowStore))
	}
	if in.Fetcher != nil {
		opts = append(opts, engine.WithFetcher(in.Fetcher))
	}
	if in.Plugins != nil {
		opts = append(opts, engine.WithPluginRegistry(in.Plugins.Registry), engine.WithPluginStreamRegistry(in.Plugins.Streams))
	}
	opts = append(opts, in.Extra...)
	opts = append(opts, trace.AsEngineOption())
	// An explicitly nil interface, not a typed-nil *RecordingCaller: a typed nil is a non-nil ServiceCaller, so `s.engine.caller != nil` would be
	// true and the send/schedule goroutine would call a method on a nil receiver.
	var caller engine.ServiceCaller
	if in.Caller != nil {
		caller = in.Caller
	}
	e := engine.NewEngine(nil, caller, opts...)
	result, history, suspend, _, _, runErr := e.Replay(ctx, wasm, in.Entry, in.Args, slices.Clone(in.History))
	out := Observed{Result: result, History: history, Suspension: suspend}
	mu.Lock()
	out.Raw = slices.Clone(raw)
	mu.Unlock()
	out.Accesses = in.Log.Since(in.AccessMark)
	if runErr != nil {
		out.Err = runErr.Error()
	}
	return out, nil
}

// CSharpEntry is the C# script guest's entry name. The C# conformance project is ONE component holding every Group*.cs entry beside this one, so the
// engine must be told which to run (it folds the name into `__cleat_entry__`, engine/component_cgo.go); the Go and Python guests have one entry each,
// named `run`.
const CSharpEntry = "conformance_script"

// defaultEntry is the entry a module is run through when the Input names none. It reads the module's own `cleat.metadata` language stamp, the
// same one CheckDeclaredLanguage reads, and answers CSharpEntry for `csharp`; anything else, including bytes with no stamp (a core WAT test module)
// or none that parse, is `run`, which is what every runner path used before C# had a leg. Every path reaches this one line -- tuples, the bracket
// probe, d0, d0reg, the wake pair and the replay fixtures all go through Run -- so no caller threads an entry name.
func defaultEntry(wasm []byte) string {
	if meta, err := cleatwasm.ReadMetadata(wasm); err == nil && meta.Language == "csharp" {
		return CSharpEntry
	}
	return "run"
}

// workflowID is the id the engine runs under. The chain is the case's own id, else the promise store's (which is where every run took it from before
// `no-promise-store` existed), else the runner's default "w", which is the id NewPromiseStore is built with. The default matters: a hand-built Input
// that names no id still runs as workflow "w", the id its seeds are read back under (leg.go's fixture, k1_test.go's bare Inputs), and an empty id
// would run the engine on "" while the seeds stayed under "w".
func workflowID(in Input) string {
	if in.WorkflowID != "" {
		return in.WorkflowID
	}
	if in.Promises != nil {
		return in.Promises.Workflow()
	}
	return "w"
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
