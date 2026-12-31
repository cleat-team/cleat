package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"

	"github.com/cleat-team/cleat/monitoring/prometheus"
)

// cleatComplete stores the workflow result delivered via cleat_complete host import.
// This decouples workflow completion from Go WASI runtime shutdown behavior.
type cleatComplete struct {
	Result *string // JSON result (status=0)
	Error  *string // error message (status=1)
}

var cleatCompleteKey struct{}

// DefaultMemoryLimitPages is the default max WASM linear memory (4096 pages = 256 MiB).
//
// It was 512 pages (32 MiB) until cleat#4171 (owner decision, 2026-11-19). The 32 came from the old wazero default and had no sizing
// rationale; it is a CEILING on what a guest may grow to, not a reservation, so a small workflow pays nothing for the higher number.
// It is also what a .NET guest needs room under: it cannot start below 52 MiB (measured on a 704 KB hello-world, cleat#4077), which the
// old default only cleared through a per-language floor that this change retired because the default now clears it for every language.
const DefaultMemoryLimitPages = 4096

var wazeroInitOnce sync.Once

// Runtime wraps a wazero runtime with pre-registered host function imports.
type Runtime struct {
	wazeroRuntime wazero.Runtime
	// stdout/stderr are NOT goroutine-safe — they are shared across callers
	// of InstantiateModuleNamed.
	//
	// This used to say "concurrent execution must use the
	// wazeroBackend.Execute() path, which uses per-backend buffers". That type
	// was deleted in #459 and the last caller of the per-execution variant
	// (instantiateModuleNamedWithWriters) went with the component decomposition
	// path in IMPROVEMENT-PLAN 3.65, so the variant is gone too. Concurrent
	// execution now means the wasmtime backend, which does not touch these at
	// all. What remains true is the warning itself: anything that instantiates
	// through this Runtime concurrently races on them.
	stdout           bytes.Buffer
	stderr           bytes.Buffer
	callTimeout      time.Duration // per-call WASM execution timeout (0 = none)
	MemoryLimitPages uint32        // max WASM linear memory in pages (64KB each)
	fuelLimit        uint64        // max WASM fuel (function calls) per invocation; 0 = no limit
	Metrics          *prometheus.Metrics

	// starts holds one *liveStart per module InitModule has run _start for
	// (api.Module -> *liveStart). It is what orders a later export call, module
	// close or runtime close after that _start (cleat#5292). The zero value is
	// ready for use. A record is removed when closeModule closes the module; a
	// module closed some other way (a plain mod.Close, or proc_exit) keeps its
	// small record until the Runtime is dropped.
	starts sync.Map
}

// liveStart is InitModule's record of one module's _start goroutine, kept so
// that what happens to the module afterwards can be ordered against it.
//
// wazero runs a module on one goroutine at a time: ensureResourcesClosed
// writes ModuleInstance.Sys with no lock, WASI calls read it on the guest's
// goroutine, and MemoryInstance.Grow reassigns the buffer Size reads. InitModule
// returns at its grace with _start still running, so without this record
// nothing orders a close or an export call after it.
type liveStart struct {
	mu sync.Mutex
	// finished is set, under mu, by the _start goroutine once start.Call has
	// returned.
	finished bool
	// closeOnFinish is set, under mu, by closeModule when it was called while
	// _start was running; the _start goroutine then closes the module itself.
	closeOnFinish bool
	// done is closed by the _start goroutine as the very last thing it does,
	// after any close it was handed. A receive from it therefore orders the
	// receiver after everything _start did and after that close.
	done chan struct{}
}

// waitStart blocks until the _start InitModule launched for mod has returned,
// or ctx ends. A module InitModule never ran _start for has no record and does
// not wait. The receive from done is the happens-before edge the export call
// needs: after it, the caller may use the module's memory and state exactly as
// it would after a synchronous _start.
func (r *Runtime) waitStart(ctx context.Context, mod api.Module) error {
	v, ok := r.starts.Load(mod)
	if !ok {
		return nil
	}
	done := v.(*liveStart).done
	// A finished _start wins over a cancelled ctx: with both ready, select picks
	// at random, and refusing a call that has nothing to wait for would be wrong.
	select {
	case <-done:
		return nil
	default:
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// closeModule closes mod without running wazero's close concurrently with
// mod's _start (cleat#5292). It returns without waiting and, when _start is
// still running, without closing: the module may still be open on return, and
// the _start goroutine closes it itself once start.Call returns. That keeps
// ensureResourcesClosed, which writes ModuleInstance.Sys, on the one goroutine
// that is allowed to touch the module, and keeps the caller from blocking on a
// guest that never returns. A module with no record (no _start, or one that
// InitModule never ran) is closed at once.
//
// The cost of the hand-off is that a _start that never returns leaves the
// module open until Runtime.Close. Closing it early would not have stopped
// that guest either (wazero cannot interrupt a compute-bound one).
func (r *Runtime) closeModule(ctx context.Context, mod api.Module) error {
	v, ok := r.starts.Load(mod)
	if !ok {
		return mod.Close(ctx)
	}
	ls := v.(*liveStart)
	ls.mu.Lock()
	if !ls.finished {
		ls.closeOnFinish = true
		ls.mu.Unlock()
		return nil
	}
	ls.mu.Unlock()
	r.starts.Delete(mod)
	return mod.Close(ctx)
}

// Stdout returns captured stdout output from the most recent module.
func (r *Runtime) Stdout() string { return r.stdout.String() }

// Stderr returns captured stderr output from the most recent module.
func (r *Runtime) Stderr() string { return r.stderr.String() }

// NewRuntime creates a Runtime with all cleat_* host functions and the plugin_call
// host function registered on the "env" module. WASI preview1 is also instantiated
// for Go wasip1 support. Plugin host functions are registered via the Engine's
// PluginRegistry — not through NewRuntime.
//
// Floating-point determinism architecture:
//
// WASM floating-point (f32/f64) operations follow IEEE 754-2019, which guarantees
// bit-identical results for the same operations on the same inputs across all
// compliant hardware. wazero's interpreter mode (the default for cleat workflows)
// implements strict IEEE 754 semantics without any "fast math" optimizations that
// could break determinism.
//
// However, there are important gotchas:
//  1. NaN payloads: IEEE 754 allows multiple bit patterns for NaN. WASM f32/f64
//     operations that produce NaN may return different NaN payloads across CPU
//     architectures or wazero versions. This is only a problem if NaN payloads
//     affect control flow (e.g., comparing NaN values).
//  2. Denormal numbers: Some CPUs implement "flush-to-zero" for denormals,
//     while others preserve them. wazero's interpreter preserves denormals.
//  3. Compiler optimizations: The host Go compiler may apply FMA (fused
//     multiply-add) or other optimizations that change the exact order of
//     floating-point operations. wazero's WASM interpreter does not apply
//     such optimizations to WASM code.
//
// Best practice: avoid floating-point in workflow control flow conditions.
// Use math.Float64bits()/math.Float32bits() for exact bitwise comparison, or
// use integer arithmetic. See docs/determinism.md for more details.
func NewRuntime(ctx context.Context, memoryLimitPages uint32, instructionLimit uint64) (*Runtime, error) {
	if memoryLimitPages == 0 {
		memoryLimitPages = DefaultMemoryLimitPages
	}
	wazeroInitOnce.Do(func() {
		dummy := wazero.NewRuntime(context.Background())
		dummy.Close(context.Background())
	})

	rtCfg := wazero.NewRuntimeConfigCompiler().
		WithCoreFeatures(api.CoreFeaturesV2 | experimental.CoreFeaturesExtendedConst).
		WithMemoryLimitPages(memoryLimitPages)
	rt := wazero.NewRuntimeWithConfig(ctx, rtCfg)

	r := &Runtime{wazeroRuntime: rt, callTimeout: 30 * time.Second, MemoryLimitPages: memoryLimitPages, fuelLimit: instructionLimit}

	// WASI is required by Go wasip1 modules for goroutine/stack management.
	//
	// This comment used to say clock_time_get and random_get were "stubbed out
	// so that workflow code calling time.Now() or crypto/rand through WASI
	// panics". Neither was true: the next two statements export the standard
	// WASI functions, random_get was never touched, and nothing panicked.
	// cleat#1300. Determinism for those two is applied to the GUEST's module
	// config in InstantiateModuleNamed, which is where wazero reads the clock
	// from -- imports/wasi_snapshot_preview1/clock.go resolves it from the
	// CALLING module's sys context, not from this one's.
	wasiBuilder := rt.NewHostModuleBuilder(wasi_snapshot_preview1.ModuleName)
	wasi_snapshot_preview1.NewFunctionExporter().ExportFunctions(wasiBuilder)
	// Register reset_adapter_state, which is required by core modules
	// extracted from component model binaries produced by componentize-py.
	// In the full component model assembly this function is provided by the
	// WASI preview1 adapter; here we provide a no-op stub since the adapter
	// layer has been stripped during component decomposition.
	wasiBuilder.NewFunctionBuilder().WithFunc(
		func(ctx context.Context, m api.Module) {},
	).Export("reset_adapter_state")
	// Instantiate WASI with a Sys context so clock_time_get has something to
	// read rather than panicking on a nil mod.Sys.
	//
	// IT DOES NOT MAKE THE GUEST DETERMINISTIC and never did -- the guest is a
	// different module instance and supplies its own sys context. Keeping the
	// zero values here because this module's clock is never consulted by
	// anything; moving them onto the guest is what would be wrong, since a
	// monotonic clock that returns zero makes the Go runtime throw
	// "fatal error: nanotime returning zero" before user code runs (measured,
	// cleat#1300). The guest's real configuration is in InstantiateModuleNamed.
	// Compiled TWICE, deliberately. The first compile is the stock surface and
	// exists only to read each function's declared signature; applyWasiPolicyWazero
	// then re-exports the refused ones as traps carrying those exact types, and
	// the second compile is the module the guest actually links against. See
	// applyWasiPolicyWazero for why a transcribed signature would be a
	// link-time break rather than a refusal. cleat#1381.
	stockWasi, err := wasiBuilder.Compile(ctx)
	if err != nil {
		return nil, fmt.Errorf("host: compiling WASI module: %w", err)
	}
	applyWasiPolicyWazero(wasiBuilder, stockWasi)
	if err := stockWasi.Close(ctx); err != nil {
		return nil, fmt.Errorf("host: closing the stock WASI module: %w", err)
	}
	wasiCompiled, err := wasiBuilder.Compile(ctx)
	if err != nil {
		return nil, fmt.Errorf("host: compiling WASI module: %w", err)
	}
	wasiConfig := wazero.NewModuleConfig().
		WithWalltime(func() (int64, int32) { return 0, 0 }, sys.ClockResolution(1)).
		WithNanotime(func() int64 { return 0 }, sys.ClockResolution(1))
	if _, err := rt.InstantiateModule(ctx, wasiCompiled, wasiConfig); err != nil {
		return nil, fmt.Errorf("host: instantiating WASI module: %w", err)
	}

	// TeaVM runtime stubs — required by TeaVM-compiled Java WASM modules.
	// These are minimal no-op stubs that satisfy the "teavm" import namespace.
	teavmBuilder := rt.NewHostModuleBuilder("teavm")
	teavmBuilder.NewFunctionBuilder().
		WithFunc(func(_ context.Context, _ api.Module, chars uint32, count uint32) {}).
		Export("putwcharsOut")
	teavmBuilder.NewFunctionBuilder().
		WithFunc(func(ctx context.Context) float64 { return float64(handlerFromContext(ctx).Now(ctx)) }).
		Export("currentTimeMillis")
	teavmBuilder.NewFunctionBuilder().
		WithFunc(func(_ context.Context, _ api.Module, ptr uint32) {}).
		Export("logString")
	teavmBuilder.NewFunctionBuilder().
		WithFunc(func(_ context.Context, _ api.Module, ptr uint32) {}).
		Export("logInt")
	teavmBuilder.NewFunctionBuilder().
		WithFunc(func(_ context.Context, _ api.Module) {}).
		Export("logOutOfMemory")
	if _, err := teavmBuilder.Instantiate(ctx); err != nil {
		rt.Close(ctx)
		return nil, fmt.Errorf("host: instantiating teavm module: %w", err)
	}

	// Build the "env" host module that provides cleat_* imports.
	envBuilder := rt.NewHostModuleBuilder("env")

	// Stub for AssemblyScript abort — required by AS-compiled WASM modules.
	envBuilder.NewFunctionBuilder().
		WithFunc(func(_ context.Context, _ api.Module, msg, file, line, col uint32) {}).
		Export("abort")

	registerHostFunctions(envBuilder, r)
	if _, err := envBuilder.Instantiate(ctx); err != nil {
		rt.Close(ctx)
		return nil, fmt.Errorf("host: instantiating env module: %w", err)
	}

	return r, nil
}

// Close releases all resources held by the runtime.
//
// It first waits for every _start InitModule launched to return, because
// closing the wazero runtime closes each module it holds, and that close must
// not overlap a guest still running on its own goroutine (cleat#5292). The wait
// is bounded by ctx and by nothing else: when ctx ends first, Close goes ahead
// and closes anyway, which is the caller's explicit decision to stop waiting
// and is the old, racy behaviour for that case. A caller that passes a ctx with
// no deadline and owns a guest whose _start never returns will therefore wait
// without limit; a Go guest's _start returns, so none of the built-in callers
// is one.
func (r *Runtime) Close(ctx context.Context) error {
	r.starts.Range(func(_, v any) bool {
		select {
		case <-v.(*liveStart).done:
			return true
		default:
		}
		select {
		case <-v.(*liveStart).done:
			return true
		case <-ctx.Done():
			return false
		}
	})
	return r.wazeroRuntime.Close(ctx)
}

// CompileModule pre-compiles a WASM binary for repeated instantiation.
func (r *Runtime) CompileModule(ctx context.Context, wasmBytes []byte) (wazero.CompiledModule, error) {
	return r.wazeroRuntime.CompileModule(ctx, wasmBytes)
}

// InstantiateModule creates a new module instance without running _start.
// Use InitModule to start the Go runtime afterwards.
func (r *Runtime) InstantiateModule(ctx context.Context, compiled wazero.CompiledModule) (api.Module, error) {
	return r.InstantiateModuleNamed(ctx, compiled, "")
}

// InstantiateModuleNamed instantiates a compiled module with the given name.
// Named modules can be imported by other modules via wazero's module linking.
// This is used when instantiating plugin modules alongside the workflow
// module so that the workflow can import from named plugin modules.
// If name is empty, the module gets wazero's default unnamed module config.
func (r *Runtime) InstantiateModuleNamed(ctx context.Context, compiled wazero.CompiledModule, name string) (api.Module, error) {
	r.stdout.Reset()
	r.stderr.Reset()
	config := wazero.NewModuleConfig().
		WithName(name).
		WithStdout(&r.stdout).
		WithStderr(&r.stderr).
		WithStartFunctions()
	config = withDeterministicClockAndEntropy(ctx, config)
	return r.wazeroRuntime.InstantiateModule(ctx, compiled, config)
}

// initStartGrace bounds how long InitModule waits for _start before it reports
// the module ready. A Go wasip1 _start runs main(), which blocks to keep the
// module alive, so in the normal case this is the wait that ends InitModule.
const initStartGrace = 5 * time.Millisecond

// InitModule starts the Go wasip1 runtime by calling _start in a background
// goroutine. _start initializes WASI and calls main() which blocks to keep
// the module alive. After waiting for _start to finish, fail, or outlast a
// short grace period, the module can accept export calls.
//
// Readiness is decided from the goroutine's own signals only: ctx, errCh
// (a failed _start), done (a finished one) and initStartGrace. InitModule does
// not touch the module's memory while _start can run.
//
// Until cleat#5288 it also polled mod.Memory().Size() from this goroutine,
// as a liveness check, while _start ran guest code on the other one. wazero's
// MemoryInstance.Grow writes the instance on _start's goroutine, so a guest
// memory.grow raced the Size() read -- a data race under the Go memory model,
// reported by the scheduled -race run, not an artefact of the test. The read
// carried no information either: InstantiateModuleNamed instantiates memory
// before _start runs, so Size() > 0 held on the first poll for any module with
// at least one page, and the poll's only effect was a 100µs wait. It also
// failed on the modules it did not suit. mod.Memory() returned a nil
// *MemoryInstance inside a non-nil interface for a module with no memory, so
// the `mem != nil` guard passed and Size() panicked on the nil pointer. A
// zero-page memory never satisfied `Size() > 0`, and the loop never looked at
// done, so it spun until ctx ended even after _start had succeeded.
//
// For non-Go modules (e.g., Rust, C) that don't have _start, this is a no-op.
//
// A grace exit returns while _start may still be running, and that is not
// changed: the grace bounds how long this call holds its caller. What it no
// longer leaves unordered is what happens to the module afterwards (cleat#5292).
// wazero runs one goroutine per module, and ensureResourcesClosed writes
// ModuleInstance.Sys beside a guest that reads it on every WASI call, so
// InitModule records the _start goroutine in r.starts and:
//
//   - CallExportWithSuspend waits for _start to return (waitStart) before it
//     reads the module's memory or calls an export;
//   - closeModule does not close a module whose _start is running; it hands the
//     close to the _start goroutine, which runs it as its last act and so is the
//     only goroutine that ever runs ensureResourcesClosed against that guest;
//   - Runtime.Close waits for these, bounded by its ctx.
//
// A bounded wait inside this function could not do that: it either hangs on a
// _start that never returns or gives up and falls back to the race.
func (r *Runtime) InitModule(ctx context.Context, mod api.Module) error {
	start := mod.ExportedFunction("_start")
	if start == nil {
		return nil
	}

	// Run _start in a goroutine. When it completes, the Go WASI runtime
	// has fully initialized its function table, so we can call exports
	// without call_indirect traps. We track completion via a done channel
	// so the caller can wait for the runtime to be ready rather than
	// sleeping a fixed interval.
	done := make(chan struct{})
	errCh := make(chan error, 1)
	// Registered before the goroutine starts, so a closeModule or waitStart that
	// follows this call always finds it. The record's own channel is separate
	// from done above: done is the grace's signal and closes first, ls.done is
	// the ordering signal and closes after any handed-off close.
	ls := &liveStart{done: make(chan struct{})}
	r.starts.Store(mod, ls)
	go func() {
		defer func() {
			// errCh first and unconditionally before close(done): the select
			// below depends on the send happening before the close.
			if r := recover(); r != nil {
				errCh <- fmt.Errorf("host: _start panicked: %v", r)
			}
			close(done)
			// _start has returned (or panicked). Take the close that was handed
			// to this goroutine, if any, then publish completion. The close runs
			// here, with the guest no longer running, so nothing it writes is
			// shared with guest code; and ls.done closes after it, so a waiter
			// that sees ls.done also sees the module closed.
			ls.mu.Lock()
			ls.finished = true
			closeNow := ls.closeOnFinish
			ls.mu.Unlock()
			if closeNow {
				mod.Close(context.Background())
				r.starts.Delete(mod)
			}
			close(ls.done)
		}()
		// The returned error is reported, not discarded. errCh is read in
		// two places below, but until this it was only ever WRITTEN on
		// panic -- and wazero signals a trap by returning an error, not by
		// panicking. So the common failure was thrown away while the rare one
		// was caught, `close(done)` still fired, and InitModule returned nil
		// for a module whose _start had trapped: a guest that failed to
		// initialise reported success, and the first export call afterwards
		// failed somewhere unrelated.
		//
		// exit(0) is NOT a failure and must not be reported as one. A Go
		// wasip1 _start runs main() and terminates via proc_exit, which wazero
		// surfaces as *sys.ExitError -- the normal path for every Go guest.
		// Only a non-zero exit code, or any other error, means initialisation
		// actually failed.
		if _, err := start.Call(ctx); err != nil {
			var exitErr *sys.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 0 {
				return
			}
			errCh <- fmt.Errorf("host: _start failed: %w", formatWasmCallError(err))
		}
	}()

	// Wait for _start to fail, finish, or outlast the grace period. If _start
	// blocks (e.g., on a host import in main()) the grace exit returns nil: the
	// Go runtime's function table is populated early during _start, so the
	// remaining init is non-critical. No branch reads the module's memory.
	grace := time.NewTimer(initStartGrace)
	defer grace.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errCh:
		return err
	case <-done:
		// _start finished -- which includes finishing by failing, so
		// errCh must be drained before this is called success.
		//
		// Listing `<-done` and `<-errCh` as sibling cases is not enough.
		// The goroutine sends on errCh (buffered, cap 1) and only then
		// runs the deferred close(done), so on a trap BOTH cases are
		// ready at once and Go picks uniformly at random: roughly half
		// the time this returned nil for a guest whose _start had
		// trapped, which is the exact bug the error plumbing was added
		// to fix.
		//
		// It reproduced as a ~5% flake in
		// TestInitModuleReportsATrappingStart -- 3 failures in 60 runs
		// under `-cpu 1`, measured 2026-09-01, and once in CI on an
		// unrelated docs PR. It did not reproduce at all with the
		// default GOMAXPROCS on an idle machine, because the trap then
		// reached errCh before the first 100µs backoff elapsed and the
		// select that waited for it caught it. The window opened when
		// the poller reached this point first.
		//
		// The send happens-before the close, so a non-blocking receive
		// here sees any error that exists.
		select {
		case err := <-errCh:
			return err
		default:
			return nil
		}
	case <-grace.C:
		// _start is still running (likely blocked on a host import in
		// main()). A trap that landed as the timer fired makes this case and
		// the errCh case ready together, and Go picks at random, so errCh is
		// drained without blocking before this is called success.
		select {
		case err := <-errCh:
			return err
		default:
			return nil
		}
	}
}

// InstantiateAndInit compiles, instantiates, and initialises a WASM module.
// Convenience wrapper used by tests and the worker.
func (r *Runtime) InstantiateAndInit(ctx context.Context, wasmBytes []byte) (api.Module, error) {
	compiled, err := r.CompileModule(ctx, wasmBytes)
	if err != nil {
		return nil, fmt.Errorf("host: compile: %w", err)
	}
	// Note: compiled.Close is deferred to the caller via mod.Close.
	mod, err := r.InstantiateModule(ctx, compiled)
	if err != nil {
		compiled.Close(ctx)
		return nil, fmt.Errorf("host: instantiate: %w", err)
	}
	if err := r.InitModule(ctx, mod); err != nil {
		// InitModule can fail on ctx with _start still running (cleat#5292).
		r.closeModule(ctx, mod)
		return nil, fmt.Errorf("host: init: %w", err)
	}
	return mod, nil
}

// wasmTrapError wraps a WASM trap/exit error with a formatted message
// that includes the stack trace with DWARF-resolved source locations.
type wasmTrapError struct {
	cause error
	msg   string
}

func (e *wasmTrapError) Error() string { return e.msg }

// Unwrap preserves the original error so errors.Is/errors.As still work.
func (e *wasmTrapError) Unwrap() error { return e.cause }

// GuestReturnedError marks a failure the guest reported deliberately, by
// calling cleat_complete with a non-empty error, as opposed to a trap.
//
// The distinction is not cosmetic. A trap means the module faulted -- an
// unreachable, a bad memory access, an exhausted limit -- and the reader
// should be looking at the runtime. A guest-returned error means the workflow
// ran correctly and said it had failed, and the reader should be looking at
// their own error text. Before this type existed both arrived as a plain
// error, so resolveWasmTrap labelled every one of them "wasm trap:" and sent
// readers hunting a memory fault that never happened.
//
// It carries no message of its own: the backend has already built one, and
// wrapping would add a prefix. This exists to be found with errors.As.
// See IMPROVEMENT-PLAN.md 3.23.
type GuestReturnedError struct {
	Err error
}

func (e *GuestReturnedError) Error() string { return e.Err.Error() }

// Unwrap exposes the guest's own error, so errors.Is and errors.As reach
// it through the GuestReturnedError wrapper.
func (e *GuestReturnedError) Unwrap() error { return e.Err }

// formatWasmCallError formats an error from a wazero function call into a
// human-readable WASM stack trace.
//
// wazero's engine already resolves DWARF source locations and embeds the
// stack trace in the error message. This function classifies the error and
// produces a clean format.
//
// For ExitError (from proc_exit / context cancellation), we report the
// exit code. For WASM trap errors, wazero's message already includes the
// full stack trace with file:line locations resolved from DWARF debug info
// (when the module was compiled with debug symbols, which is the default
// for Go `GOOS=wasip1 GOARCH=wasm` builds). We replace the "wasm error:"
// prefix with "wasm trap:" for consistency.
//
// If DWARF info is not available (e.g., the module was stripped), the
// wazero message falls back to raw function indices and instruction offsets.
func formatWasmCallError(err error) error {
	// ExitError: the module called proc_exit (e.g., Go's os.Exit) or context
	// was cancelled. These don't carry stack trace info.
	var exitErr *sys.ExitError
	if errors.As(err, &exitErr) {
		switch exitErr.ExitCode() {
		case sys.ExitCodeContextCanceled:
			return &wasmTrapError{cause: err, msg: "wasm trap: context canceled"}
		case sys.ExitCodeDeadlineExceeded:
			return &wasmTrapError{cause: err, msg: "wasm trap: deadline exceeded"}
		default:
			return &wasmTrapError{
				cause: err,
				msg:   fmt.Sprintf("wasm trap: exit(code=%d)", exitErr.ExitCode()),
			}
		}
	}

	// Trap error: wazero's format already includes the stack trace with
	// DWARF-resolved source locations (file:line). Replace the "wasm error:"
	// prefix with "wasm trap:" for consistency.
	//
	// Example wazero output:
	//   wasm error: unreachable
	//   wasm stack trace:
	//       env.cleat_call(i32,i32,i32,i32,i32,i32,i32,i32)
	//           0x1234: /build/workflow.go:42:5
	//       main.handler(i32,i32)
	//           0x5678: /build/workflow.go:15:7
	errMsg := err.Error()
	if strings.Contains(errMsg, "wasm error:") {
		errMsg = strings.Replace(errMsg, "wasm error:", "wasm trap:", 1)
		return &wasmTrapError{cause: err, msg: errMsg}
	}

	// Fallback: unknown error type — wrap with "wasm trap:" prefix.
	return &wasmTrapError{cause: err, msg: fmt.Sprintf("wasm trap: %s", errMsg)}
}

// fuelMeter implements wazero's FunctionListenerFactory and FunctionListener
// to provide fuel-based instruction metering. It tracks consumed function calls
// and shuts down the module when the fuel budget is exhausted.
type fuelMeter struct {
	remaining atomic.Uint64
	Metrics   *prometheus.Metrics
}

// NewFunctionListener satisfies FunctionListenerFactory. It returns itself as
// a shared listener since the meter is not per-function.
func (fm *fuelMeter) NewFunctionListener(_ api.FunctionDefinition) experimental.FunctionListener {
	return fm
}

// Before implements FunctionListener. Each function call consumes one unit of
// fuel. When the budget is exhausted, the module is closed to stop execution.
func (fm *fuelMeter) Before(ctx context.Context, mod api.Module, _ api.FunctionDefinition, _ []uint64, _ experimental.StackIterator) {
	if fm.remaining.Add(^uint64(0)) == 0 { // decrement by 1
		if fm.Metrics != nil {
			fm.Metrics.RecordWasmFuelExhausted(ctx)
		}
		mod.CloseWithExitCode(context.Background(), 1)
	}
}

// After implements FunctionListener (no-op).
func (fm *fuelMeter) After(_ context.Context, _ api.Module, _ api.FunctionDefinition, _ []uint64) {}

// Abort implements FunctionListener (no-op).
func (fm *fuelMeter) Abort(_ context.Context, _ api.Module, _ api.FunctionDefinition, _ error) {}

// fuelExhaustedError is returned when a WASM module exhausts its fuel budget.
var fuelExhaustedError = fmt.Errorf("wasm trap: instruction limit exceeded (fuel exhausted)")

// ErrSuspended is returned by CallExport when the workflow suspends.
var ErrSuspended = fmt.Errorf("workflow suspended")

// CallExport invokes an exported WASM function with JSON input.
// It writes inputJSON into the module's linear memory, calls the export,
// and decodes the int64 result per the exports.go convention.
// If the export returns the suspend sentinel, it returns ("", nil, ErrSuspended).
func (r *Runtime) CallExport(ctx context.Context, mod api.Module, exportName string, inputJSON []byte) (string, error) {
	result, suspended, err := r.CallExportWithSuspend(ctx, mod, exportName, inputJSON)
	if err != nil {
		return "", err
	}
	if suspended {
		return "", ErrSuspended
	}
	return result, nil
}

// CallExportWithSuspend invokes an exported WASM function and detects suspension.
func (r *Runtime) CallExportWithSuspend(ctx context.Context, mod api.Module, exportName string, inputJSON []byte) (result string, suspended bool, err error) {
	// Recover from WASM panics/traps so the caller (Engine.run) can invoke registered defers.
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("host: export %q panicked: %v", exportName, r)
		}
	}()

	// Before anything below reads the module's memory or calls into it: _start,
	// if InitModule launched one and returned at its grace, may still be running
	// on another goroutine, and wazero's MemoryInstance and ModuleInstance are
	// not safe to share with it (cleat#5292). On ctx ending first, no guest code
	// has run for this call.
	if werr := r.waitStart(ctx, mod); werr != nil {
		return "", false, fmt.Errorf("host: export %q: _start has not finished: %w", exportName, werr)
	}

	fn := mod.ExportedFunction(exportName)
	if fn == nil {
		return "", false, fmt.Errorf("host: export %q not found: %w", exportName, ErrExportNotFound)
	}

	mem := mod.Memory()
	if mem == nil {
		return "", false, fmt.Errorf("host: module has no exported memory")
	}

	// Place scratch buffers at the end of current WASM memory to avoid
	// collision with the module's heap, but never below the legacy 10 MiB
	// offset. Some WASM SDKs (Java/TeaVM, AssemblyScript) hardcode the
	// 10 MiB convention and will break if the buffer moves lower.
	currentSize := mem.Size()
	scratchBase, scratchErr := scratchBaseFor(uint64(currentSize), OutBufSize)
	if scratchErr != nil {
		return "", false, scratchErr
	}
	inputOffset := scratchBase
	outputOffset := scratchBase + OutBufSize

	// Grow memory to fit our scratch region.
	needed := outputOffset + OutBufSize
	if currentSize < needed {
		pagesNeeded := (needed - currentSize + wasmPageSize - 1) / wasmPageSize
		if _, ok := mem.Grow(pagesNeeded); !ok {
			return "", false, fmt.Errorf("host: memory grow failed: needed %d bytes (%d pages), current %d bytes, memory limit %d pages", needed, pagesNeeded, currentSize, r.MemoryLimitPages)
		}
	}

	// Write input JSON into WASM memory.
	if len(inputJSON) > 0 {
		if ok := mem.Write(inputOffset, inputJSON); !ok {
			return "", false, fmt.Errorf("host: write input JSON to WASM memory at offset %d failed", inputOffset)
		}
	}

	// Apply per-call WASM execution timeout if configured.
	callCtx := ctx
	var cancel context.CancelFunc
	if r.callTimeout > 0 {
		callCtx, cancel = context.WithTimeout(ctx, r.callTimeout)
		defer cancel()
	}

	// Call the export: func(argsPtr, argsLen, outPtr, maxOutLen uint32) int64
	//
	// When the WASM module traps (unreachable, OOB memory, etc.),
	// wazero's engine recovers and returns an error with a stack trace.
	// If the module was compiled with DWARF debug info (default for
	// Go wasip1 builds), the stack trace includes source file:line
	// locations. If DWARF is unavailable (stripped binary), the
	// trace falls back to raw function indices and offsets.
	// See formatWasmCallError for the formatting logic.

	// Set up fuel metering if an instruction limit is configured.
	// wazero's function listener API is used to count function calls;
	// each call consumes one unit of fuel. When the budget is exhausted,
	// the module is closed, which surfaces as an ExitError to the caller.
	if r.fuelLimit > 0 {
		fm := &fuelMeter{Metrics: r.Metrics}
		fm.remaining.Store(r.fuelLimit)
		callCtx = experimental.WithFunctionListenerFactory(callCtx, fm)
	}

	// Create a cleatComplete struct and put it in the context.
	// The WASM export wrapper calls cleat_complete host import to store
	// the result before returning, so even if Go WASI subsequently calls
	// proc_exit (which returns as a fn.Call error), we can retrieve the result.
	complete := &cleatComplete{}
	callCtx = context.WithValue(callCtx, &cleatCompleteKey, complete)

	results, err := fn.Call(callCtx,
		uint64(inputOffset),
		uint64(len(inputJSON)),
		uint64(outputOffset),
		uint64(OutBufSize),
	)
	if err != nil {
		// Check for cleat_complete result before treating as error.
		// Go WASI runtime may call proc_exit after the export wrapper
		// has already stored the result via cleat_complete host import.
		if complete.Result != nil {
			return *complete.Result, false, nil
		}
		if complete.Error != nil {
			return "", false, fmt.Errorf("host: export %q failed: %s", exportName, *complete.Error)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return "", false, fmt.Errorf("host: export %q timed out after %v", exportName, r.callTimeout)
		}
		// Detect fuel exhaustion from module close within function listener.
		if r.fuelLimit > 0 {
			var exitErr *sys.ExitError
			if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 {
				return "", false, fuelExhaustedError
			}
		}
		return "", false, formatWasmCallError(err)
	}

	if len(results) == 0 {
		return "", false, fmt.Errorf("host: export %q returned no results. The WASM module may have panicked or returned void.", exportName)
	}

	// Check for suspend sentinel: (1 << 62).
	if results[0] == (1 << 62) {
		return "", true, nil
	}

	errCode, actualLen := decodeExportResult(results[0])

	// Detect output overflow: if WASM wrote more bytes than the buffer can hold,
	// the output was silently truncated. Return an error instead of partial data.
	if actualLen > OutBufSize {
		return "", false, fmt.Errorf("host: %s: output overflow: wrote %d bytes, buffer is %d bytes", exportName, actualLen, OutBufSize)
	}

	if errCode != 0 {
		errMsg := readWasmString(mem, outputOffset, minU32(actualLen, OutBufSize))
		return "", false, fmt.Errorf("host: %s: %s", exportName, errMsg)
	}

	response := readWasmString(mem, outputOffset, minU32(actualLen, OutBufSize))
	return response, false, nil
}
