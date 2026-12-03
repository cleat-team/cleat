//go:build cgo

package engine

// cleat#4539 part 1: the OLD import is never handed the new outcome, and the NEW import is, on both runtimes.
//
// A guest built before cleat_wait_for_event_resumable existed links only cleat_wait_for_event. A host that handed it call-error code 9 would hand it a value it reads
// as an ordinary call error. These tests run a minimal hand-written module (a few hundred bytes of WAT, no committed binary) that makes ONE wait_for_event call, and
// ends the run by trapping when the call answers the stop sentinel, as a real guest does when it reads a suspension, or code 9, which no suspension explains. Segment 1 suspends on the wait. An update is then
// created, and segment 2 is a replay with the clock inside the slice.
//
//   - the old import: segment 2 must suspend again with the history unchanged and the request still pending, exactly as on develop before this change;
//   - the new import, the KNOWN-POSITIVE: the same module and the same history answer code 9 at segment 2. Without it a green old-import row could mean that the
//     harness cannot see the outcome at all.
//
// Both on wasmtime (the worker's runtime) and on wazero (engine.Runtime, which registers the same imports in engine/imports.go), so the new export's argument
// reading is called on both.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	// "claimplug" 9, "claim" 5, "{}" 2, ["__evt:claim"] 15. Result strings are 7 bytes each. 2147483648 is callSuspendSentinel (1 << 31).
	wfeWatHead = `(module
  %s
  (import "env" "cleat_complete" (func $complete (param i32 i32 i32) (result i64)))
  (memory (export "memory") 1)
  (data (i32.const 1024) "claimplug")
  (data (i32.const 1088) "claim")
  (data (i32.const 1152) "{}")
  (data (i32.const 1216) "[\"__evt:claim\"]")
  (data (i32.const 2112) "\"other\"")
  (func (export "run") (param i32 i32 i32 i32) (result i64)
    (local $r i64)
    (local.set $r %s)
    (if (i64.eq (local.get $r) (i64.const 2147483648)) (then unreachable))
    ;; call-error code 9 is "an update is pending". Trapping on it too, WITHOUT a suspension, is how the run reports it on either runtime: a trap that no
    ;; suspension explains is an error, and a trap that one does is a suspension.
    (if (i64.eq (i64.and (i64.shr_u (local.get $r) (i64.const 8)) (i64.const 255)) (i64.const 9)) (then unreachable))
    (drop (call $complete (i32.const 0) (i32.const 2112) (i32.const 7)))
    (i64.const 0))
)`
	wfeOldImport = `(import "env" "cleat_wait_for_event" (func $wfe (param i32 i32 i32 i32 i32 i32 i32 i32 i64 i32 i32) (result i64)))`
	wfeOldCall   = `(call $wfe (i32.const 1024) (i32.const 9) (i32.const 1088) (i32.const 5) (i32.const 1152) (i32.const 2) (i32.const 1216) (i32.const 15) (i64.const 60000) (i32.const 4096) (i32.const 4096))`
	wfeNewImport = `(import "env" "cleat_wait_for_event_resumable" (func $wfe (param i32 i32 i32 i32 i32 i32 i32 i32 i64 i64 i64 i32 i32) (result i64)))`
	wfeNewCall   = `(call $wfe (i32.const 1024) (i32.const 9) (i32.const 1088) (i32.const 5) (i32.const 1152) (i32.const 2) (i32.const 1216) (i32.const 15) (i64.const 60000) (i64.const 0) (i64.const 0) (i32.const 4096) (i32.const 4096))`
)

func TestAGuestThatLinksOnlyTheOldImportIsNeverHandedTheOutcome(t *testing.T) {
	ctx := context.Background()
	rt, wt := newResidentBackend(t, 30*time.Second)
	for _, rtName := range []string{"wasmtime", "wazero"} {
		for _, imp := range []struct {
			name, wat string
			wantCode9 bool
		}{
			{"old import", fmt.Sprintf(wfeWatHead, wfeOldImport, wfeOldCall), false},
			{"new import (the known-positive)", fmt.Sprintf(wfeWatHead, wfeNewImport, wfeNewCall), true},
		} {
			t.Run(rtName+"/"+imp.name, func(t *testing.T) {
				wasm := mustWat2Wasm(t, imp.wat)
				us := &fakeUpdateStore{}
				aw := &awaitWorld{deliveries: map[string][]SignalDelivery{}}
				pr := NewPluginRegistry()
				if err := pr.Register("claimplug", "claim", func(context.Context, string) (string, error) { return `{"found":false}`, nil }); err != nil {
					t.Fatal(err)
				}
				// WithWorkflowStartTime: the loop's deadline is the durable clock plus the budget, and the clock starts at zero without it while a fresh row is stamped
				// with the real time, so the budget would read as spent at the first claim (the same frame the spike's driver sets).
				start := time.Now().UnixMilli()
				newEng := func() *Engine {
					opts := []EngineOption{WithWorkflowID("wfe-old-guest"), WithWorkflowStartTime(start), WithUpdateStore(us), WithSignalStore(aw), WithPluginRegistry(pr)}
					if rtName == "wasmtime" {
						opts = append(opts, WithBackends(WasmtimeLanguages, wt))
					}
					return NewEngine(rt, &mockCaller{}, opts...)
				}
				res1, hist, susp, _, _, err := newEng().Execute(ctx, wasm, "run", json.RawMessage(`{}`))
				if err != nil || susp == nil {
					t.Fatalf("PRECONDITION FAILED: segment 1 must suspend on the wait; err=%v suspended=%v result %q history %v", err, susp != nil, res1, evTypesOf(hist))
				}
				if got := evTypesOf(hist); fmt.Sprint(got) != fmt.Sprint([]EventType{EventTypePluginCall, EventTypeAwaitSignals}) {
					t.Fatalf("PRECONDITION FAILED: segment 1 recorded %v, want [plugin_call await_signals]", got)
				}
				us.pending = append(us.pending, UpdateRequestInfo{RequestID: "r-4539", UpdateName: "bump", Payload: `{}`, PromiseID: "p-4539"})

				res, hist2, susp2, _, _, err := newEng().Replay(ctx, wasm, "run", json.RawMessage(`{}`), hist)
				if imp.wantCode9 {
					if err == nil || susp2 != nil || !strings.Contains(err.Error(), "unreachable") {
						t.Fatalf("the known-positive: a guest that linked the resumable import must be handed code 9 at segment 2 and trap on it; result %q, suspended %v, error %v, history %v", res, susp2 != nil, err, evTypesOf(hist2))
					}
					return
				}
				if err != nil || susp2 == nil {
					t.Errorf("a guest that linked only cleat_wait_for_event was handed the outcome or ran past its wait: result %q, suspended %v, error %v, history %v", res, susp2 != nil, err, evTypesOf(hist2))
				}
				if fmt.Sprint(evTypesOf(hist2)) != fmt.Sprint(evTypesOf(hist)) || len(us.pending) != 1 || len(us.resolved) != 0 {
					t.Errorf("the history changed or the request was touched: history %v, %d pending, %d resolved; want [plugin_call await_signals] unchanged, 1 pending, 0 resolved",
						evTypesOf(hist2), len(us.pending), len(us.resolved))
				}
			})
		}
	}
}
