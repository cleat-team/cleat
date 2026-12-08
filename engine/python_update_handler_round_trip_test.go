//go:build cgo

package engine

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/cleat-team/cleat/wasm"
)

// cleat#4615, Python guest: a Python update handler runs on the REAL engine. This is the first test that does that. The SDK's own tests drive `dispatch_updates` through LocalHost, which has no
// host to complete a request against, so nothing ran a Python handler end to end, and a change to the handler's type could have broken the wire with every Python test green. It is the
// Python twin of TestJavaUpdateHandlerRoundTrip and TestRustUpdateHandlerRoundTrip, over python-sdk/examples/update_claim_workflow.py.
//
// ON A MAC THIS SKIPS: componentize-py cannot run on Darwin (EXC_GUARD). Run it in the repo's container, as TestPythonAllHostCallsWorkflowCompiles says:
//
//	docker run --rm -v "$PWD":/src -w /src -e CGO_ENABLED=1 cleat-py-toolchain go test ./engine/ -run TestPythonUpdateHandlerRoundTrip
//
// A job that declares "python" in CLEAT_REQUIRE_TOOLCHAINS fails here instead of skipping.

// buildPythonClaimWasm compiles examples/update_claim_workflow.py and returns the component's bytes, skipping (or failing, when python is required) if the toolchain is absent.
func buildPythonClaimWasm(t *testing.T) []byte {
	t.Helper()
	py := newPythonWasmTestHelper(t)
	if !py.toolsAvailable() {
		if toolchainRequired("python") {
			t.Fatalf("Python WASM prerequisites not met, but %s declares python: %s", requireToolchainEnv, py.missingTools())
		}
		t.Skip("Python WASM prerequisites not met: " + py.missingTools())
	}
	b, err := os.ReadFile(py.compileWorkflow(t, "update_claim_workflow.py", "claim_update"))
	if err != nil {
		t.Fatalf("read Python WASM: %v", err)
	}
	return b
}

const pythonClaimInput = `{"request":{"user_id":"u"}}`

func pythonClaimEngine(t *testing.T, store UpdateStore) *Engine {
	t.Helper()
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
	opts := []EngineOption{WithBackends(WasmtimeLanguages, wt), WithWorkflowID("wf-python-update")}
	if store != nil {
		opts = append(opts, WithUpdateStore(store))
	}
	return NewEngine(rt, &mockCaller{}, opts...)
}

func TestPythonUpdateHandlerRoundTrip(t *testing.T) {
	wasmBytes := buildPythonClaimWasm(t)
	// The module must declare python: backend selection and the fences key off what the guest says, so a module that stopped declaring it would take this test down another path.
	if lang := wasm.DetectLanguage(wasmBytes); lang != "python" {
		t.Fatalf("the built module declares language %q, not \"python\"; this test would be measuring another code path than the one it names", lang)
	}

	const maxPolls = 50
	store := &probeUpdateStore{
		maxPolls: maxPolls,
		pending: []UpdateRequestInfo{{
			RequestID: "req-1", UpdateName: "claim", Payload: `{"x":1}`, PromiseID: "prom-1", Status: "pending",
		}},
	}
	result, _, susp, _, _, err := pythonClaimEngine(t, store).Execute(context.Background(), wasmBytes, "run", json.RawMessage(pythonClaimInput))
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
