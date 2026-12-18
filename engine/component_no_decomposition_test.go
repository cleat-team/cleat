//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bytecodealliance/wasmtime-go/v51"
)

// The decomposition path is gone; the native Component Model path is the only
// one. These tests pin what a component now meets on each of the two routes
// that used to fall through to decomposition.
//
// Measured 2026-09-01 before the deletion, against the only Component Model
// binary in the repo -- a 19.3 MB componentize-py build -- with the native path
// as the control:
//
//	native (ExecuteComponentCGo)  reached CPython, ran guest code, and returned
//	                              the guest's own "expected string, found bool"
//	                              from a deliberately wrong input -- i.e. it works
//	wasmtime decomposition        failed at instance 81 of 85: "incompatible
//	                              import type for env::cleat_call"
//	wazero decomposition          failed at instance 8: "memory is not exported
//	                              in module env"
//
// Two implementations, ~1,900 lines between them, failing at different points
// on a binary the remaining path executes. IMPROVEMENT-PLAN 3.65.

// componentWithNoImports is the smallest thing that is unambiguously a
// Component Model binary and can actually instantiate: a core module with a
// memory and a realloc, lifted to a `(param string) (result run-outcome)`
// export named "run", which is the shape python-sdk/wit/cleat.wit's world
// declares.
//
// The result used to be a bare `string`, and the hand-written core function
// below returned a two-word (ptr, len) pair for it. `run` returns the
// `run-outcome` variant now, so the probe returns the variant's canonical
// layout instead: a u8 discriminant at offset 0 -- 0 is `completed`, the
// declaration order below -- and the payload string at offsets 4 and 8, the
// payload being aligned to the widest case rather than packed against the
// discriminant.
//
// It is written out rather than generated because that is the point of a
// probe: if the canonical layout the host decodes ever stops matching the one
// the Component Model specifies, this is where it shows, on 30 lines with no
// componentize-py and no 19 MB binary in between.
// The type is exported and the lift refers to the EXPORTED index, which is not
// decoration: a component may not export a function whose type names a type it
// does not also export, and wasmtime rejects it at compile with
// "func not valid to be used as export" -- a message about the export, not the
// type, which is the wrong end to start looking from.
const componentWithNoImports = `(component
  (type $outcome (variant (case "completed" string) (case "suspended")))
  (core module $M
    (memory (export "memory") 1)
    (func (export "realloc") (param i32 i32 i32 i32) (result i32) (i32.const 1024))
    (func (export "run") (param i32 i32) (result i32)
      (i32.store (i32.const 2048) (i32.const 0))
      (i32.store (i32.const 2052) (i32.const 4096))
      (i32.store (i32.const 2056) (i32.const 0))
      (i32.const 2048))
  )
  (core instance $i (instantiate $M))
  (export $outcomeX "run-outcome" (type $outcome))
  (func $lifted (param "input" string) (result $outcomeX)
    (canon lift (core func $i "run")
      (memory (core memory $i "memory"))
      (realloc (core func $i "realloc"))
      string-encoding=utf8))
  (export "run" (func $lifted))
)`

// TestComponentOnTheBackendTakesTheNativePathOnly is the control that makes the
// two error assertions below mean something.
//
// Without it, "a component no longer reaches decomposition" would be satisfied
// by a backend that had stopped running components at all -- which is the most
// likely way to break this deletion, and the change would look like a success.
func TestComponentOnTheBackendTakesTheNativePathOnly(t *testing.T) {
	ctx := context.Background()
	wasmBytes, err := wasmtime.Wat2Wasm(componentWithNoImports)
	if err != nil {
		t.Fatalf("Wat2Wasm: %v", err)
	}
	if !isComponentWasm(wasmBytes) {
		t.Fatal("the probe is not a Component Model binary, so it would not reach the " +
			"component branch at all and every assertion here would be vacuous")
	}

	b, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("NewWasmtimeBackend: %v", err)
	}
	t.Cleanup(func() { _ = b.Close(ctx) })

	res, err := b.PerExecution(0).Execute(ctx, wasmBytes, "run", json.RawMessage(`"x"`), &mockHostHandler{})
	if err != nil {
		t.Fatalf("Execute on a Component Model binary: %v\n\n"+
			"The native Component Model path is the only one left. If components stop "+
			"running here they do not run anywhere -- python is a tier 1 language.", err)
	}
	if res == nil {
		t.Fatal("Execute returned no result and no error for a component")
	}
}

// componentWithNoRunExport is the smallest valid Component Model binary that
// exports nothing at all -- so a lookup for componentRunExport ("run")
// genuinely fails, the way componentWithNoImports (which DOES export "run")
// no longer can for this purpose. cleat#2937: ExecuteComponentCGo always
// looks up "run" now, regardless of what entryPoint string the caller
// passes (that value is carried into the payload as "__cleat_entry__"
// instead), so a missing-export probe has to withhold "run" itself rather
// than pass an arbitrary wrong name.
const componentWithNoRunExport = `(component)`

// TestComponentFailureIsNotFollowedByASecondWorseError pins what the deletion
// changed for a caller.
//
// A native-path failure used to be a prelude: Execute logged it and then ran
// decomposition, whose own failure was what the caller actually saw. That
// second error described decomposition's problems assembling the module --
// unresolved imports, incompatible import types -- and read like "wasmtime
// cannot run this component" when the real cause was something else entirely.
// IMPROVEMENT-PLAN 2.72 records months of that error being read as wasmtime's
// verdict on Component Model guests.
//
// The assertion is that the error names the entry point that was actually
// looked for, and does not mention the vocabulary decomposition failed in.
//
// cleat#2937 changed what "actually looked for" means: the component path now
// always asks for componentRunExport ("run"), never for the caller's own
// entryPoint argument, so this uses componentWithNoRunExport (no "run" at
// all) rather than componentWithNoImports with an arbitrary wrong name --
// the latter would now find "run" on componentWithNoImports and succeed,
// proving nothing.
func TestComponentFailureIsNotFollowedByASecondWorseError(t *testing.T) {
	ctx := context.Background()
	wasmBytes, err := wasmtime.Wat2Wasm(componentWithNoRunExport)
	if err != nil {
		t.Fatalf("Wat2Wasm: %v", err)
	}

	b, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("NewWasmtimeBackend: %v", err)
	}
	t.Cleanup(func() { _ = b.Close(ctx) })

	_, err = b.PerExecution(0).Execute(ctx, wasmBytes, "PlaceOrder", json.RawMessage(`"x"`), &mockHostHandler{})
	if err == nil {
		t.Fatal("Execute succeeded for a component that exports nothing")
	}
	if !strings.Contains(err.Error(), componentRunExport) {
		t.Errorf("the error does not name %q, the export that was actually looked for: %v", componentRunExport, err)
	}
	// "instance" and "import type" are decomposition's vocabulary: it failed at
	// "instantiate instance 81 ... incompatible import type for env::cleat_call".
	for _, leaked := range []string{"instantiate instance", "incompatible import type", "component bundle"} {
		if strings.Contains(err.Error(), leaked) {
			t.Errorf("the error contains %q, which is decomposition's vocabulary: %v\n\n"+
				"A native-path failure must be the answer, not a prelude to a second and "+
				"less accurate one.", leaked, err)
		}
	}
}

// TestComponentWithoutABackendSaysHowToRunIt covers the other route that used
// to decompose: engine.Execute on an engine with a wazero Runtime and no
// backends -- cleatctl replay|debug, cleat run_embedded, cleat-bench,
// cleat/wasmtest.
//
// That route decomposed onto wazero and failed at instance 8 with "memory is
// not exported in module env", which tells an operator nothing they can act on.
// The message must now name the fix, because for this engine shape there is a
// real one: register the wasmtime backend.
func TestComponentWithoutABackendSaysHowToRunIt(t *testing.T) {
	ctx := context.Background()
	wasmBytes, err := wasmtime.Wat2Wasm(componentWithNoImports)
	if err != nil {
		t.Fatalf("Wat2Wasm: %v", err)
	}

	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer rt.Close(ctx)

	eng := NewEngine(rt, &mockCaller{})
	if len(eng.backends) != 0 {
		t.Fatalf("expected an engine with no backends, got %d", len(eng.backends))
	}

	_, _, _, _, _, err = eng.Execute(ctx, wasmBytes, "run", json.RawMessage(`"x"`))
	if err == nil {
		t.Fatal("Execute succeeded for a component on an engine with no backend.\n\n" +
			"There is no longer an implementation that could have run it, so a nil error " +
			"means something returned success without executing anything.")
	}
	msg := err.Error()
	for _, want := range []string{"Component Model", "WithBackend"} {
		if !strings.Contains(msg, want) {
			t.Errorf("the error does not mention %q: %v\n\n"+
				"It replaced \"memory is not exported in module env\" from instance 8 of "+
				"the wazero decomposition, which named neither the problem nor the fix.", want, err)
		}
	}
	if strings.Contains(msg, "is not exported in module") {
		t.Errorf("the error is still decomposition's instantiation failure: %v", err)
	}
}

func TestWasmtimePerExecutionMemoryLimitLowersNativeComponentStore(t *testing.T) {
	ctx := context.Background()
	module := mustWat2Wasm(t, strings.Replace(componentWithNoImports, `(memory (export "memory") 1)`, `(memory (export "memory") 96)`, 1))
	backend := newMemoryLimitBackend(t, 8<<20)
	input := json.RawMessage(`"x"`)
	if res, err := backend.PerExecution(0).Execute(ctx, module, "run", input, &mockHostHandler{}); err != nil || res == nil {
		t.Fatalf("native component under default: result=%v, err=%v", res, err)
	}
	if _, err := backend.PerExecutionWithMemoryLimit(0, 4).Execute(ctx, module, "run", input, &mockHostHandler{}); err == nil || !strings.Contains(err.Error(), "memory minimum size of 96 pages exceeds memory limits") {
		t.Fatalf("expected native component instantiation to fail at the memory limit, got %v", err)
	}
}
