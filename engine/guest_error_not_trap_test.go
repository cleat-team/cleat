package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// IMPROVEMENT-PLAN 3.23: a guest that returned an error was reported as a trap.
//
// resolveWasmTrap prefixes "wasm trap: " onto any non-empty message, so a
// workflow that simply returned an error produced:
//
//	host: workflow <id>: execution failed: wasm trap: host: export "x" failed: <their error>
//
// A claim of a memory fault over the author's own error text. The guest stopped
// cleanly and *said* it had failed; the label sends the reader looking at the
// runtime instead of at their workflow.
//
// This was latent until 3.22. Before it a guest-returned error never reached
// this path -- it was reported as a success -- so everything arriving here
// genuinely was a trap and the unconditional prefix was right. 3.22 introduced
// a second class of error to a function that labels all of them the same.
//
// The two tests below are a pair and only mean something together: one asserts
// the label is gone where it was wrong, the other that it survives where it is
// right. Without the second, deleting the label unconditionally would pass.

// TestGuestReturnedErrorIsNotLabelledATrap is the regression test.
//
// basic.PlaceOrder returns fmt.Errorf("cart is empty") on an empty cart, before
// it reaches any durable call. No service, no database, no crash -- just a
// workflow that returned an error.
func TestGuestReturnedErrorIsNotLabelledATrap(t *testing.T) {
	wasmBytes, err := os.ReadFile(buildFixtureWasm(t, "basic"))
	if err != nil {
		t.Fatalf("read WASM: %v", err)
	}

	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer rt.Close(ctx)

	eng := NewEngine(rt, &mockCaller{}, withWasmtimeBackend(t))

	_, _, _, _, _, execErr := eng.Execute(ctx, wasmBytes, "place_order",
		json.RawMessage(`{"userID":"test-user","cart":[]}`))
	if execErr == nil {
		t.Fatal("workflow returned an error but Execute did not (see 3.22)")
	}

	msg := execErr.Error()
	if strings.Contains(msg, "wasm trap") {
		t.Errorf("a guest-returned error is labelled a trap:\n  %s\n\n"+
			"Nothing faulted. The workflow ran correctly and reported a failure, "+
			"and this message sends the reader looking for a memory fault.", msg)
	}
	// The author's own text is the part that should survive, and the reason the
	// label matters: it is what the reader needs to end up looking at.
	if !strings.Contains(msg, "cart is empty") {
		t.Errorf("the workflow's own error text is missing:\n  %s", msg)
	}

	var guestErr *GuestReturnedError
	if !errors.As(execErr, &guestErr) {
		t.Errorf("error does not carry *GuestReturnedError, so nothing downstream "+
			"can tell it from a trap either:\n  %T: %s", execErr, msg)
	}
}

// TestRealTrapIsStillLabelledATrap is the control.
//
// It is the half that makes the test above mean something: the cheapest way to
// pass that one is to stop labelling anything, and this fails if you do. A
// guest spinning past its execution limit is interrupted by wasmtime's epoch
// mechanism, which is a genuine trap and must still say so.
func TestRealTrapIsStillLabelledATrap(t *testing.T) {
	wasmBytes, err := os.ReadFile(buildFixtureWasm(t, "spin"))
	if err != nil {
		t.Fatalf("read WASM: %v", err)
	}

	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer rt.Close(ctx)

	// Same shape as TestIntegrationWorkflowMaxDuration: a 2s budget and an
	// iteration count no machine finishes.
	//
	// The budget used to cover more than instantiation: the workflow deadline
	// starts before the module is compiled, and every run compiled the spin
	// module cold (a backend's module cache is per backend, and
	// withWasmtimeBackend builds a new one each call). On a loaded runner the
	// compile alone took longer than 2s, the deadline had passed before the
	// guest started, and the engine reported that as a plain timeout with no
	// trap in it (cleat#3746) -- which is correct, and is not what this test
	// measures (cleat#5402). So the module is compiled once, by a first engine
	// with no deadline that shares the backend, and the timed run below hits
	// the cache.
	const limit = 2 * time.Second
	const iterations = 100000000000

	wt := withWasmtimeBackend(t)

	warm := NewEngine(rt, &mockCaller{}, wt)
	if _, _, _, _, _, warmErr := warm.Execute(ctx, wasmBytes, "spin",
		json.RawMessage(`{"iterations":1}`)); warmErr != nil {
		t.Fatalf("PRECONDITION FAILED: the warm-up run of the spin fixture "+
			"(1 iteration, no deadline) returned an error, so this test has not "+
			"reached the epoch interruption it asserts on: %v", warmErr)
	}

	eng := NewEngine(rt, &mockCaller{}, wt, WithDefaultWorkflowTimeout(limit))

	_, _, _, _, _, execErr := eng.Execute(ctx, wasmBytes, "spin",
		json.RawMessage(fmt.Sprintf(`{"iterations":%d}`, iterations)))
	if execErr == nil {
		t.Fatal("expected the execution-time limit to fire")
	}

	// executor.go reports two different outcomes with exactly this text, "host:
	// workflow <id>: execution timed out" and nothing after it, and neither is a
	// trap. Name them here, so a failure of this test says which one it was
	// instead of reading as a lost label.
	var trapErr *wasmTrapError
	if !errors.As(execErr, &trapErr) && !strings.Contains(execErr.Error(), "wasm trap") &&
		strings.HasSuffix(execErr.Error(), "execution timed out") {
		t.Fatalf("the execution limit fired without an epoch trap:\n  %T: %s\n\n"+
			"Two causes give this text, and only the first is the environment:\n"+
			"  1. the %s deadline had passed before the guest started (cleat#3746), "+
			"so this run measured nothing about the label. The module was compiled "+
			"by the warm-up above, so what is left in the budget is instantiation; "+
			"look at what else held the process up before raising the budget.\n"+
			"  2. the backend returned no error after the deadline. For a guest that "+
			"never finishes that is an engine defect (for example the Go-path "+
			"fall-through to \"ok\" in backend_wasmtime.go), not a load problem. "+
			"Check this before raising the budget.",
			execErr, execErr.Error(), limit)
	}

	if !strings.Contains(execErr.Error(), "wasm trap") {
		t.Errorf("a genuine trap lost its label:\n  %s\n\n"+
			"3.23 narrowed the label to non-guest errors; it must not have "+
			"removed it. This is a real epoch interruption.", execErr.Error())
	}

	// The substring above is NOT sufficient on its own, and assuming it was is
	// how this test first passed against a deliberately broken build. The
	// backend's own message already contains "wasm trap", so the text survives
	// even if the executor stops applying the trap envelope entirely --
	// measured 2026-08-31 by disabling the resolveWasmTrap branch, which this
	// test passed. What actually distinguishes the branches is the type.
	if !errors.As(execErr, &trapErr) {
		t.Errorf("a genuine trap did not go through the trap envelope:\n  %T: %s\n\n"+
			"The DWARF-enriched message is built there, so losing this branch "+
			"loses the source locations even when the text still says 'trap'.",
			execErr, execErr.Error())
	}

	var guestErr *GuestReturnedError
	if errors.As(execErr, &guestErr) {
		t.Errorf("a trap was marked as a guest-returned error: %s", execErr.Error())
	}
}

// TestGuestReturnedErrorPreservesTheChain guards the wrapper itself. It carries
// no message of its own -- the backend has already built one -- so wrapping
// must not alter the text or break errors.Is.
func TestGuestReturnedErrorPreservesTheChain(t *testing.T) {
	base := errors.New(`host: export "place_order" failed: cart is empty`)
	wrapped := &GuestReturnedError{Err: base}

	if wrapped.Error() != base.Error() {
		t.Errorf("message changed by the marker:\n  got  %s\n  want %s", wrapped.Error(), base.Error())
	}
	if !errors.Is(wrapped, base) {
		t.Error("marker broke the error chain")
	}

	var got *GuestReturnedError
	if !errors.As(fmt.Errorf("outer: %w", wrapped), &got) {
		t.Error("errors.As cannot find the marker through an outer wrap, which is " +
			"how the executor looks for it")
	}
}
