//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4615, Rust guest: a Rust update handler runs on the REAL engine. This is the first test that does that. The SDK's native tests in
// crates/cleat-sdk/src/updates.rs drive the dispatch loop through a seam (`dispatch_with`), because `cleat_poll_update` and `cleat_complete_update` exist only in a WASM
// guest, so nothing ever ran a Rust handler end to end, and a change to the handler's type could have broken the wire with every native test green. Java had the same gap
// until cleat#4533 added its `claim_update` entry; this is the Rust twin of TestJavaUpdateHandlerRoundTrip, over examples/rust-workflow's `claim_update`.
//
// buildRustWasm skips only when cargo or the wasm32-wasip1 target is absent, and fails instead when CLEAT_REQUIRE_TOOLCHAINS names rust.
func TestRustUpdateHandlerRoundTrip(t *testing.T) {
	wasmBytes, err := os.ReadFile(buildRustWasm(t))
	if err != nil {
		t.Fatalf("read Rust WASM: %v", err)
	}
	// The module must declare rust: the engine's backend selection and the fences key off what the guest says, so a module that stopped declaring it would take this test
	// down another path while it kept reading as the Rust one.
	if lang := wasm.DetectLanguage(wasmBytes); lang != "rust" {
		t.Fatalf("the built module declares language %q, not \"rust\"; this test would be measuring another code path than the one it names", lang)
	}

	const maxPolls = 50
	store := &probeUpdateStore{
		maxPolls: maxPolls,
		pending: []UpdateRequestInfo{{
			RequestID: "req-1", UpdateName: "claim", Payload: `{"x":1}`, PromiseID: "prom-1", Status: "pending",
		}},
	}

	ctx := context.Background()
	rt, err := NewRuntime(ctx, 0, 0)
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { rt.Close(ctx) })
	wt, err := NewWasmtimeBackend(ctx)
	if err != nil {
		t.Fatalf("NewWasmtimeBackend: %v", err)
	}
	t.Cleanup(func() { wt.Close(ctx) })

	eng := NewEngine(rt, &mockCaller{},
		WithBackends(WasmtimeLanguages, wt),
		WithWorkflowID("wf-rust-update"),
		WithUpdateStore(store),
	)
	result, _, susp, _, _, err := eng.Execute(ctx, wasmBytes, "claim_update", json.RawMessage(`{"user_id":"u","cart":[]}`))
	if err != nil {
		t.Fatalf("Execute claim_update: %v", err)
	}
	if susp != nil {
		t.Fatalf("the guest suspended (%v); it dispatches once and returns", susp.Reason)
	}
	if result == "" {
		t.Errorf("the guest returned no result")
	}

	store.mu.Lock()
	defer store.mu.Unlock()

	// A hot loop first: it is the failure cleat#4524 produced in Java, and it has to be reported as a number, not as the symptoms it leaves behind.
	if store.polls >= maxPolls {
		t.Fatalf("the store was polled %d times (cap %d): the guest never completed the request and re-took it as a fresh delivery", store.polls, maxPolls)
	}
	// Bounded and small. One poll finds the request, one finds nothing; the SDK may poll once more at a later dispatch point, so the bound is a few, not an exact 2.
	if store.polls > 5 {
		t.Errorf("the store was polled %d times for one request; want a handful", store.polls)
	}
	if len(store.completed) != 1 {
		t.Fatalf("CompleteUpdateRequest called %d times (%+v); want exactly once", len(store.completed), store.completed)
	}
	if got, want := store.completed[0], (probeCompletion{"req-1", `{"claimed":true}`, ""}); got != want {
		t.Errorf("the request was completed as %+v; want %+v (the handler's own result, no error)", got, want)
	}
	if got := store.resolved["prom-1"]; got != `{"claimed":true}` {
		t.Errorf("the caller's promise prom-1 was resolved with %q; want the handler's result {\"claimed\":true} (resolved=%v rejected=%v)", got, store.resolved, store.rejected)
	}
	if len(store.rejected) != 0 {
		t.Errorf("a promise was rejected: %v", store.rejected)
	}
	if len(store.pending) != 0 {
		t.Errorf("%d request(s) still pending after the segment: %+v", len(store.pending), store.pending)
	}
}
