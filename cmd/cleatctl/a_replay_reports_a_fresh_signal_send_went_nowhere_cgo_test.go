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

// cleat#4135: signal_workflow from an engine with no signal store reported success while delivering nothing. "cleatctl replay" and "cleatctl debug"
// build exactly such an engine (newReplayEngine), so this measures what the refusal does to them rather than reading it off the code.
//
//   - a send RECORDED in the history replays as it was recorded: the guest sees success, and the store is never asked;
//   - a send PAST the recorded history is fresh, and is refused with code 5, which the guest handles and the history records as "no_signal_store".
//
// The guest is a hand-written module (a few hundred bytes of WAT, no committed binary): one cleat_signal_workflow call, then the result (its length in the high word of the return value, as an export returns it) "sent" when the call
// answered 0 and "nowhere" otherwise.
const signalOnceWat = `(module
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

// deliveringStore is the store the recorded run had: it accepts every delivery. Only DeliverSignal is called by a send.
type deliveringStore struct {
	engine.SignalStore
	delivered int
}

func (d *deliveringStore) DeliverSignal(context.Context, string, string, string) error {
	d.delivered++
	return nil
}

func TestAReplayReportsAFreshSignalSendWentNowhereAndReplaysARecordedOne(t *testing.T) {
	ctx := context.Background()
	wasm, err := wasmtime.Wat2Wasm(signalOnceWat)
	if err != nil {
		t.Fatalf("Wat2Wasm: %v", err)
	}
	rt, err := engine.NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer rt.Close(ctx)

	// The history a worker with a store recorded: one delivered send.
	store := &deliveringStore{}
	recorder := engine.NewEngine(rt, &replayStubCaller{}, engine.WithWorkflowID("sender-run"), engine.WithSignalStore(store))
	res, history, _, _, _, err := recorder.Execute(ctx, wasm, "run", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(res, "sent") {
		t.Fatalf("PRECONDITION FAILED: the recording run answered %q, err %v; want \"sent\"", res, err)
	}
	if store.delivered != 1 || len(history) == 0 {
		t.Fatalf("PRECONDITION FAILED: %d deliveries, %d events; want 1 and a history holding the send", store.delivered, len(history))
	}

	for _, tool := range []struct {
		name string
		opts []engine.EngineOption
	}{
		{"cleatctl replay", nil},
		{"cleatctl debug", []engine.EngineOption{engine.WithReplayStepCallback(func(int, *engine.EventRecord, map[string]string) engine.ReplayStepAction { return engine.ReplayNext })}},
	} {
		t.Run(tool.name+": a recorded send replays as it was recorded", func(t *testing.T) {
			res, _, _, _, _, err := newReplayEngine(rt, "def", 1, tool.opts...).Replay(ctx, wasm, "run", json.RawMessage(`{}`), history)
			if err != nil || !strings.Contains(res, "sent") {
				t.Fatalf("replay of a recorded send answered %q, err %v; want \"sent\": the refusal must not reach a recorded send", res, err)
			}
		})
		t.Run(tool.name+": a send past the recorded history is refused", func(t *testing.T) {
			res, hist, _, _, _, err := newReplayEngine(rt, "def", 1, tool.opts...).Replay(ctx, wasm, "run", json.RawMessage(`{}`), nil)
			if err != nil || !strings.Contains(res, "nowhere") {
				t.Fatalf("a fresh send answered %q, err %v; want \"nowhere\": the guest must find out that its signal went nowhere", res, err)
			}
			var send *engine.EventRecord
			for i := range hist {
				if hist[i].EventType == engine.EventTypeSignalReceived && hist[i].Op == engine.SignalOpSend {
					send = &hist[i]
				}
			}
			if send == nil || send.Response != "no_signal_store" {
				t.Fatalf("the history holds %+v, want one signal send recorded as \"no_signal_store\"", hist)
			}
		})
	}
}
