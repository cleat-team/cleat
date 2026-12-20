//go:build cgo

package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// cleat#5170: a component built before 0.8.0 declares durable-create-promise
// `-> string`. This host no longer serves that, and the refusal has to name the
// import and the remedy. Left to wasmtime, the guest gets "type mismatch:
// expected string, found result" -- and only AFTER the host has recorded the
// create, because wasmtime checks a dynamically-typed host function against its
// caller when it RETURNS.
//
// This is the cleat#3425 precedent, applied to a second import: the old-shaped
// component is built here from a copy of the SDK with one WIT signature reverted,
// rather than shipped as a 19 MB binary.
func TestPythonGuestBuiltBeforeCreatePromiseOutcomeIsRefusedByNameAndBeforeTheCreateRuns(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping Python WASM integration test in short mode")
	}
	helper := newPythonWasmTestHelper(t)
	if !helper.toolsAvailable() {
		if toolchainRequired("python") {
			t.Fatalf("Python WASM prerequisites not met, but %s declares python: %s",
				requireToolchainEnv, helper.missingTools())
		}
		t.Skip("Python WASM prerequisites not met: " + helper.missingTools())
	}

	old := &pythonWasmTestHelper{t: t, repoRoot: helper.repoRoot, sdkRoot: copyPre080CreatePromiseSDK(t, helper.sdkRoot)}
	wasmBytes, err := os.ReadFile(old.compileWorkflow(t, createPromiseOutcomeFixture, "create_promise_outcome"))
	if err != nil {
		t.Fatalf("read compiled WASM: %v", err)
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
	store := &mockPromiseStore{}
	eng := NewEngine(rt, &mockCaller{}, WithBackends(WasmtimeLanguages, wt), WithPromiseStore(store))

	_, hist, _, _, _, err := eng.Execute(ctx, wasmBytes, "create_promise_outcome", createPromiseInput)
	if err == nil {
		t.Fatal("a pre-0.8.0 component ran to completion against a host that no longer serves its import")
	}
	for _, want := range []string{
		"durable-create-promise",
		"pre-0.8.0",
		"Rebuild the workflow with the 0.8.0 Python SDK",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not contain %q:\n%v", want, err)
		}
	}
	if strings.Contains(err.Error(), "type mismatch") {
		t.Errorf("the refusal is wasmtime's own type-mismatch message, not ours:\n%v", err)
	}
	// Anchor on the EVENT TYPE, not a string: the point of refusing before the
	// host runs is that nothing was recorded, and a string scan would pass on a
	// message that merely mentioned the call.
	for _, rec := range hist {
		if rec.EventType == EventTypeCreatePromise {
			t.Errorf("the host recorded a create_promise event before refusing the component: %v", rec)
		}
	}
	if store.lastCreatedPromiseID != "" {
		t.Errorf("the host wrote a promise row (%q) before refusing the component", store.lastCreatedPromiseID)
	}
}

// copyPre080CreatePromiseSDK copies python-sdk into a temp dir and reverts
// durable-create-promise to its pre-0.8.0 `-> string`. The replacement is
// asserted, so a refactor that moves the text fails here instead of silently
// building a NEW-shape component and testing nothing.
//
// The copied host_calls.py is left as it is: `_call_or_raise` on a bare string
// returns it unchanged, so it binds the old generated import without complaint,
// and the host refuses before any of it runs.
func copyPre080CreatePromiseSDK(t *testing.T, sdkRoot string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "python-sdk")
	for _, dir := range []string{"cleat_sdk", "wit", "scripts", "examples"} {
		copyTree(t, filepath.Join(sdkRoot, dir), filepath.Join(dst, dir))
	}

	witPath := filepath.Join(dst, "wit", "cleat.wit")
	wit, err := os.ReadFile(witPath)
	if err != nil {
		t.Fatal(err)
	}
	const newSig = "durable-create-promise: func(\n        name: string,\n        ttl-ms: u64,\n    ) -> result<string, call-failure>;"
	const oldSig = "durable-create-promise: func(\n        name: string,\n        ttl-ms: u64,\n    ) -> string;"
	if strings.Count(string(wit), newSig) != 1 {
		t.Fatal("cleat.wit no longer contains the new durable-create-promise signature in the expected form")
	}
	writeFile(t, witPath, strings.Replace(string(wit), newSig, oldSig, 1))
	return dst
}
