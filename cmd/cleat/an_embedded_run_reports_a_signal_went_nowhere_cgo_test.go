//go:build cgo

package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bytecodealliance/wasmtime-go/v51"

	"github.com/cleat-team/cleat/engine"
)

// cleat#4135: "cleat run" executes a workflow in-process with a mock caller and no signal store, so every signal_workflow a guest sends is fresh and
// has nowhere to go. It used to report success; it now reports code 5, and the guest below, which returns "nowhere" on any non-zero answer, says so.
// Only the engine is built here (newEmbeddedEngine), exactly as the command builds it. The file is cgo-only because wasmtime.Wat2Wasm is, which keeps
// the rest of cmd/cleat buildable without cgo (cmd/cleat-worker/a_workers_backend_observes_its_limit_flags_cgo_test.go does the same).
const embeddedSignalWat = `(module
  (import "env" "cleat_signal_workflow" (func $signal (param i32 i32 i32 i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 1024) "target-run")
  (data (i32.const 1088) "approve")
  (data (i32.const 1152) "{}")
  (data (i32.const 2048) "\"sent\"")
  (data (i32.const 2112) "\"nowhere\"")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (if (result i64) (i64.eqz (call $signal (i32.const 1024) (i32.const 10) (i32.const 1088) (i32.const 7) (i32.const 1152) (i32.const 2)))
      (then (memory.copy (local.get 2) (i32.const 2048) (i32.const 6)) (i64.const 25769803776)) ;; 6 << 32
      (else (memory.copy (local.get 2) (i32.const 2112) (i32.const 9)) (i64.const 38654705664)))) ;; 9 << 32
)`

func TestAnEmbeddedRunReportsASignalWentNowhere(t *testing.T) {
	ctx := context.Background()
	wasm, err := wasmtime.Wat2Wasm(embeddedSignalWat)
	if err != nil {
		t.Fatalf("Wat2Wasm: %v", err)
	}
	rt, err := engine.NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer rt.Close(ctx)

	res, history, _, _, _, err := newEmbeddedEngine(rt, &logCaller{}).Execute(ctx, wasm, "run", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(res, "nowhere") {
		t.Fatalf("an embedded run's send answered %q, err %v; want \"nowhere\"", res, err)
	}
	found := false
	for _, rec := range history {
		if rec.EventType == engine.EventTypeSignalReceived && rec.Op == engine.SignalOpSend && rec.Response == "no_signal_store" {
			found = true
		}
	}
	if !found {
		t.Fatalf("the history holds %+v, want one signal send recorded as \"no_signal_store\"", history)
	}
}
