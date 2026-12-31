//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tetratelabs/wazero/api"
)

// These tests pin cleat#5292, the two race classes cleat#5288 left in the wazero path:
//
//   - mod.Close against a live _start. A Go guest's _start blocks, so InitModule returns at its grace with _start still
//     running, and a close from the caller's goroutine then ran wazero's ensureResourcesClosed (it writes
//     ModuleInstance.Sys) beside the guest, which reads it on every WASI call.
//   - CallExportWithSuspend's mod.Memory()/Size()/Grow()/Write() beside a _start that runs memory.grow.
//
// Both are properties of wazero's one-goroutine-per-module model, so the fix orders the caller after _start rather than
// guarding the accesses: closeModule hands the close to the _start goroutine, and CallExportWithSuspend waits for _start.
//
// The guests are WAT, because what the tests need is a _start that is parked at a point the test controls and then makes
// the calls a Go guest makes (WASI reads of the module's Sys, memory.grow). They share the host import module below.
//
// Cleanup is NOT initModuleFixture's: no test here registers a plain mod.Close, which is the unordered close this change
// removes. Every test ends with the guest released and finished before the Runtime closes.

const (
	closeRaceHost      = "cleat_test_closerace"
	closeRaceLoopCount = 20000
)

// startBlocksThenCallsWASI parks _start in the `block` host import, then reads the module's Sys closeRaceLoopCount times
// through wasi_snapshot_preview1.clock_time_get, then calls `finished`. `finished` is only reached if the module's Sys was
// still there for every one of those reads. It exports a `run` that does nothing, so Execute and RunDefer have an export.
const startBlocksThenCallsWASI = `(module
  (import "cleat_test_closerace" "block" (func $block))
  (import "cleat_test_closerace" "finished" (func $finished))
  (import "wasi_snapshot_preview1" "clock_time_get" (func $clock (param i32 i64 i32) (result i32)))
  (memory (export "memory") 1)
  (func (export "_start")
    (local $i i32)
    (call $block)
    (loop $again
      (drop (call $clock (i32.const 0) (i64.const 0) (i32.const 64)))
      (local.set $i (i32.add (local.get $i) (i32.const 1)))
      (br_if $again (i32.lt_u (local.get $i) (i32.const 20000))))
    (call $finished))
  (func (export "run") (param i32 i32 i32 i32) (result i64) (i64.const 0))
)`

// startBlocksThenGrows parks _start in `block`, then grows its memory by one page, then calls `finished`. Its `run` export
// calls `entered` and succeeds with an empty result, so an export that was let in before _start finished is visible.
const startBlocksThenGrows = `(module
  (import "cleat_test_closerace" "block" (func $block))
  (import "cleat_test_closerace" "finished" (func $finished))
  (import "cleat_test_closerace" "entered" (func $entered))
  (memory (export "memory") 1)
  (func (export "_start")
    (call $block)
    (drop (memory.grow (i32.const 1)))
    (call $finished))
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (call $entered)
    (i64.const 0))
)`

// closeRaceGuest is one instantiated guest whose _start the test controls.
type closeRaceGuest struct {
	rt  *Runtime
	mod api.Module

	release     chan struct{} // closed to let _start out of `block`
	releaseOnce sync.Once
	blocked     chan struct{} // closed when _start has entered `block`
	blockedOnce sync.Once
	finished    chan struct{} // closed when _start has reached `finished`
	finishOnce  sync.Once

	entered atomic.Int32 // calls of the `entered` import (the `run` export of startBlocksThenGrows)
	// finishedBeforeEntered is set by the `entered` import: whether _start had already reached `finished`.
	finishedBeforeEntered atomic.Bool
	// onBlock, if set, runs inside `block` before it waits for release. It is set before InitModule and not changed.
	onBlock func()
}

// let releases the guest's _start. Safe to call any number of times.
func (g *closeRaceGuest) let() { g.releaseOnce.Do(func() { close(g.release) }) }

// closed reports whether finished has been reached, without blocking.
func (g *closeRaceGuest) reachedFinished() bool {
	select {
	case <-g.finished:
		return true
	default:
		return false
	}
}

// waitFinished waits for the guest to reach `finished`, for at most d.
func (g *closeRaceGuest) waitFinished(d time.Duration) bool {
	select {
	case <-g.finished:
		return true
	case <-time.After(d):
		return false
	}
}

// waitBlocked waits for _start to be inside `block`, so a test that acts "while _start is blocked" is not racing the
// goroutine's start-up.
func (g *closeRaceGuest) waitBlocked(t *testing.T) {
	t.Helper()
	select {
	case <-g.blocked:
	case <-time.After(30 * time.Second):
		t.Fatal("_start never reached the blocking host import")
	}
}

// waitClosed polls mod.IsClosed until it is true or d passes.
func (g *closeRaceGuest) waitClosed(d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if g.mod.IsClosed() {
			return true
		}
		time.Sleep(time.Millisecond)
	}
	return g.mod.IsClosed()
}

// newCloseRaceHost registers the host import module on rt and returns the guest it drives. Its cleanup lets the guest go
// and waits for it before the Runtime closes (cleanups run last-in first-out, and rt.Close is registered first). The wait
// is bounded by its own timer and not by any test ctx: a test that cancels its ctx on purpose must not leave this unbounded.
func newCloseRaceHost(t *testing.T, ctx context.Context) *closeRaceGuest {
	t.Helper()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	g := &closeRaceGuest{
		rt:       rt,
		release:  make(chan struct{}),
		blocked:  make(chan struct{}),
		finished: make(chan struct{}),
	}
	t.Cleanup(func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := rt.Close(closeCtx); err != nil {
			t.Errorf("Runtime.Close: %v", err)
		}
	})
	t.Cleanup(func() {
		g.let()
		// A guest that never reaches finished (a module closed under it) is reported by the test body; this wait only
		// keeps the Runtime from closing under a guest that is still going.
		g.waitFinished(5 * time.Second)
	})

	_, err = rt.wazeroRuntime.NewHostModuleBuilder(closeRaceHost).
		NewFunctionBuilder().WithFunc(func() {
		g.blockedOnce.Do(func() { close(g.blocked) })
		if g.onBlock != nil {
			g.onBlock()
		}
		<-g.release
	}).Export("block").
		NewFunctionBuilder().WithFunc(func() {
		g.finishOnce.Do(func() { close(g.finished) })
	}).Export("finished").
		NewFunctionBuilder().WithFunc(func() {
		g.entered.Add(1)
		g.finishedBeforeEntered.Store(g.reachedFinished())
	}).Export("entered").
		Instantiate(ctx)
	if err != nil {
		t.Fatalf("registering the host imports: %v", err)
	}
	return g
}

// instantiate compiles wat and instantiates it without running _start. No cleanup closes the module: see the file comment.
func (g *closeRaceGuest) instantiate(t *testing.T, ctx context.Context, wat string) {
	t.Helper()
	compiled, err := g.rt.CompileModule(ctx, mustWat2Wasm(t, wat))
	if err != nil {
		t.Fatalf("CompileModule: %v", err)
	}
	mod, err := g.rt.InstantiateModule(ctx, compiled)
	if err != nil {
		t.Fatalf("InstantiateModule: %v", err)
	}
	g.mod = mod
}

// TestCloseModuleDoesNotRaceALiveStart is the -race regression test for the close half of cleat#5292. InitModule returns
// at its grace with _start blocked in a host import; the test then releases the guest, which starts reading the module's
// Sys through WASI, and closes the module straight away. With a plain mod.Close that close runs ensureResourcesClosed
// (ModuleInstance.Sys = nil) on this goroutine against the guest's reads on another, with no happens-before edge between
// them, and the race detector reports it however the two interleave. It also fails without -race when the close wins: the
// guest's next WASI call then finds no Sys and never reaches `finished`.
func TestCloseModuleDoesNotRaceALiveStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	g := newCloseRaceHost(t, ctx)
	g.instantiate(t, ctx, startBlocksThenCallsWASI)

	if err := g.rt.InitModule(ctx, g.mod); err != nil {
		t.Fatalf("InitModule: %v", err)
	}
	g.let()
	if err := g.rt.closeModule(ctx, g.mod); err != nil {
		t.Fatalf("closeModule: %v", err)
	}

	if !g.waitFinished(10 * time.Second) {
		t.Fatal("the guest never reached `finished`: the module was closed under its _start, " +
			"so a WASI call found no Sys (cleat#5292)")
	}
	if !g.waitClosed(10 * time.Second) {
		t.Fatal("closeModule returned and _start finished, but the module was never closed")
	}
}

// TestCloseModuleHandsOffWhileStartIsBlocked is the deterministic form of the close half, and needs no race detector.
// closeModule on a module whose _start is parked must not close it (that is the write the guest's next WASI call would
// trip over), must not block, and the close must still happen once _start has returned.
func TestCloseModuleHandsOffWhileStartIsBlocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	g := newCloseRaceHost(t, ctx)
	g.instantiate(t, ctx, startBlocksThenCallsWASI)

	if err := g.rt.InitModule(ctx, g.mod); err != nil {
		t.Fatalf("InitModule: %v", err)
	}
	g.waitBlocked(t)

	if err := g.rt.closeModule(ctx, g.mod); err != nil {
		t.Fatalf("closeModule: %v", err)
	}
	if g.mod.IsClosed() {
		t.Fatal("closeModule closed a module whose _start was still running; the close must be handed to _start's own goroutine (cleat#5292)")
	}

	g.let()
	if !g.waitFinished(10 * time.Second) {
		t.Fatal("the guest never reached `finished` after it was released")
	}
	if !g.waitClosed(10 * time.Second) {
		t.Fatal("the handed-off close never happened after _start returned")
	}
}

// TestCallExportWaitsForALiveStart is the -race regression test for the export half of cleat#5292. The guest's _start
// grows the module's memory once released, and the export call arrives straight after the release: CallExportWithSuspend
// reads mem.Size() and calls mem.Grow() and mem.Write() on the caller's goroutine, and wazero's MemoryInstance.Grow writes
// the same Buffer on _start's. Ordered after _start there is no race; the `entered` import also records whether _start had
// finished by the time the export ran, which is the same fact without the race detector.
func TestCallExportWaitsForALiveStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	g := newCloseRaceHost(t, ctx)
	g.instantiate(t, ctx, startBlocksThenGrows)

	if err := g.rt.InitModule(ctx, g.mod); err != nil {
		t.Fatalf("InitModule: %v", err)
	}
	g.let()
	if _, err := g.rt.CallExport(ctx, g.mod, "run", []byte("{}")); err != nil {
		t.Fatalf("CallExport: %v", err)
	}
	if got := g.entered.Load(); got != 1 {
		t.Fatalf("the export ran %d times, want 1", got)
	}
	if !g.finishedBeforeEntered.Load() {
		t.Fatal("the export ran while _start had not finished: CallExportWithSuspend used the module's memory " +
			"beside a live _start (cleat#5292)")
	}
}

// TestCallExportOnABlockedStartEndsWithCtx pins what the wait costs a caller whose _start never returns: it ends with its
// ctx, as an error that wraps ctx.Err(), and the export never runs. Without the wait the export runs at once beside the
// parked _start and succeeds.
func TestCallExportOnABlockedStartEndsWithCtx(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	g := newCloseRaceHost(t, ctx)
	g.instantiate(t, ctx, startBlocksThenGrows)

	if err := g.rt.InitModule(ctx, g.mod); err != nil {
		t.Fatalf("InitModule: %v", err)
	}
	g.waitBlocked(t)

	callCtx, cancelCall := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancelCall()
	_, err := g.rt.CallExport(callCtx, g.mod, "run", []byte("{}"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CallExport beside a blocked _start returned %v, want an error wrapping context.DeadlineExceeded", err)
	}
	if got := g.entered.Load(); got != 0 {
		t.Fatalf("the export ran %d time(s) beside a _start that had not finished", got)
	}
}

// TestRuntimeCloseWaitsForALiveStart pins the Runtime.Close half: closing the wazero runtime closes every module it holds,
// which must not happen under a guest still running. Close is called while _start is parked and must not return until the
// guest has been released and has finished; the guest is released from this goroutine only after Close has been seen to
// still be waiting, so a Close that did not wait returns first and fails the test whatever the scheduler does.
func TestRuntimeCloseWaitsForALiveStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	g := newCloseRaceHost(t, ctx)
	g.instantiate(t, ctx, startBlocksThenCallsWASI)

	if err := g.rt.InitModule(ctx, g.mod); err != nil {
		t.Fatalf("InitModule: %v", err)
	}
	g.waitBlocked(t)

	closed := make(chan error, 1)
	go func() { closed <- g.rt.Close(ctx) }()

	select {
	case err := <-closed:
		t.Fatalf("Runtime.Close returned (%v) while a _start was still running (cleat#5292)", err)
	case <-time.After(200 * time.Millisecond):
	}

	g.let()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Runtime.Close: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Runtime.Close never returned after the guest was released")
	}
	if !g.reachedFinished() {
		t.Fatal("Runtime.Close returned before the guest reached `finished`: it closed the runtime under a running _start")
	}
}

// TestAWazeroRunWhoseInitIsCancelledClosesAfterStart covers the two executor sites. InitModule returns ctx.Err() with
// _start still parked (the guest cancels the run's ctx from inside `block`, so ctx is the only thing ready), and the run
// returns an error; its deferred close must not close the module under that _start. The guest is released afterwards and
// must still reach `finished`, which a close at the deferred site would have made impossible (its next WASI call finds
// no Sys).
func TestAWazeroRunWhoseInitIsCancelledClosesAfterStart(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(ctx context.Context, eng *Engine, wasm []byte) error
	}{
		{"execute", func(ctx context.Context, eng *Engine, wasm []byte) error {
			_, _, _, _, _, err := eng.Execute(ctx, wasm, "run", json.RawMessage(`{}`))
			return err
		}},
		{"defer", func(ctx context.Context, eng *Engine, wasm []byte) error {
			_, err := eng.RunDefer(ctx, wasm, "run", json.RawMessage(`{}`))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			runCtx, cancelRun := context.WithCancel(ctx)
			defer cancelRun()

			g := newCloseRaceHost(t, ctx)
			g.onBlock = cancelRun
			// No backends registered on purpose: that selects the wazero path (see wazero_kill_defers_test.go).
			eng := NewEngine(g.rt, &mockCaller{}, WithWorkflowID("wf-close-race-"+tc.name))

			err := tc.run(runCtx, eng, mustWat2Wasm(t, startBlocksThenCallsWASI))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("the run returned %v, want an error wrapping context.Canceled (InitModule's ctx.Err())", err)
			}

			g.let()
			if !g.waitFinished(10 * time.Second) {
				t.Fatal("the guest never reached `finished`: the run's deferred close shut the module under a live _start (cleat#5292)")
			}
		})
	}
}
